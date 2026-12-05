// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// The InfluxDB compatibility adapter (CMP-01..07): /ping, /write (v1), /api/v2/write,
// /api/v3/write_lp, /query and /api/v3/query_influxql over the same engine and auth ledger, plus
// the explicit 501 rejection set. Go counterpart of compat/influx/{router,write,body,errors}.ts.

package compat

import (
	"bytes"
	"compress/gzip"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore"
	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/auth"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/config"
)

// compatServerVersion mirrors the server version header value.
const compatServerVersion = "0.1.0"

// staticTokenID labels credentials coming from the static configuration token / basic auth.
const staticTokenID = "config-token"

// compatNowMillis is the wall clock in milliseconds.
func compatNowMillis() int64 {
	return time.Now().UnixMilli()
}

// v2Precisions is the reduced precision set of the 2.x write endpoint.
var v2Precisions = map[string]bool{"ns": true, "us": true, "ms": true, "s": true}

// v2CodeByStatus is the InfluxDB v2 error code vocabulary.
var v2CodeByStatus = map[int]string{
	400: "invalid",
	401: "unauthorized",
	403: "forbidden",
	404: "not found",
	405: "method not allowed",
	409: "unprocessable entity",
	413: "request too large",
	415: "unsupported media type",
	429: "too many requests",
	501: "not implemented",
	503: "unavailable",
}

// StatsSnapshot is a plain copy of the counters (no lock).
type StatsSnapshot struct {
	Requests        int64
	WritePoints     int64
	Duplicates      int64
	TruncatedPoints int64
	RejectedLines   int64
	TagsFolded      int64
	TagsDropped     int64
	InfluxQLQueries int64
	UnmappedMetrics int64
	CardinalityWarn bool
}

// Stats are the process-lifetime counters of the compat surface (never reset).
type Stats struct {
	mu       sync.Mutex
	snapshot StatsSnapshot
}

// Snapshot copies the counters under the lock.
func (s *Stats) Snapshot() StatsSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot
}

func (s *Stats) add(field func(*StatsSnapshot) *int64, delta int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*field(&s.snapshot) += delta
}

// Router serves the compat surface. The server claims native routes first and then delegates any
// compat-surface path here (the adapter answers even 404/501 on those paths).
type Router struct {
	Config config.Config
	Engine *rtdbcore.Engine
	Tokens *auth.TokenStore
	Users  *auth.UserStore
	Stats  Stats

	// RecordUsage is the server's token usage ledger callback (tokenID, points, bytes, database).
	RecordUsage func(tokenID string, points int64, bytes int64, database string)
}

// Version is the compat version header value from the configuration.
func (r *Router) version() string {
	if r.Config.CompatInfluxVersionHeader == "" {
		return "2.7.8"
	}
	return r.Config.CompatInfluxVersionHeader
}

// Handle delegates one request; the return value reports whether the path was claimed.
func (r *Router) Handle(writer http.ResponseWriter, request *http.Request) bool {
	return r.handleRequest(writer, request)
}

// handleRequest delegates one request; the return value reports whether the path was claimed.
func (r *Router) handleRequest(writer http.ResponseWriter, request *http.Request) bool {
	path := request.URL.Path
	claimed := path == "/ping" || path == "/write" || path == "/query" ||
		strings.HasPrefix(path, "/api/v2/") || strings.HasPrefix(path, "/api/v3/")
	if !claimed {
		return false
	}
	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.Requests }, 1)

	if handled := r.cors(writer, request); handled {
		return true
	}

	switch {
	case path == "/ping":
		r.handlePing(writer, request)
	case path == "/write":
		r.handleWrite(writer, request, writeGenerationV1)
	case path == "/api/v2/write":
		r.handleWrite(writer, request, writeGenerationV2)
	case path == "/api/v3/write_lp":
		r.handleWrite(writer, request, writeGenerationV3)
	case path == "/query" || path == "/api/v3/query_influxql":
		r.handleInfluxQL(writer, request)
	case path == "/api/v2/query" || path == "/api/v3/query_sql" || path == "/api/v2/setup" ||
		path == "/api/v2/signin" || path == "/api/v2/signout" || path == "/api/v2/me" ||
		strings.HasPrefix(path, "/api/v2/buckets") || strings.HasPrefix(path, "/api/v2/tasks") ||
		strings.HasPrefix(path, "/api/v2/orgs") || strings.HasPrefix(path, "/api/v2/authorizations") ||
		strings.HasPrefix(path, "/api/v3/configure/"):
		r.renderError(writer, request, errorFamilyOf(path), 501, "not implemented",
			"This endpoint is not implemented by the ss-rtdb compatibility adapter",
			"Supported subset: SELECT ... FROM <measurement> [WHERE time ...] [GROUP BY time(...)] "+
				"[LIMIT/OFFSET], SHOW DATABASES/MEASUREMENTS/TAG KEYS/TAG VALUES/FIELD KEYS/RETENTION POLICIES", nil)
	default:
		r.renderError(writer, request, errorFamilyOf(path), 404, "not found",
			"Unregistered route: "+path, "", nil)
	}
	return true
}

