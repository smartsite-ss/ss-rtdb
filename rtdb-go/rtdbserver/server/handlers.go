// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Native REST handlers: write (JSON batch / Line Protocol), the four query primitives plus at,
// catalog reads, retention override, backup, credential exchange and user/token administration.
// Request/response shapes follow spec/http/openapi.yaml (API-01..07, MGT-01..12).

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/auth"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/protocol"
)

var (
	databaseNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)
	userNamePattern     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$`)
)

// readBody drains the request body up to the configured limit; oversized bodies fail 413.
func (s *Server) readBody(writer http.ResponseWriter, request *http.Request) ([]byte, bool) {
	limit := s.config.HTTPMaxBodyBytes
	reader := io.LimitReader(request.Body, limit+1)
	body, err := io.ReadAll(reader)
	if err != nil {
		writeError(writer, protocol.NewError("E_IO", "Failed to read the request body: %v", err))
		return nil, false
	}
	if int64(len(body)) > limit {
		writeError(writer, protocol.NewError("E_BATCH_TOO_LARGE",
			"Request body exceeds the limit of %d bytes", limit))
		return nil, false
	}
	return body, true
}

// decodeJSONBody parses a JSON object body into target.
func (s *Server) decodeJSONBody(writer http.ResponseWriter, request *http.Request, target any) bool {
	body, ok := s.readBody(writer, request)
	if !ok {
		return false
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "Request body is not valid JSON: %v", err))
		return false
	}
	return true
}

// requireDatabaseExists rejects queries targeting a database that has no directory yet (404 E_DB_NOT_FOUND),
// preventing read paths from lazily opening (and thereby creating) a database. Mirrors the Node server.
func (s *Server) requireDatabaseExists(writer http.ResponseWriter, request *http.Request, database string) bool {
	databases, err := s.engine.ListDatabases(request.Context())
	if err != nil {
		writeError(writer, err)
		return false
	}
	for _, name := range databases {
		if name == database {
			return true
		}
	}
	writeError(writer, protocol.NewError("E_DB_NOT_FOUND", "Database does not exist: %s", database))
	return false
}

// requireMetric checks database and metric existence ahead of the query primitives (404 E_METRIC_NOT_FOUND
// for an unknown metric), matching the Node server and the API error contract. Batch last-point queries
// deliberately skip the metric check because unknown names resolve to null there.
func (s *Server) requireMetric(writer http.ResponseWriter, request *http.Request, database, metric string) bool {
	exists, err := s.engine.HasMetric(request.Context(), database, metric)
	if err != nil {
		writeError(writer, err)
		return false
	}
	if exists {
		return true
	}
	// Fast path above only reports "not found"; distinguish unknown database on the error path.
	if !s.requireDatabaseExists(writer, request, database) {
		return false
	}
	writeError(writer, protocol.NewError("E_METRIC_NOT_FOUND", "Metric does not exist: %s/%s", database, metric))
	return false
}

// requireQueryDatabase validates the query body `db` field with the same error code as the Node server
// (E_INVALID_POINT for a missing or malformed database name).
func requireQueryDatabase(writer http.ResponseWriter, database *string) (string, bool) {
	if database == nil || *database == "" {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "Missing database name parameter db"))
		return "", false
	}
	if !databaseNamePattern.MatchString(*database) {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "Invalid database name: %s", *database))
		return "", false
	}
	return *database, true
}

// requireQueryMetricName validates the query body `metricName` field with the same error code as the Node
// server (E_BAD_METRIC_NAME for a missing or empty metric name).
func requireQueryMetricName(writer http.ResponseWriter, metric *string) (string, bool) {
	if metric == nil || *metric == "" {
		writeError(writer, protocol.NewError("E_BAD_METRIC_NAME", "Invalid metric name"))
		return "", false
	}
	return *metric, true
}

// requireQueryTarget validates db + metricName and checks database/metric existence (404 E_DB_NOT_FOUND /
// E_METRIC_NOT_FOUND), in the same order as the Node query handlers.
func (s *Server) requireQueryTarget(writer http.ResponseWriter, request *http.Request, database, metric *string) (string, string, bool) {
	databaseName, ok := requireQueryDatabase(writer, database)
	if !ok {
		return "", "", false
	}
	metricName, ok := requireQueryMetricName(writer, metric)
	if !ok {
		return "", "", false
	}
	if !s.requireMetric(writer, request, databaseName, metricName) {
		return "", "", false
	}
	return databaseName, metricName, true
}

// handleWrite implements POST /api/v1/write (JSON batch or Line Protocol).
func (s *Server) handleWrite(writer http.ResponseWriter, request *http.Request) {
	database := request.URL.Query().Get("db")
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_BAD_METRIC_NAME",
			"Invalid database name %q", database))
		return
	}
	who := principalFrom(request.Context())
	body, ok := s.readBody(writer, request)
	if !ok {
		return
	}

	var points []types.WritePoint
	contentType := request.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "application/json") {
		if len(strings.TrimSpace(string(body))) == 0 {
			writeError(writer, protocol.NewError("E_INVALID_POINT", "Write request body is empty"))
			return
		}
		decoded, err := protocol.DecodeWritePointBatch(body)
		if err != nil {
			writeError(writer, err)
			return
		}
		points = decoded
		if int64(len(points)) > int64(s.config.WriteMaxBatch) {
			writeError(writer, protocol.NewError("E_BATCH_TOO_LARGE",
				"Write batch exceeds the limit of %d points", s.config.WriteMaxBatch))
			return
		}
	} else {
		parsed, err := protocol.ParseLineProtocol(string(body), nowMillis())
		if err != nil {
			writeError(writer, err)
			return
		}
		points = parsed.Points
		s.addTagsIgnored(parsed.TagsIgnored)
		if int64(len(points)) > int64(s.config.WriteMaxBatch) {
			writeError(writer, protocol.NewError("E_BATCH_TOO_LARGE",
				"Write batch exceeds the limit of %d points", s.config.WriteMaxBatch))
			return
		}
	}

	result, err := s.engine.WriteBatch(request.Context(), database, points)
	if err != nil {
		writeError(writer, err)
		return
	}
	s.recordUsage(who.TokenID, int64(result.Accepted), int64(len(body)), database)
	writeJSON(writer, http.StatusOK, map[string]int{
		"accepted":   result.Accepted,
		"duplicates": len(points) - result.Accepted,
	})
}

// handleQueryRange implements POST /api/v1/query/range.
func (s *Server) handleQueryRange(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database   *string `json:"db"`
		MetricName *string `json:"metricName"`
		Start      *int64  `json:"start"`
		End        *int64  `json:"end"`
		Limit      *int64  `json:"limit"`
		Order      *string `json:"order"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, metricName, ok := s.requireQueryTarget(writer, request, body.Database, body.MetricName)
	if !ok {
		return
	}
	if missing := requireFields(
		field{"start", body.Start != nil},
		field{"end", body.End != nil},
	); missing != "" {
		writeError(writer, protocol.NewError("E_INVALID_RANGE", "Missing required fields: %s", missing))
		return
	}
	options := types.RangeOptions{Start: *body.Start, End: *body.End}
	if body.Limit != nil && *body.Limit > 0 {
		options.Limit = int(*body.Limit)
	}
	if body.Order != nil {
		options.Order = *body.Order
	}
	series, err := s.engine.QueryRange(request.Context(), database, metricName, options)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"series": protocol.EncodeSeries(series)})
}

// handleQueryLast implements POST /api/v1/query/last.
func (s *Server) handleQueryLast(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database   *string `json:"db"`
		MetricName *string `json:"metricName"`
		Before     *int64  `json:"before"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, metricName, ok := s.requireQueryTarget(writer, request, body.Database, body.MetricName)
	if !ok {
		return
	}
	options := types.LastOptions{Before: body.Before}
	point, err := s.engine.QueryLast(request.Context(), database, metricName, options)
	if err != nil {
		writeError(writer, err)
		return
	}
	var encoded *protocol.JsonPoint
	if point != nil {
		encodedPoint := protocol.EncodePoint(*point)
		encoded = &encodedPoint
	}
	writeJSON(writer, http.StatusOK, map[string]any{"point": encoded})
}

// handleQueryLastBatch implements POST /api/v1/query/last-batch.
func (s *Server) handleQueryLastBatch(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database    *string  `json:"db"`
		MetricNames []string `json:"metricNames"`
		Before      *int64   `json:"before"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, ok := requireQueryDatabase(writer, body.Database)
	if !ok {
		return
	}
	if body.MetricNames == nil || len(body.MetricNames) == 0 {
		writeError(writer, protocol.NewError("E_INVALID_POINT",
			"query/last-batch body.metricNames must be a non-empty string array"))
		return
	}
	if len(body.MetricNames) > types.MaxQueryLastMetrics {
		writeError(writer, protocol.NewError("E_BATCH_TOO_LARGE",
			"metricNames accepts at most %d entries per call", types.MaxQueryLastMetrics))
		return
	}
	for _, metricName := range body.MetricNames {
		if metricName == "" {
			writeError(writer, protocol.NewError("E_BAD_METRIC_NAME", "Invalid metric name"))
			return
		}
	}
	if !s.requireDatabaseExists(writer, request, database) {
		return
	}
	results, err := s.engine.QueryLastMany(request.Context(), database, body.MetricNames, types.LastOptions{Before: body.Before})
	if err != nil {
		writeError(writer, err)
		return
	}
	encoded := make([]map[string]any, 0, len(results))
	for _, result := range results {
		var point any
		if result.Point != nil {
			encodedPoint := protocol.EncodePoint(*result.Point)
			point = encodedPoint
		}
		encoded = append(encoded, map[string]any{"metricName": result.Metric, "point": point})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"points": encoded})
}