// cors mirrors the server CORS policy for compat responses (best effort, opt-in).
func (r *Router) cors(writer http.ResponseWriter, request *http.Request) bool {
	origins := r.Config.CorsAllowedOrigins
	origin := request.Header.Get("Origin")
	if len(origins) == 0 || origin == "" {
		return false
	}
	for _, candidate := range origins {
		if candidate == origin || candidate == "*" {
			if candidate == "*" {
				writer.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				writer.Header().Set("Access-Control-Allow-Origin", origin)
				writer.Header().Add("Vary", "Origin")
			}
			if request.Method == http.MethodOptions {
				writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				writer.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				writer.Header().Set("Access-Control-Max-Age", "600")
				writer.WriteHeader(http.StatusNoContent)
				return true
			}
			return false
		}
	}
	return false
}

// errorFamilyOf picks the error rendering family from the path prefix.
func errorFamilyOf(path string) string {
	switch {
	case strings.HasPrefix(path, "/api/v2/"):
		return "v2"
	case strings.HasPrefix(path, "/api/v3/"):
		return "v3"
	default:
		return "v1"
	}
}

// handlePing implements GET /ping (204 with the version headers).
func (r *Router) handlePing(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		r.renderError(writer, request, "v1", 405, "method not allowed",
			"Method "+request.Method+" is not allowed; expected GET, POST", "", nil)
		return
	}
	writer.Header().Set("X-Influxdb-Version", r.version())
	writer.Header().Set("X-Influxdb-Build", "OSS")
	writer.Header().Set("X-Rtdb-Version", compatServerVersion)
	writer.Header().Set("X-Rtdb-Compat", "influx-"+r.version())
	writer.WriteHeader(http.StatusNoContent)
}

// routerError carries status, family, code, message, hint and per-line data.
type routerError struct {
	status  int
	family  string
	code    string
	message string
	hint    string
	data    []map[string]any
}

func (e *routerError) Error() string { return e.message }

func compatErrorf(status int, code string, format string, args ...any) *routerError {
	return &routerError{status: status, code: code, message: fmt.Sprintf(format, args...)}
}

// renderError renders the family-specific error body (v2 uses the `code` vocabulary).
func (r *Router) renderError(writer http.ResponseWriter, request *http.Request, family string,
	status int, code string, message string, hint string, data []map[string]any) {
	if status == 405 {
		writer.Header().Set("Allow", "GET, POST")
	}
	if status == 429 {
		writer.Header().Set("Retry-After", "1")
	}
	writer.Header().Set("X-Rtdb-Error-Code", code)
	body := map[string]any{"message": message}
	if family == "v2" {
		body["code"] = code
	} else {
		body["error"] = code
	}
	if hint != "" {
		body["hint"] = hint
	}
	if len(data) > 0 {
		body["data"] = data
	}
	encoded, _ := json.Marshal(body)
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Content-Length", strconv.Itoa(len(encoded)))
	writer.WriteHeader(status)
	_, _ = writer.Write(encoded)
}