// handleQueryCount implements POST /api/v1/query/count.
func (s *Server) handleQueryCount(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database   *string `json:"db"`
		MetricName *string `json:"metricName"`
		Start      *int64  `json:"start"`
		End        *int64  `json:"end"`
		Exact      *bool   `json:"exact"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, metricName, ok := s.requireQueryTarget(writer, request, body.Database, body.MetricName)
	if !ok {
		return
	}
	if missing := requireFields(
		field{"start", body.Start != nil},
		field{"end", body.End != nil},
	); missing != "" {
		writeError(writer, protocol.NewError("E_INVALID_RANGE", "Missing required fields: %s", missing))
		return
	}
	options := types.CountOptions{Start: *body.Start, End: *body.End, Exact: body.Exact != nil && *body.Exact}
	count, err := s.engine.QueryCount(request.Context(), database, metricName, options)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"count": count})
}

// handleQueryAggregate implements POST /api/v1/query/aggregate.
func (s *Server) handleQueryAggregate(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database   *string `json:"db"`
		MetricName *string `json:"metricName"`
		Start      *int64  `json:"start"`
		End        *int64  `json:"end"`
		Type       *string `json:"type"`
		WindowMs   *int64  `json:"windowMs"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, metricName, ok := s.requireQueryTarget(writer, request, body.Database, body.MetricName)
	if !ok {
		return
	}
	if missing := requireFields(
		field{"start", body.Start != nil},
		field{"end", body.End != nil},
		field{"type", body.Type != nil},
		field{"windowMs", body.WindowMs != nil},
	); missing != "" {
		writeError(writer, protocol.NewError("E_INVALID_RANGE", "Missing required fields: %s", missing))
		return
	}
	options := types.AggregateOptions{Start: *body.Start, End: *body.End, Type: *body.Type, WindowMs: *body.WindowMs}
	windows, err := s.engine.QueryAggregate(request.Context(), database, metricName, options)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"windows": protocol.EncodeAggregateWindows(windows)})
}

// handleQueryAt implements POST /api/v1/query/at.
func (s *Server) handleQueryAt(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database   *string `json:"db"`
		MetricName *string `json:"metricName"`
		Timestamps []int64 `json:"timestamps"`
		Mode       *string `json:"mode"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, metricName, ok := s.requireQueryTarget(writer, request, body.Database, body.MetricName)
	if !ok {
		return
	}
	if body.Timestamps == nil {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "query/at body.timestamps must be an integer array"))
		return
	}
	options := types.AtOptions{Timestamps: body.Timestamps}
	if body.Mode != nil {
		if *body.Mode != "step" && *body.Mode != "linear" {
			writeError(writer, protocol.NewError("E_INVALID_POINT",
				"Invalid interpolation mode: %s (should be step|linear)", *body.Mode))
			return
		}
		options.Mode = *body.Mode
	}
	points, err := s.engine.QueryAt(request.Context(), database, metricName, options)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"points": protocol.EncodeAtPoints(points)})
}

// handleListDatabases implements GET /api/v1/databases.
func (s *Server) handleListDatabases(writer http.ResponseWriter, request *http.Request) {
	databases, err := s.engine.ListDatabases(request.Context())
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"databases": databases})
}

// handleDatabaseInfo implements GET /api/v1/databases/:db (pure filesystem snapshot).
func (s *Server) handleDatabaseInfo(writer http.ResponseWriter, request *http.Request, database string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_DB_NOT_FOUND", "Invalid database name %q", database))
		return
	}
	payload, err := s.databaseDetail(request.Context(), database)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, payload)
}

// handleListMetrics implements GET /api/v1/metrics/:db.
func (s *Server) handleListMetrics(writer http.ResponseWriter, request *http.Request, database string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_DB_NOT_FOUND", "Invalid database name %q", database))
		return
	}
	metrics, err := s.engine.ListMetrics(request.Context(), database)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"metrics": protocol.EncodeMetricSummaries(metrics)})
}

// handleSetRetention implements PUT /api/v1/retention/:db.
func (s *Server) handleSetRetention(writer http.ResponseWriter, request *http.Request, database string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_DB_NOT_FOUND", "Invalid database name %q", database))
		return
	}
	var body struct {
		Days *int64 `json:"days"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	if body.Days == nil || *body.Days < 0 {
		writeError(writer, protocol.NewError("E_INVALID_RANGE", "days must be a non-negative integer"))
		return
	}
	if err := s.engine.SetRetention(request.Context(), database, int(*body.Days)); err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

// handleBackup implements POST /api/v1/backup/:db.
func (s *Server) handleBackup(writer http.ResponseWriter, request *http.Request, database string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_DB_NOT_FOUND", "Invalid database name %q", database))
		return
	}
	var body struct {
		TargetDir *string `json:"targetDir"`
		StartDay  *string `json:"startDay"`
		EndDay    *string `json:"endDay"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	if body.TargetDir == nil || *body.TargetDir == "" {
		writeError(writer, protocol.NewError("E_INVALID_RANGE", "targetDir is required"))
		return
	}
	options := rtdbcore.BackupOptions{}
	if body.StartDay != nil {
		day, ok := parseDayNumber(*body.StartDay)
		if !ok {
			writeError(writer, protocol.NewError("E_INVALID_RANGE", "startDay must be yyyy-MM-dd or yyyyMMdd"))
			return
		}
		options.StartDay = &day
	}
	if body.EndDay != nil {
		day, ok := parseDayNumber(*body.EndDay)
		if !ok {
			writeError(writer, protocol.NewError("E_INVALID_RANGE", "endDay must be yyyy-MM-dd or yyyyMMdd"))
			return
		}
		options.EndDay = &day
	}
	result, err := s.engine.Backup(request.Context(), database, *body.TargetDir, options)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, backupResultBody(result))
}

// backupResultBody maps the engine backup result to the wire shape.
func backupResultBody(result rtdbcore.BackupResult) map[string]any {
	body := map[string]any{
		"database":        result.Database,
		"targetDirectory": result.TargetDirectory,
		"files":           result.FileCount,
		"totalBytes":      result.TotalBytes,
		"partial":         result.Partial,
		"range":           nil,
		"days":            result.Days,
	}
	if result.Range != nil {
		body["range"] = map[string]any{
			"startDay":       result.Range.StartDay,
			"endDay":         result.Range.EndDay,
			"dayCount":       result.Range.DayCount,
			"startTimestamp": result.Range.StartTimestamp,
			"endTimestamp":   result.Range.EndTimestamp,
		}
	}
	return body
}

// handleLogin implements POST /api/v1/auth/login (single-session semantics for console logins).
func (s *Server) handleLogin(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Username *string `json:"username"`
		Password *string `json:"password"`
		TTLMs    *int64  `json:"ttlMs"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	if body.Username == nil || body.Password == nil {
		writeError(writer, protocol.NewError("E_AUTH", "username and password are required"))
		return
	}
	record, ok := s.users.Verify(*body.Username, *body.Password)
	if !ok {
		writeError(writer, protocol.NewError("E_AUTH", "Invalid user name or password"))
		return
	}
	// A fresh console login retires the user's previous console tokens (single session).
	_, _ = s.tokens.RevokeActiveByLabel(record.Username, "console login")
	issued, err := s.tokens.Issue(auth.IssueTokenInput{
		User:  record.Username,
		Role:  record.Role,
		Label: "console login",
		TTLMs: body.TTLMs,
	})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"token":     issued.Token,
		"expiresAt": issued.Record.ExpiresAt,
		"user":      map[string]string{"username": record.Username, "role": record.Role},
	})
}