// normalizeAuth rewrites Influx-style credentials into the Authorization header shape the native
// verifier understands (Token header, access_token / u&p query credentials when enabled).
func (r *Router) normalizeAuth(request *http.Request) {
	header := request.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(header), "token ") {
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(header[len("Token "):]))
		return
	}
	if header != "" {
		return
	}
	if !r.Config.CompatInfluxAllowQueryCredentials {
		return
	}
	query := request.URL.Query()
	if accessToken := query.Get("access_token"); accessToken != "" {
		request.Header.Set("Authorization", "Bearer "+accessToken)
		return
	}
	if user := query.Get("u"); user != "" {
		encoded := base64.StdEncoding.EncodeToString([]byte(user + ":" + query.Get("p")))
		request.Header.Set("Authorization", "Basic "+encoded)
	}
}

// authenticate resolves the normalized credential and returns the token id plus the granted role.
func (r *Router) authenticate(request *http.Request) (string, string, error) {
	if !r.Config.AuthEnabled {
		return staticTokenID, "admin", nil
	}
	header := request.Header.Get("Authorization")
	space := strings.IndexByte(header, ' ')
	if space < 0 {
		return "", "", compatErrorf(401, "unauthorized", "Authentication failed (missing credential)")
	}
	scheme := strings.ToLower(header[:space])
	credential := strings.TrimSpace(header[space+1:])
	switch scheme {
	case "bearer":
		if r.Config.AuthMode == "basic" {
			return "", "", compatErrorf(401, "unauthorized", "Authentication failed")
		}
		if r.Config.AuthToken != "" &&
			subtle.ConstantTimeCompare([]byte(credential), []byte(r.Config.AuthToken)) == 1 {
			return staticTokenID, "admin", nil
		}
		if record, ok := r.Tokens.Resolve(credential); ok {
			return record.TokenID, record.Role, nil
		}
		return "", "", compatErrorf(401, "unauthorized", "Authentication failed (invalid token)")
	case "basic":
		if r.Config.AuthMode == "token" || r.Config.AuthPasswordHash == "" {
			return "", "", compatErrorf(401, "unauthorized", "Authentication failed")
		}
		decoded, err := base64.StdEncoding.DecodeString(credential)
		if err != nil {
			return "", "", compatErrorf(401, "unauthorized", "Authentication failed (malformed credential)")
		}
		separator := strings.IndexByte(string(decoded), ':')
		if separator < 0 {
			return "", "", compatErrorf(401, "unauthorized", "Authentication failed (malformed credential)")
		}
		username := string(decoded[:separator])
		password := string(decoded[separator+1:])
		if subtle.ConstantTimeCompare([]byte(username), []byte(r.Config.AuthUsername)) != 1 ||
			!auth.VerifyPasswordHash(password, r.Config.AuthPasswordHash) {
			return "", "", compatErrorf(401, "unauthorized", "Authentication failed (invalid credential)")
		}
		return staticTokenID, "admin", nil
	default:
		return "", "", compatErrorf(401, "unauthorized", "Authentication failed (unsupported scheme)")
	}
}

// require authenticates and enforces the scope, rendering the compat-family error on failure.
func (r *Router) require(writer http.ResponseWriter, request *http.Request, family string, scope string) (string, bool) {
	tokenID, role, err := r.authenticate(request)
	if err != nil {
		r.renderError(writer, request, family, 401, "unauthorized", err.Error(), "", nil)
		return "", false
	}
	if !grantsScope(role, scope) {
		r.renderError(writer, request, family, 403, "forbidden",
			"Role \""+role+"\" is not allowed to access scope \""+scope+"\"", "", nil)
		return tokenID, false
	}
	return tokenID, true
}

// grantsScope mirrors the native role → scope mapping.
func grantsScope(role string, scope string) bool {
	switch role {
	case "admin":
		return true
	case "write":
		return scope != "admin"
	default:
		return scope == "query"
	}
}

// write generation identifiers (error family + parameter shapes).
const (
	writeGenerationV1 = "v1"
	writeGenerationV2 = "v2"
	writeGenerationV3 = "v3"
)