// handleSession implements GET /api/v1/auth/session.
func (s *Server) handleSession(writer http.ResponseWriter, request *http.Request) {
	who := principalFrom(request.Context())
	writeJSON(writer, http.StatusOK, map[string]any{
		"user":   map[string]string{"username": who.Username, "role": who.Role},
		"source": who.Source,
		"scopes": roleScopes(who.Role),
	})
}

// handleLogout implements POST /api/v1/auth/logout.
func (s *Server) handleLogout(writer http.ResponseWriter, request *http.Request) {
	who := principalFrom(request.Context())
	revoked := false
	if who.Source == "token" && !who.Static {
		revoked, _ = s.tokens.Revoke(who.TokenID)
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
}

// userView is the API-visible user shape (the password hash is never exposed).
type userView struct {
	Username  string `json:"username"`
	Role      string `json:"role"`
	Enabled   bool   `json:"enabled"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

func toUserView(record auth.UserRecord) userView {
	return userView{
		Username:  record.Username,
		Role:      record.Role,
		Enabled:   record.Enabled,
		CreatedAt: record.CreatedAt,
		UpdatedAt: record.UpdatedAt,
	}
}

// handleListUsers implements GET /api/v1/admin/users.
func (s *Server) handleListUsers(writer http.ResponseWriter, request *http.Request) {
	records := s.users.List()
	views := make([]userView, 0, len(records))
	for _, record := range records {
		views = append(views, toUserView(record))
	}
	writeJSON(writer, http.StatusOK, map[string]any{"users": views})
}

// handleCreateUser implements POST /api/v1/admin/users (201 on success).
func (s *Server) handleCreateUser(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Username *string `json:"username"`
		Password *string `json:"password"`
		Role     *string `json:"role"`
		Enabled  *bool   `json:"enabled"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	if body.Username == nil || body.Password == nil {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "username and password are required"))
		return
	}
	if !userNamePattern.MatchString(*body.Username) {
		writeError(writer, protocol.NewError("E_INVALID_POINT",
			"username must match ^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$"))
		return
	}
	if len(*body.Password) < 8 {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "password must be at least 8 characters"))
		return
	}
	role := "readonly"
	if body.Role != nil {
		if !auth.IsValidUserRole(*body.Role) {
			writeError(writer, protocol.NewError("E_INVALID_POINT",
				"role must be admin, write or readonly"))
			return
		}
		role = *body.Role
	}
	created, err := s.users.Create(auth.CreateUserInput{
		Username: *body.Username,
		Password: *body.Password,
		Role:     role,
		Enabled:  body.Enabled,
	})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]any{"user": toUserView(created)})
}

// handleUpdateUser implements PUT /api/v1/admin/users/:username.
func (s *Server) handleUpdateUser(writer http.ResponseWriter, request *http.Request, username string) {
	var body struct {
		Role     *string `json:"role"`
		Password *string `json:"password"`
		Enabled  *bool   `json:"enabled"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	if body.Role != nil && !auth.IsValidUserRole(*body.Role) {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "role must be admin, write or readonly"))
		return
	}
	updated, err := s.users.Update(username, auth.UpdateUserInput{
		Role:     body.Role,
		Password: body.Password,
		Enabled:  body.Enabled,
	})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"user": toUserView(updated)})
}

// handleDeleteUser implements DELETE /api/v1/admin/users/:username.
func (s *Server) handleDeleteUser(writer http.ResponseWriter, request *http.Request, username string) {
	removed, err := s.users.Remove(username)
	if err != nil {
		writeError(writer, err)
		return
	}
	if !removed {
		writeError(writer, protocol.NewError("E_USER_NOT_FOUND", "User %q does not exist", username))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

// tokenView is the API-visible token shape (hashes only; runtime usage attached).
type tokenView struct {
	TokenID      string  `json:"tokenId"`
	User         string  `json:"user"`
	Role         string  `json:"role"`
	Label        string  `json:"label"`
	CreatedAt    int64   `json:"createdAt"`
	ExpiresAt    *int64  `json:"expiresAt"`
	RevokedAt    *int64  `json:"revokedAt"`
	LastUsedAt   int64   `json:"lastUsedAt"`
	LastDatabase string  `json:"lastDatabase"`
	PointsPerSec float64 `json:"pointsPerSec"`
	BytesPerSec  float64 `json:"bytesPerSec"`
}

// handleListTokens implements GET /api/v1/admin/tokens.
func (s *Server) handleListTokens(writer http.ResponseWriter, request *http.Request) {
	records := s.tokens.List()
	views := make([]tokenView, 0, len(records))
	now := nowMillis()
	for _, record := range records {
		usage := s.usageOf(record.TokenID)
		view := tokenView{
			TokenID:      record.TokenID,
			User:         record.User,
			Role:         record.Role,
			Label:        record.Label,
			CreatedAt:    record.CreatedAt,
			ExpiresAt:    record.ExpiresAt,
			RevokedAt:    record.RevokedAt,
			LastUsedAt:   usage.LastUsedAt,
			LastDatabase: usage.LastDatabase,
		}
		if usage.SessionStartMs > 0 && now > usage.SessionStartMs {
			elapsed := float64(now-usage.SessionStartMs) / 1000
			if elapsed > 0 {
				view.PointsPerSec = float64(usage.Points) / elapsed
				view.BytesPerSec = float64(usage.Bytes) / elapsed
			}
		}
		views = append(views, view)
	}
	body := map[string]any{"tokens": views}
	if s.config.AuthToken != "" {
		usage := s.usageOf(staticTokenID)
		body["configToken"] = map[string]any{
			"tokenId":    staticTokenID,
			"lastUsedAt": usage.LastUsedAt,
		}
	}
	writeJSON(writer, http.StatusOK, body)
}

// handleIssueToken implements POST /api/v1/admin/tokens (plaintext returned once, 201).
func (s *Server) handleIssueToken(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		User  *string `json:"user"`
		Role  *string `json:"role"`
		Label *string `json:"label"`
		TTLMs *int64  `json:"ttlMs"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	who := principalFrom(request.Context())
	user := who.Username
	if body.User != nil {
		user = *body.User
	}
	role := who.Role
	if body.Role != nil {
		if !auth.IsValidUserRole(*body.Role) {
			writeError(writer, protocol.NewError("E_INVALID_POINT", "role must be admin, write or readonly"))
			return
		}
		role = *body.Role
	}
	label := ""
	if body.Label != nil {
		label = *body.Label
	}
	issued, err := s.tokens.Issue(auth.IssueTokenInput{
		User:  user,
		Role:  role,
		Label: label,
		TTLMs: body.TTLMs,
	})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]any{
		"token":       issued.Token,
		"tokenRecord": issued.Record,
	})
}

// handleRevokeToken implements DELETE /api/v1/admin/tokens/:tokenId.
func (s *Server) handleRevokeToken(writer http.ResponseWriter, request *http.Request, tokenID string) {
	revoked, err := s.tokens.Revoke(tokenID)
	if err != nil {
		writeError(writer, err)
		return
	}
	if !revoked {
		writeError(writer, protocol.NewError("E_TOKEN_NOT_FOUND", "Token %q does not exist", tokenID))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

// handleHealthz implements GET /healthz.
func (s *Server) handleHealthz(writer http.ResponseWriter, request *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
}

// handleHealth implements GET /health (the load-balancer shape).
func (s *Server) handleHealth(writer http.ResponseWriter, request *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]any{
		"name":    "ss-rtdb",
		"message": "ready for queries and writes",
		"status":  "pass",
		"version": displayVersion(),
		"checks":  []any{},
	})
}