// readCompatBody reads the request body honoring Content-Encoding (gzip) with the double byte cap.
func (r *Router) readCompatBody(writer http.ResponseWriter, request *http.Request, family string) ([]byte, bool) {
	maxBytes := r.Config.CompatInfluxMaxBodyBytes
	raw, err := io.ReadAll(io.LimitReader(request.Body, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		r.renderError(writer, request, family, 413, "request too large",
			"Request body exceeds the limit of "+strconv.FormatInt(maxBytes, 10)+" bytes", "", nil)
		return nil, false
	}
	encoding := strings.ToLower(strings.TrimSpace(request.Header.Get("Content-Encoding")))
	switch encoding {
	case "", "identity":
		return raw, true
	case "gzip":
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			r.renderError(writer, request, family, 400, "invalid", "Invalid gzip request body", "", nil)
			return nil, false
		}
		decoded, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
		if err != nil || int64(len(decoded)) > maxBytes {
			r.renderError(writer, request, family, 413, "request too large",
				"Decoded request body exceeds the limit of "+strconv.FormatInt(maxBytes, 10)+" bytes", "", nil)
			return nil, false
		}
		return decoded, true
	default:
		r.renderError(writer, request, family, 415, "unsupported media type",
			"Unsupported Content-Encoding: "+encoding, "", nil)
		return nil, false
	}
}