// requireFields renders the first missing field group for error messages.
type field struct {
	name    string
	present bool
}

func requireFields(fields ...field) string {
	var missing []string
	for _, entry := range fields {
		if !entry.present {
			missing = append(missing, entry.name)
		}
	}
	return strings.Join(missing, ", ")
}

// parseDayNumber accepts yyyy-MM-dd or yyyyMMdd (server local time, inclusive day).
func parseDayNumber(text string) (uint32, bool) {
	compact := strings.ReplaceAll(text, "-", "")
	if len(compact) != 8 {
		return 0, false
	}
	value, err := strconv.ParseUint(compact, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(value), true
}

// databaseDetailPayload is the wire shape of GET /api/v1/databases/:db. The field names must stay
// identical to the Node runtime (see docs-o 04 §5.1): the console reads `breakdown.segmentBytes|indexBytes|
// walBytes|otherBytes` and `days[].dateNumber|dayLabel|fileCount|totalBytes|files[].name|files[].bytes|
// files[].modifiedAt`, so a nested array of `{kind,bytes}` pairs would render as `undefined`.
type databaseDetailPayload struct {
	Database      string              `json:"database"`
	Directory     string              `json:"directory"`
	MetricCount   int                 `json:"metricCount"`
	FileCount     int                 `json:"fileCount"`
	TotalBytes    int64               `json:"totalBytes"`
	Breakdown     databaseBreakdown   `json:"breakdown"`
	RetentionDays *int                `json:"retentionDays"`
	Days          []databaseDayEntry  `json:"days"`
	MetadataFiles []databaseFileEntry `json:"metadataFiles"`
}

// databaseBreakdown splits the footprint by file role (`.seg` / `.idx` / `.wal` / everything else).
type databaseBreakdown struct {
	SegmentBytes int64 `json:"segmentBytes"`
	IndexBytes   int64 `json:"indexBytes"`
	WALBytes     int64 `json:"walBytes"`
	OtherBytes   int64 `json:"otherBytes"`
}

// databaseDayEntry is one `yyyyMMdd` directory's footprint plus its individual files.
type databaseDayEntry struct {
	DateNumber uint32              `json:"dateNumber"`
	DayLabel   string              `json:"dayLabel"`
	FileCount  int                 `json:"fileCount"`
	TotalBytes int64               `json:"totalBytes"`
	Files      []databaseFileEntry `json:"files"`
}

// databaseFileEntry is one file inside a day directory; `name` is relative to that directory and
// `modifiedAt` is the file's modification time (ms epoch), which the console shows next to the size.
type databaseFileEntry struct {
	Name       string `json:"name"`
	Bytes      int64  `json:"bytes"`
	ModifiedAt int64  `json:"modifiedAt"`
}

// handleListMetricMetadata returns the per-metric metadata stored in metrics.json.
func (s *Server) handleListMetricMetadata(writer http.ResponseWriter, request *http.Request, database string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_NOT_FOUND", "Database does not exist: %s", database))
		return
	}
	info, err := s.engine.ListMetricMetadata(request.Context(), database)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"metrics": info})
}