// handleWrite implements the three write generations over one pipeline.
func (r *Router) handleWrite(writer http.ResponseWriter, request *http.Request, generation string) {
	if request.Method != http.MethodPost {
		r.renderError(writer, request, generation, 405, "method not allowed",
			"Method "+request.Method+" is not allowed; expected GET, POST", "", nil)
		return
	}
	tokenID, ok := r.require(writer, request, generation, "write")
	if !ok {
		return
	}

	// Parameters.
	query := request.URL.Query()
	var database string
	acceptPartial := false
	var noSync bool
	if generation == writeGenerationV2 {
		org := query.Get("org")
		if org == "" {
			org = query.Get("orgID")
		}
		if org == "" {
			org = r.Config.CompatInfluxDefaultOrg
		}
		if org == "" {
			r.renderError(writer, request, generation, 400, "invalid",
				"Missing required parameter \"org\"", "", nil)
			return
		}
		if query.Get("bucketID") != "" {
			r.renderError(writer, request, generation, 404, "not found",
				"bucketID \""+query.Get("bucketID")+"\" cannot be resolved; use the bucket name (bucket=)", "", nil)
			return
		}
		bucket := query.Get("bucket")
		if bucket == "" {
			r.renderError(writer, request, generation, 400, "invalid",
				"Missing required parameter \"bucket\"", "", nil)
			return
		}
		database = resolveBucketDatabase(bucket)
	} else {
		database = query.Get("db")
		if database == "" {
			r.renderError(writer, request, generation, 400, "invalid",
				"Missing required parameter \"db\"", "", nil)
			return
		}
		if !validDatabaseName.MatchString(database) {
			r.renderError(writer, request, generation, 400, "invalid",
				"Invalid database name: "+database, "", nil)
			return
		}
		if generation == writeGenerationV3 {
			partial := strings.ToLower(query.Get("accept_partial"))
			acceptPartial = partial == "true" || partial == "1"
			noSync = query.Get("no_sync") != ""
			if noSync && r.Config.CompatInfluxRejectNoSync {
				r.renderError(writer, request, generation, 400, "invalid",
					"no_sync is rejected by compat.influx.rejectNoSync", "", nil)
				return
			}
		}
	}

	precisionText := query.Get("precision")
	if generation == writeGenerationV2 && precisionText != "" && !v2Precisions[precisionText] {
		r.renderError(writer, request, generation, 400, "invalid",
			"Invalid precision: "+precisionText, "", nil)
		return
	}
	factor, okPrecision := parsePrecision(precisionText)
	if !okPrecision {
		r.renderError(writer, request, generation, 400, "invalid",
			"Invalid precision: "+precisionText, "", nil)
		return
	}

	// Body.
	body, okBody := r.readCompatBody(writer, request, generation)
	if !okBody {
		return
	}
	if len(bytes.TrimSpace(body)) == 0 {
		r.renderError(writer, request, generation, 400, "invalid", "Request body is empty", "", nil)
		return
	}

	options := CompatParseOptions{
		MetricPrefix:     r.Config.CompatInfluxMetricPrefix,
		FoldTags:         r.Config.CompatInfluxTagFolding == "metric",
		RejectMultiField: r.Config.CompatInfluxFieldFolding == "reject",
		Precision:        factor,
	}
	parsed := ParseCompatLineProtocol(string(body), compatNowMillis(), options)

	// Atomic default: any invalid line aborts the whole batch (v1 ignores accept_partial).
	if len(parsed.Issues) > 0 && !(generation == writeGenerationV3 && acceptPartial && len(parsed.Points) > 0) {
		data := make([]map[string]any, 0, len(parsed.Issues))
		for index, issue := range parsed.Issues {
			if index >= 100 {
				break
			}
			data = append(data, map[string]any{
				"line_number":   issue.Line,
				"error_message": issue.Message,
			})
		}
		r.renderError(writer, request, generation, 400, "invalid",
			"partial write: "+parsed.Issues[0].Message+" (line "+strconv.Itoa(parsed.Issues[0].Line)+")", "", data)
		r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.RejectedLines }, int64(len(parsed.Issues)))
		return
	}

	// Merge same-(metric, ms) points (typically ns/us truncation collisions).
	keepLast := r.Config.CompatInfluxDuplicatePolicy == "last"
	points, mergedCount := mergeSameMillisecond(parsed.Points, keepLast)

	if int64(len(points)) > int64(r.Config.WriteMaxBatch) {
		r.renderError(writer, request, generation, 413, "request too large",
			"Write batch exceeds the limit of "+strconv.FormatInt(int64(r.Config.WriteMaxBatch), 10)+" points", "", nil)
		return
	}

	result, err := r.Engine.WriteBatch(request.Context(), database, points)
	if err != nil {
		var coreErr *rtdberrors.Error
		if errors.As(err, &coreErr) && coreErr.Code == rtdberrors.CodeRateLimited {
			r.renderError(writer, request, generation, 429, "too many requests", err.Error(), "", nil)
			return
		}
		r.renderError(writer, request, generation, 500, "internal error", err.Error(), "", nil)
		return
	}

	accepted := result.Accepted
	duplicates := len(points) - accepted

	// Counters.
	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.WritePoints }, int64(accepted))
	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.Duplicates }, int64(duplicates))
	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.TruncatedPoints }, int64(mergedCount))
	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.TagsFolded }, int64(parsed.TagsFolded))
	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.TagsDropped }, int64(parsed.TagsDropped))
	if len(parsed.Issues) > 0 {
		r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.RejectedLines }, int64(len(parsed.Issues)))
	}
	if r.RecordUsage != nil {
		r.RecordUsage(tokenID, int64(accepted), int64(len(body)), database)
	}

	// Response headers (204 no body) or the v3 partial 200 JSON.
	writer.Header().Set("X-Rtdb-Accepted", strconv.Itoa(accepted))
	writer.Header().Set("X-Rtdb-Duplicates", strconv.Itoa(duplicates))
	writer.Header().Set("X-Rtdb-Truncated-Points", strconv.Itoa(mergedCount))
	writer.Header().Set("X-Rtdb-Database", database)
	if r.Config.CompatInfluxTagFolding == "ignore" && parsed.TagsDropped > 0 {
		writer.Header().Set("X-Rtdb-Tags-Dropped", strconv.Itoa(parsed.TagsDropped))
	}
	if generation == writeGenerationV3 && noSync {
		writer.Header().Set("X-Rtdb-NoSync", "ignored")
	}
	if len(parsed.Issues) > 0 {
		rejected := make([]map[string]any, 0, len(parsed.Issues))
		for index, issue := range parsed.Issues {
			if index >= 100 {
				break
			}
			rejected = append(rejected, map[string]any{
				"line_number":   issue.Line,
				"error_message": issue.Message,
			})
		}
		writer.Header().Set("Content-Type", "application/json; charset=utf-8")
		payload, _ := json.Marshal(map[string]any{
			"accepted":   accepted,
			"duplicates": duplicates,
			"truncated":  mergedCount,
			"rejected":   rejected,
		})
		writer.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write(payload)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