// handleUpdateMetricMetadata merges operator-supplied label / unit / tags into metrics.json.
func (s *Server) handleUpdateMetricMetadata(writer http.ResponseWriter, request *http.Request, database string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_NOT_FOUND", "Database does not exist: %s", database))
		return
	}
	body, ok := s.readBody(writer, request)
	if !ok {
		return
	}
	var payload struct {
		Metrics []struct {
			Name      string            `json:"name"`
			Label     string            `json:"label"`
			Unit      string            `json:"unit"`
			Tags      map[string]string `json:"tags"`
		} `json:"metrics"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Metrics == nil {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "Request body must contain a metrics array"))
		return
	}
	updates := make([]store.DatabaseMetricInfo, 0, len(payload.Metrics))
	for _, item := range payload.Metrics {
		if item.Name == "" {
			writeError(writer, protocol.NewError("E_INVALID_POINT", "Metric name must be a non-empty string"))
			return
		}
		updates = append(updates, store.DatabaseMetricInfo{
			Name: item.Name, Label: item.Label, Unit: item.Unit, Tags: item.Tags,
		})
	}
	info, err := s.engine.UpdateMetricMetadata(request.Context(), database, updates)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"metrics": info})
}

// handleDatabaseMetadataFile serves one database-root metadata file as an attachment. The file name is
// validated against a strict whitelist, so a crafted path cannot reach a segment, WAL or arbitrary file.
func (s *Server) handleDatabaseMetadataFile(writer http.ResponseWriter, request *http.Request, database string, file string) {
	if !databaseNamePattern.MatchString(database) {
		writeError(writer, protocol.NewError("E_NOT_FOUND", "Database does not exist: %s", database))
		return
	}
	if file != "metrics.json" && file != "quality.json" && file != "retention.json" {
		writeError(writer, protocol.NewError("E_INVALID_POINT", "Unsupported metadata file: %s", file))
		return
	}
	if !s.requireDatabaseExists(writer, request, database) {
		return
	}
	content, err := os.ReadFile(filepath.Join(s.config.DataDir, database, file))
	if err != nil {
		if os.IsNotExist(err) {
			writeError(writer, protocol.NewError("E_NOT_FOUND", "Metadata file not found: %s", file))
		} else {
			writeError(writer, protocol.NewError("E_IO", "Failed to read metadata file %s: %v", file, err))
		}
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Content-Length", strconv.Itoa(len(content)))
	writer.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", file))
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(content)
}

// databaseDetail measures one database directory through the shared core counter (no data-root lock;
// safe while writing) and renders it in the cross-runtime wire shape.
func (s *Server) databaseDetail(ctx context.Context, database string) (databaseDetailPayload, error) {
	report, err := retention.MeasureDatabaseSize(s.config.DataDir, database)
	if err != nil {
		return databaseDetailPayload{}, err
	}
	metricCount, err := s.engine.MetricCount(ctx, database)
	if err != nil {
		return databaseDetailPayload{}, err
	}
	days := make([]databaseDayEntry, 0, len(report.Days))
	for _, day := range report.Days {
		files := make([]databaseFileEntry, 0, len(day.Files))
		for _, file := range day.Files {
			files = append(files, databaseFileEntry{
				Name:       file.Name,
				Bytes:      file.Bytes,
				ModifiedAt: file.ModifiedAt,
			})
		}
		days = append(days, databaseDayEntry{
			DateNumber: day.DateNumber,
			DayLabel:   day.DayLabel,
			FileCount:  day.FileCount,
			TotalBytes: day.TotalBytes,
			Files:      files,
		})
	}
	metadataFiles := make([]databaseFileEntry, 0, len(report.MetadataFiles))
	for _, file := range report.MetadataFiles {
		metadataFiles = append(metadataFiles, databaseFileEntry{
			Name:       file.Name,
			Bytes:      file.Bytes,
			ModifiedAt: file.ModifiedAt,
		})
	}
	return databaseDetailPayload{
		Database:    report.Database,
		Directory:   s.reportedDatabaseDirectory(report.Directory, database),
		MetricCount: metricCount,
		FileCount:   report.FileCount,
		TotalBytes:  report.TotalBytes,
		Breakdown: databaseBreakdown{
			SegmentBytes: report.Breakdown.SegmentBytes,
			IndexBytes:   report.Breakdown.IndexBytes,
			WALBytes:     report.Breakdown.WALBytes,
			OtherBytes:   report.Breakdown.OtherBytes,
		},
		RetentionDays: report.RetentionDays,
		Days:          days,
		MetadataFiles: metadataFiles,
	}, nil
}

// reportedDatabaseDirectory mirrors the Node runtime: the configured `{dataDir}/{database}` path,
// reported relative to the working directory when it lives inside it, and left as configured when
// `admin.exposePaths` is on.
func (s *Server) reportedDatabaseDirectory(measured string, database string) string {
	configured := filepath.Join(s.config.DataDir, database)
	if s.config.AdminExposePaths {
		return measured
	}
	absoluteMeasured, err := filepath.Abs(measured)
	if err != nil {
		return configured
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return configured
	}
	relativePath, err := filepath.Rel(workingDirectory, absoluteMeasured)
	if err != nil || relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
		return configured
	}
	if relativePath == "." {
		return "."
	}
	return relativePath
}
