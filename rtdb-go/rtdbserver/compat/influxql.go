// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// The InfluxQL read-only subset (CMP-05..07): SELECT (raw and aggregated) plus SHOW
// DATABASES/MEASUREMENTS/TAG KEYS/TAG VALUES/FIELD KEYS/RETENTION POLICIES, planned over the four
// native primitives. Unsupported statements answer the explicit 501 set. Go counterpart of
// compat/influx/influxql/{lexer,parser,planner,handler}.ts.

package compat

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
)

// aggregateFunctions is the supported function set (others → 501).
var aggregateFunctions = map[string]bool{
	"mean": true, "sum": true, "count": true, "min": true, "max": true, "first": true, "last": true,
}

// maxFirstWindows caps the per-window `first` queries.
const maxFirstWindows = 2000

// maxQueryBodyBytes caps the POST body of the query endpoints.
const maxQueryBodyBytes = 64 * 1024

var durationPattern = regexp.MustCompile(`^(\d+)([hdwms]|ms|us|µs|ns)$`)

// durationToMs converts an InfluxQL duration literal to milliseconds.
func durationToMs(text string) (int64, bool) {
	match := durationPattern.FindStringSubmatch(text)
	if match == nil {
		return 0, false
	}
	value, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	switch match[2] {
	case "ns":
		if value < 1_000_000 {
			return 0, false
		}
		return value / 1_000_000, true
	case "us", "µs":
		if value < 1_000 {
			return 0, false
		}
		return value / 1_000, true
	case "ms":
		return value, true
	case "s":
		return value * 1000, true
	case "m":
		return value * 60_000, true
	case "h":
		return value * 3_600_000, true
	case "d":
		return value * 86_400_000, true
	case "w":
		return value * 604_800_000, true
	default:
		return 0, false
	}
}

// queryStatement is the parsed shape of one statement.
type queryStatement struct {
	verb        string // "select" | "show"
	kind        string // select: function or "raw"; show: "databases"...
	function    string
	field       string // "*" or a field name (select raw/aggregate)
	measurement string
	database    string // SHOW ... ON db
	// AND-combined time bounds from the WHERE clause (nil = unbounded).
	timeLower   *int64
	timeUpper   *int64
	tagFilters  []tagFilter
	groupByTime int64
	fill        string // "none"|"null"|"zero"|"previous"|"" (default null)
	orderDesc   bool
	limit       int64
	offset      int64
	tagKey      string // SHOW TAG VALUES ... WITH KEY
}

type tagFilter struct {
	key    string
	value  string
	negate bool
}

// influxQLError carries the HTTP status of a query-side failure.
type influxQLError struct {
	status  int
	code    string
	message string
	hint    string
}

func (e *influxQLError) Error() string { return e.message }

var influxQLHint = "Supported subset: SELECT ... FROM <measurement> [WHERE time ...] [GROUP BY time(...)] " +
	"[LIMIT/OFFSET], SHOW DATABASES/MEASUREMENTS/TAG KEYS/TAG VALUES/FIELD KEYS/RETENTION POLICIES"

// unsupportedStatement builds the 501 rejection.
func unsupportedStatement(text string) *influxQLError {
	return &influxQLError{status: 501, code: "not implemented",
		message: "Unsupported statement: " + text, hint: influxQLHint}
}

// tokenize splits the statement on whitespace outside quotes.
func tokenize(text string) []string {
	tokens := []string{}
	current := strings.Builder{}
	inQuote := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if character == '"' || character == '\'' {
			inQuote = !inQuote
			current.WriteByte(character)
			continue
		}
		if !inQuote && (character == ' ' || character == '\t' || character == '\n') {
			if current.Len() > 0 {
				tokens = append(tokens, current.String())
				current.Reset()
			}
			continue
		}
		current.WriteByte(character)
	}
	if current.Len() > 0 {
		tokens = append(tokens, current.String())
	}
	return tokens
}

// stripQuote removes matching surrounding quotes.
func stripQuote(token string) string {
	if len(token) >= 2 && (token[0] == '"' || token[0] == '\'') && token[len(token)-1] == token[0] {
		return token[1 : len(token)-1]
	}
	return token
}

// parseInfluxQL parses one statement (SELECT or SHOW only).
func parseInfluxQL(text string) (*queryStatement, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(text), "; \t\n")
	if trimmed == "" {
		return nil, &influxQLError{status: 400, code: "invalid", message: "Missing required parameter \"q\""}
	}
	tokens := tokenize(trimmed)
	if len(tokens) == 0 {
		return nil, &influxQLError{status: 400, code: "invalid", message: "Missing required parameter \"q\""}
	}
	statement := &queryStatement{fill: ""}
	verb := strings.ToLower(tokens[0])
	switch verb {
	case "select":
		return parseSelect(tokens, statement)
	case "show":
		return parseShow(tokens, statement)
	default:
		return nil, unsupportedStatement(strings.ToUpper(verb))
	}
}

// parseSelect parses the SELECT subset.
func parseSelect(tokens []string, statement *queryStatement) (*queryStatement, error) {
	// Fields: * | field | fn(field) | fn(*)
	if len(tokens) < 2 {
		return nil, &influxQLError{status: 400, code: "invalid", message: "Malformed SELECT statement"}
	}
	fieldToken := tokens[1]
	lowered := strings.ToLower(fieldToken)
	if strings.HasSuffix(lowered, ")") {
		open := strings.IndexByte(lowered, '(')
		if open > 0 {
			fn := lowered[:open]
			if !aggregateFunctions[fn] {
				return nil, unsupportedStatement(strings.ToUpper(fn) + "()")
			}
			statement.function = fn
			statement.field = fieldToken[open+1 : len(fieldToken)-1]
		}
	}
	if statement.function == "" {
		if fieldToken == "*" {
			statement.field = "*"
		} else {
			statement.field = fieldToken
		}
	}

	// FROM (single measurement).
	fromIndex := -1
	for index := 2; index < len(tokens); index++ {
		if strings.EqualFold(tokens[index], "FROM") {
			fromIndex = index
			break
		}
	}
	if fromIndex < 0 || fromIndex+1 >= len(tokens) {
		return nil, &influxQLError{status: 400, code: "invalid", message: "SELECT requires FROM <measurement>"}
	}
	statement.measurement = stripQuote(tokens[fromIndex+1])
	if strings.Contains(statement.measurement, ",") {
		return nil, unsupportedStatement("SELECT FROM multiple measurements")
	}

	// Clauses.
	for index := fromIndex + 2; index < len(tokens); index++ {
		token := strings.ToLower(tokens[index])
		switch {
		case token == "where":
			conditionTokens, next := collectClause(tokens, index+1,
				[]string{"GROUP", "ORDER", "LIMIT", "SLIMIT", "OFFSETS", "FILL"})
			if err := parseWhere(conditionTokens, statement); err != nil {
				return nil, err
			}
			index = next - 1
		case token == "group":
			// GROUP BY time(<d>)[,<tag>...] [fill(...)]
			if index+2 > len(tokens)-1 || !strings.EqualFold(tokens[index+1], "BY") {
				return nil, &influxQLError{status: 400, code: "invalid", message: "Malformed GROUP BY"}
			}
			index += 2
			groupTokens, next := collectClause(tokens, index, []string{"ORDER", "LIMIT", "SLIMIT"})
			for _, groupToken := range groupTokens {
				if strings.HasPrefix(strings.ToLower(groupToken), "time(") {
					inner := strings.TrimSuffix(strings.TrimPrefix(groupToken, "time("), ")")
					ms, ok := durationToMs(inner)
					if !ok {
						return nil, &influxQLError{status: 400, code: "invalid",
							message: "Invalid GROUP BY time duration: " + inner}
					}
					statement.groupByTime = ms
					continue
				}
				if strings.HasPrefix(strings.ToLower(groupToken), "fill(") {
					statement.fill = strings.ToLower(strings.TrimSuffix(
						strings.TrimPrefix(groupToken, "fill("), ")"))
					continue
				}
				// GROUP BY tags are folded into the series names (already part of folded metrics).
			}
			index = next - 1
		case token == "fill":
			if index+1 < len(tokens) && strings.HasPrefix(strings.ToLower(tokens[index+1]), "fill(") {
				statement.fill = strings.ToLower(strings.TrimSuffix(
					strings.TrimPrefix(tokens[index+1], "fill("), ")"))
				index++
			}
		case token == "order":
			if index+3 <= len(tokens)-1 && strings.EqualFold(tokens[index+1], "BY") {
				statement.orderDesc = strings.EqualFold(tokens[index+3], "DESC")
				index += 3
			} else {
				return nil, unsupportedStatement("ORDER BY (non-time)")
			}
		case token == "limit":
			if index+1 >= len(tokens) {
				return nil, &influxQLError{status: 400, code: "invalid", message: "Malformed LIMIT"}
			}
			value, err := strconv.ParseInt(tokens[index+1], 10, 64)
			if err != nil || value < 0 {
				return nil, &influxQLError{status: 400, code: "invalid", message: "Invalid LIMIT"}
			}
			statement.limit = value
			index++
		case token == "offset":
			if index+1 >= len(tokens) {
				return nil, &influxQLError{status: 400, code: "invalid", message: "Malformed OFFSET"}
			}
			value, err := strconv.ParseInt(tokens[index+1], 10, 64)
			if err != nil || value < 0 {
				return nil, &influxQLError{status: 400, code: "invalid", message: "Invalid OFFSET"}
			}
			statement.offset = value
			index++
		case token == "slimit" || token == "soffset" || token == "sorder":
			return nil, unsupportedStatement(strings.ToUpper(token))
		default:
			return nil, unsupportedStatement(strings.ToUpper(tokens[index]))
		}
	}
	if statement.groupByTime > 0 && statement.function == "" {
		return nil, &influxQLError{status: 400, code: "invalid",
			message: "GROUP BY time requires an aggregate function"}
	}
	return statement, nil
}

// collectClause collects tokens until one of the stop keywords.
func collectClause(tokens []string, start int, stops []string) ([]string, int) {
	clause := []string{}
	index := start
	for ; index < len(tokens); index++ {
		word := strings.ToUpper(tokens[index])
		stopped := false
		for _, stop := range stops {
			if word == stop {
				stopped = true
				break
			}
		}
		if stopped {
			break
		}
		clause = append(clause, tokens[index])
	}
	return clause, index
}

// parseWhere parses the WHERE clause (time comparisons plus tag =/!= joined by AND).
func parseWhere(tokens []string, statement *queryStatement) error {
	for index := 0; index < len(tokens); index++ {
		token := strings.ToLower(tokens[index])
		switch {
		case token == "and":
			continue
		case token == "or", token == "in", token == "=~", token == "!~":
			return unsupportedStatement(strings.ToUpper(token))
		case token == "time":
			if index+2 >= len(tokens) {
				return &influxQLError{status: 400, code: "invalid", message: "Malformed time condition"}
			}
			operator := tokens[index+1]
			valueToken := stripQuote(tokens[index+2])
			base := int64(0)
			var deltaMs int64
			hasDelta := false
			if index+3 < len(tokens) && (strings.HasPrefix(tokens[index+3], "+") || strings.HasPrefix(tokens[index+3], "-")) {
				parsed, ok := durationToMs(strings.TrimPrefix(strings.TrimPrefix(tokens[index+3], "+"), "-"))
				if !ok {
					return &influxQLError{status: 400, code: "invalid", message: "Invalid time offset"}
				}
				deltaMs = parsed
				if strings.HasPrefix(tokens[index+3], "-") {
					deltaMs = -deltaMs
				}
				hasDelta = true
				index++
			}
			value, err := parseTimeValue(valueToken)
			if err != nil {
				return err
			}
			if hasDelta {
				base = value + deltaMs
			} else {
				base = value
			}
			if err := applyTimeBound(statement, operator, base); err != nil {
				return err
			}
			index += 2
		case token == "=" || token == "!=":
			return &influxQLError{status: 400, code: "invalid",
				message: "Tag filter requires <tag> = '<value>' or <tag> != '<value>'"}
		default:
			// <tag> = 'value' / <tag> != 'value'.
			if index+2 < len(tokens) && (tokens[index+1] == "=" || tokens[index+1] == "!=") {
				statement.tagFilters = append(statement.tagFilters, tagFilter{
					key:    token,
					value:  stripQuote(tokens[index+2]),
					negate: tokens[index+1] == "!=",
				})
				index += 2
				continue
			}
			return unsupportedStatement(strings.ToUpper(tokens[index]))
		}
	}
	return nil
}

// applyTimeBound combines one time comparison into the AND-combined bounds.
func applyTimeBound(statement *queryStatement, operator string, value int64) error {
	switch operator {
	case ">=", ">":
		bound := value
		if operator == ">" {
			bound = value + 1
		}
		if statement.timeLower == nil || bound > *statement.timeLower {
			statement.timeLower = &bound
		}
	case "<=", "<":
		bound := value
		if operator == "<" {
			bound = value - 1
		}
		if statement.timeUpper == nil || bound < *statement.timeUpper {
			statement.timeUpper = &bound
		}
	case "=":
		lower := value
		upper := value
		statement.timeLower = &lower
		statement.timeUpper = &upper
	default:
		return &influxQLError{status: 400, code: "invalid",
			message: "Unsupported time operator: " + operator}
	}
	return nil
}

// parseTimeValue resolves a time literal (RFC3339, bare ns number, now()).
func parseTimeValue(token string) (int64, error) {
	if strings.EqualFold(token, "now()") {
		return compatNowMillis(), nil
	}
	if isDecimalText(token) {
		nanos, err := strconv.ParseInt(token, 10, 64)
		if err != nil {
			return 0, &influxQLError{status: 400, code: "invalid", message: "Invalid time value: " + token}
		}
		return nanos / 1_000_000, nil
	}
	parsed, err := time.Parse(time.RFC3339, token)
	if err != nil {
		return 0, &influxQLError{status: 400, code: "invalid", message: "Invalid time value: " + token}
	}
	return parsed.UnixMilli(), nil
}

// parseShow parses the SHOW subset.
func parseShow(tokens []string, statement *queryStatement) (*queryStatement, error) {
	if len(tokens) < 2 {
		return nil, &influxQLError{status: 400, code: "invalid", message: "Malformed SHOW statement"}
	}
	kind := strings.ToLower(tokens[1])
	statement.verb = "show"
	switch kind {
	case "databases":
		statement.kind = "databases"
	case "measurements":
		statement.kind = "measurements"
		if err := showOnClause(tokens, 2, statement); err != nil {
			return nil, err
		}
	case "tag":
		if len(tokens) < 3 || !strings.EqualFold(tokens[2], "KEYS") {
			return nil, unsupportedStatement("SHOW TAG ...")
		}
		statement.kind = "tag keys"
		if err := showFromClause(tokens, 3, statement); err != nil {
			return nil, err
		}
	case "field":
		if len(tokens) < 3 || !strings.EqualFold(tokens[2], "KEYS") {
			return nil, unsupportedStatement("SHOW FIELD ...")
		}
		statement.kind = "field keys"
		if err := showFromClause(tokens, 3, statement); err != nil {
			return nil, err
		}
	case "retention":
		if len(tokens) < 3 || !strings.EqualFold(tokens[2], "POLICIES") {
			return nil, unsupportedStatement("SHOW RETENTION ...")
		}
		statement.kind = "retention policies"
		if err := showOnClause(tokens, 3, statement); err != nil {
			return nil, err
		}
	default:
		return nil, unsupportedStatement("SHOW " + strings.ToUpper(kind))
	}
	// SHOW TAG VALUES ... WITH KEY = "k".
	if statement.kind == "tag keys" {
		for index := 0; index+3 < len(tokens); index++ {
			if strings.EqualFold(tokens[index], "WITH") && strings.EqualFold(tokens[index+1], "KEY") {
				if tokens[index+2] != "=" {
					return nil, unsupportedStatement("SHOW TAG VALUES WITH KEY ...")
				}
				statement.kind = "tag values"
				statement.tagKey = stripQuote(tokens[index+3])
				break
			}
		}
	}
	return statement, nil
}

// showOnClause parses the optional ON <db>.
func showOnClause(tokens []string, index int, statement *queryStatement) error {
	for ; index < len(tokens); index++ {
		if strings.EqualFold(tokens[index], "ON") && index+1 < len(tokens) {
			statement.database = stripQuote(tokens[index+1])
			index++
			continue
		}
		if strings.EqualFold(tokens[index], "WITH") {
			return unsupportedStatement("SHOW ... WITH")
		}
	}
	return nil
}

// showFromClause parses the optional FROM <measurement>.
func showFromClause(tokens []string, index int, statement *queryStatement) error {
	for ; index < len(tokens); index++ {
		if strings.EqualFold(tokens[index], "FROM") && index+1 < len(tokens) {
			statement.measurement = stripQuote(tokens[index+1])
			index++
			continue
		}
		if strings.EqualFold(tokens[index], "WITH") {
			return unsupportedStatement("SHOW ... WITH")
		}
	}
	return nil
}

// influxSeries is one result series (key order on the wire: name, columns, values, tags?).
type influxSeries struct {
	Name    string            `json:"name"`
	Columns []string          `json:"columns"`
	Values  [][]any           `json:"values"`
	Tags    map[string]string `json:"tags,omitempty"`
}

// handleInfluxQL implements GET/POST /query and /api/v3/query_influxql.
func (r *Router) handleInfluxQL(writer http.ResponseWriter, request *http.Request) {
	if r.Config.CompatInfluxInfluxQL == "off" {
		r.renderError(writer, request, errorFamilyOf(request.URL.Path), 501, "not implemented",
			"InfluxQL is disabled by compat.influx.influxql=off", influxQLHint, nil)
		return
	}
	if request.Method != http.MethodGet && request.Method != http.MethodPost {
		r.renderError(writer, request, errorFamilyOf(request.URL.Path), 405, "method not allowed",
			"Method "+request.Method+" is not allowed; expected GET, POST", "", nil)
		return
	}
	if _, ok := r.require(writer, request, errorFamilyOf(request.URL.Path), "query"); !ok {
		return
	}

	query := request.URL.Query()
	text := query.Get("q")
	db := query.Get("db")
	if request.Method == http.MethodPost {
		body, err := io.ReadAll(io.LimitReader(request.Body, maxQueryBodyBytes+1))
		if err == nil && len(body) > 0 {
			if len(body) > maxQueryBodyBytes {
				r.renderError(writer, request, errorFamilyOf(request.URL.Path), 413, "request too large",
					"Query body exceeds "+strconv.Itoa(maxQueryBodyBytes)+" bytes", "", nil)
				return
			}
			contentType := request.Header.Get("Content-Type")
			if strings.HasPrefix(contentType, "application/json") {
				var payload struct {
					Q  string `json:"q"`
					DB string `json:"db"`
				}
				if err := json.Unmarshal(body, &payload); err != nil {
					r.renderError(writer, request, errorFamilyOf(request.URL.Path), 400, "invalid",
						"Invalid JSON query body", "", nil)
					return
				}
				if payload.Q != "" {
					text = payload.Q
				}
				if payload.DB != "" {
					db = payload.DB
				}
			} else {
				values, err := parseFormBody(string(body))
				if err != nil {
					r.renderError(writer, request, errorFamilyOf(request.URL.Path), 400, "invalid",
						"Invalid form-urlencoded query body", "", nil)
					return
				}
				if values["q"] != "" {
					text = values["q"]
				}
				if values["db"] != "" {
					db = values["db"]
				}
			}
		}
	}

	if strings.TrimSpace(text) == "" {
		r.renderError(writer, request, errorFamilyOf(request.URL.Path), 400, "invalid",
			"Missing required parameter \"q\"", "", nil)
		return
	}
	format := query.Get("format")
	if format != "" && format != "json" {
		r.renderError(writer, request, errorFamilyOf(request.URL.Path), 501, "not implemented",
			"Only format=json is supported", "", nil)
		return
	}

	statement, err := parseInfluxQL(text)
	if err != nil {
		queryErr := err.(*influxQLError)
		r.renderError(writer, request, errorFamilyOf(request.URL.Path),
			queryErr.status, queryErr.code, queryErr.message, queryErr.hint, nil)
		return
	}

	r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.InfluxQLQueries }, 1)

	// SHOW DATABASES does not need db.
	if statement.verb == "show" && statement.kind != "databases" && db == "" && statement.database == "" {
		r.renderError(writer, request, errorFamilyOf(request.URL.Path), 400, "invalid",
			"Missing required parameter \"db\"", "", nil)
		return
	}

	epoch := query.Get("epoch")
	series, qErr := r.planStatement(request.Context(), statement, db, epoch)
	if qErr != nil {
		r.renderError(writer, request, errorFamilyOf(request.URL.Path),
			qErr.status, qErr.code, qErr.message, qErr.hint, nil)
		return
	}

	result := map[string]any{"statement_id": 0}
	if len(series) > 0 {
		result["series"] = series
	}
	payload, _ := json.Marshal(map[string]any{"results": []any{result}})
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(payload)
}

// parseFormBody parses a urlencoded body (Keys merged; first wins).
func parseFormBody(body string) (map[string]string, error) {
	values := map[string]string{}
	for _, pair := range strings.Split(body, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		decodedKey, err := urlUnescape(key)
		if err != nil {
			return nil, err
		}
		decodedValue, err := urlUnescape(value)
		if err != nil {
			return nil, err
		}
		if _, exists := values[decodedKey]; !exists {
			values[decodedKey] = decodedValue
		}
	}
	return values, nil
}

// urlUnescape is a minimal %xx / '+' decoder.
func urlUnescape(text string) (string, error) {
	return strings.NewReplacer("+", " ").Replace(unescapePercent(text)), nil
}

func unescapePercent(text string) string {
	var out strings.Builder
	for index := 0; index < len(text); index++ {
		if text[index] == '%' && index+2 < len(text) {
			if value, err := strconv.ParseUint(text[index+1:index+3], 16, 8); err == nil {
				out.WriteByte(byte(value))
				index += 2
				continue
			}
		}
		out.WriteByte(text[index])
	}
	return out.String()
}

// planStatement routes a parsed statement to the planner.
func (r *Router) planStatement(ctx context.Context, statement *queryStatement, db string, epoch string) ([]influxSeries, *influxQLError) {
	switch statement.verb {
	case "show":
		return r.planShow(ctx, statement, db)
	default:
		return r.planSelect(ctx, statement, db, epoch)
	}
}

// planShow implements the SHOW statements.
func (r *Router) planShow(ctx context.Context, statement *queryStatement, db string) ([]influxSeries, *influxQLError) {

	database := statement.database
	if database == "" {
		database = db
	}
	switch statement.kind {
	case "databases":
		names, err := r.Engine.ListDatabases(ctx)
		if err != nil {
			return nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		values := make([][]any, 0, len(names))
		for _, name := range names {
			values = append(values, []any{name})
		}
		return []influxSeries{{Name: "databases", Columns: []string{"name"}, Values: values}}, nil
	case "measurements":
		return r.measurementSeries(ctx, database, "measurements", nil)
	case "tag keys":
		return r.tagKeySeries(ctx, database, statement)
	case "tag values":
		return r.tagValueSeries(ctx, database, statement)
	case "field keys":
		return r.fieldKeySeries(ctx, database, statement)
	case "retention policies":
		summaries, err := r.Engine.ListMetrics(ctx, database)
		if err != nil {
			return nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		duration := "0s"
		if summaries != nil {
			duration = "infinite"
		}
		_ = duration
		// Fabricated default policy row (the engine has no retention policy registry).
		row := []any{"autogen", "0s", "168h", 1, true}
		return []influxSeries{{
			Name:    database,
			Columns: []string{"name", "duration", "shardGroupDuration", "replicaN", "default"},
			Values:  [][]any{row},
		}}, nil
	default:
		return nil, unsupportedStatement("SHOW " + strings.ToUpper(statement.kind))
	}
}

// unfoldedEntry is one unfolded folded metric with its tags.
type unfoldedEntry struct {
	measurement string
	field       string
	tags        map[string]string
	valueType   types.ValueType
}

// unfoldDatabase unfolds every folded metric of one database (unmapped counted).
func (r *Router) unfoldDatabase(ctx context.Context, database string, measurement string) ([]unfoldedEntry, *influxQLError) {
	summaries, err := r.Engine.ListMetrics(ctx, database)
	if err != nil {
		return nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
	}
	prefix := r.Config.CompatInfluxMetricPrefix + escapeComponent(measurement)
	entries := []unfoldedEntry{}
	for _, summary := range summaries {
		name := summary.Metric
		if measurement != "" {
			if !strings.HasPrefix(name, prefix+"|") && name != prefix {
				continue
			}
		}
		if r.Config.CompatInfluxMetricPrefix != "" && !strings.HasPrefix(name, r.Config.CompatInfluxMetricPrefix) {
			continue
		}
		m, f, tags, ok := unfoldMetricName(r.Config.CompatInfluxMetricPrefix, name)
		if !ok || (measurement != "" && m != measurement) {
			r.Stats.add(func(s *StatsSnapshot) *int64 { return &s.UnmappedMetrics }, 1)
			continue
		}
		entries = append(entries, unfoldedEntry{measurement: m, field: f, tags: tags, valueType: summary.ValueType})
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].measurement != entries[right].measurement {
			return entries[left].measurement < entries[right].measurement
		}
		return entries[left].field < entries[right].field
	})
	return entries, nil
}

// measurementSeries renders SHOW MEASUREMENTS.
func (r *Router) measurementSeries(ctx context.Context, database string, name string, filters []tagFilter) ([]influxSeries, *influxQLError) {
	entries, qErr := r.unfoldDatabase(ctx, database, "")
	if qErr != nil {
		return nil, qErr
	}
	seen := map[string]bool{}
	names := []string{}
	for _, entry := range entries {
		if !matchesFilters(entry.tags, filters) || seen[entry.measurement] {
			continue
		}
		seen[entry.measurement] = true
		names = append(names, entry.measurement)
	}
	sort.Strings(names)
	values := make([][]any, 0, len(names))
	for _, entry := range names {
		values = append(values, []any{entry})
	}
	return []influxSeries{{Name: name, Columns: []string{"name"}, Values: values}}, nil
}

// matchesFilters applies the tag =/!= filters (missing tag matches != only).
func matchesFilters(tags map[string]string, filters []tagFilter) bool {
	for _, filter := range filters {
		value, ok := tags[filter.key]
		if filter.negate {
			if ok && value == filter.value {
				return false
			}
			continue
		}
		if !ok || value != filter.value {
			return false
		}
	}
	return true
}

// tagKeySeries renders SHOW TAG KEYS [FROM m].
func (r *Router) tagKeySeries(ctx context.Context, database string, statement *queryStatement) ([]influxSeries, *influxQLError) {
	entries, qErr := r.unfoldDatabase(ctx, database, statement.measurement)
	if qErr != nil {
		return nil, qErr
	}
	seen := map[string]bool{}
	keys := []string{}
	for _, entry := range entries {
		for key := range entry.tags {
			if !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	values := make([][]any, 0, len(keys))
	for _, key := range keys {
		values = append(values, []any{key})
	}
	name := statement.measurement
	return []influxSeries{{Name: name, Columns: []string{"tagKey"}, Values: values}}, nil
}

// tagValueSeries renders SHOW TAG VALUES FROM m WITH KEY = "k".
func (r *Router) tagValueSeries(ctx context.Context, database string, statement *queryStatement) ([]influxSeries, *influxQLError) {
	entries, qErr := r.unfoldDatabase(ctx, database, statement.measurement)
	if qErr != nil {
		return nil, qErr
	}
	values := [][]any{}
	for _, entry := range entries {
		if value, ok := entry.tags[statement.tagKey]; ok {
			values = append(values, []any{statement.tagKey, value})
		}
	}
	sort.Slice(values, func(left, right int) bool {
		return values[left][1].(string) < values[right][1].(string)
	})
	name := statement.measurement
	return []influxSeries{{Name: name, Columns: []string{"key", "value"}, Values: values}}, nil
}

// valueTypeNames maps the storage types to the InfluxQL type names.
var valueTypeNames = map[types.ValueType]string{
	types.TypeFloat64: "float",
	types.TypeInt64:   "integer",
	types.TypeBool:    "boolean",
	types.TypeString:  "string",
}

// fieldKeySeries renders SHOW FIELD KEYS [FROM m].
func (r *Router) fieldKeySeries(ctx context.Context, database string, statement *queryStatement) ([]influxSeries, *influxQLError) {
	entries, qErr := r.unfoldDatabase(ctx, database, statement.measurement)
	if qErr != nil {
		return nil, qErr
	}
	values := [][]any{}
	for _, entry := range entries {
		typeName := "float"
		if named, ok := valueTypeNames[entry.valueType]; ok {
			typeName = named
		}
		values = append(values, []any{entry.field, typeName})
	}
	return []influxSeries{{Name: statement.measurement, Columns: []string{"fieldKey", "fieldType"}, Values: values}}, nil
}

// planSelect plans one SELECT statement over the native primitives.
func (r *Router) planSelect(ctx context.Context, statement *queryStatement, db string, epoch string) ([]influxSeries, *influxQLError) {

	entries, qErr := r.unfoldDatabase(ctx, db, statement.measurement)
	if qErr != nil {
		return nil, qErr
	}
	// Tag filters.
	filtered := []unfoldedEntry{}
	for _, entry := range entries {
		if matchesFilters(entry.tags, statement.tagFilters) {
			filtered = append(filtered, entry)
		}
	}
	if len(filtered) == 0 {
		return []influxSeries{}, nil
	}
	sort.Slice(filtered, func(left, right int) bool {
		return foldSortKey(filtered[left].tags, filtered[left].measurement, filtered[left].field) <
			foldSortKey(filtered[right].tags, filtered[right].measurement, filtered[right].field)
	})

	// Time bounds from the AND-combined WHERE conditions (nil = unbounded).
	now := compatNowMillis()
	var start, end int64
	latest := int64(math.MinInt64)
	for _, entry := range filtered {
		// The latest timestamp needs a cheap probe: use QueryLast.
		point, err := r.Engine.QueryLast(ctx, db, foldedNameOf(r.Config.CompatInfluxMetricPrefix, entry), types.LastOptions{})
		if err == nil && point != nil && point.Timestamp > latest {
			latest = point.Timestamp
		}
	}
	if statement.timeLower != nil {
		start = *statement.timeLower
	}
	switch {
	case statement.timeUpper != nil:
		end = *statement.timeUpper
	case statement.groupByTime > 0:
		end = latest
		if end < start {
			end = start
		}
	default:
		end = now
	}
	if statement.timeUpper == nil && statement.timeLower == nil && latest == int64(math.MinInt64) {
		// No data at all: empty series for aggregates, empty raw.
		return []influxSeries{}, nil
	}

	if statement.groupByTime == 0 {
		return r.planRawSelect(ctx, statement, db, filtered, start, end, epoch)
	}
	return r.planWindowedSelect(ctx, statement, db, filtered, start, end, epoch)
}

// foldedNameOf recomputes the folded metric name of an entry.
func foldedNameOf(prefix string, entry unfoldedEntry) string {
	return foldMetricName(prefix, entry.measurement, entry.field, entry.tags, true)
}

// foldSortKey is the series ordering key (name, then JSON of tags, then field).
func foldSortKey(tags map[string]string, measurement string, field string) string {
	keys := make([]string, 0, len(tags))
	for key := range tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	builder.WriteString(measurement)
	builder.WriteString("|")
	builder.WriteString(field)
	for _, key := range keys {
		builder.WriteString("|")
		builder.WriteString(key)
		builder.WriteString("=")
		builder.WriteString(tags[key])
	}
	return builder.String()
}

// planRawSelect implements the ungrouped SELECT (offset/limit applied in the adapter).
func (r *Router) planRawSelect(ctx context.Context, statement *queryStatement, db string,
	entries []unfoldedEntry, start int64, end int64, epoch string) ([]influxSeries, *influxQLError) {

	series := []influxSeries{}
	for _, entry := range entries {
		metricName := foldedNameOf(r.Config.CompatInfluxMetricPrefix, entry)
		limit := r.Config.QueryDefaultLimit
		if statement.limit > 0 {
			limit = int(statement.limit) + int(statement.offset)
		}
		result, err := r.Engine.QueryRange(ctx, db, metricName, types.RangeOptions{
			Start: start, End: end, Limit: limit, Order: "asc",
		})
		if err != nil {
			return nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		points := result.Points
		if statement.offset > 0 && int(statement.offset) < len(points) {
			points = points[statement.offset:]
		} else if statement.offset > 0 {
			points = nil
		}
		if statement.limit > 0 && len(points) > int(statement.limit) {
			points = points[:statement.limit]
		}
		if statement.field != "*" && statement.function == "" {
			// A raw single field: already the only field of this folded metric.
			_ = statement.field
		}
		series = append(series, buildRawSeries(entry, points, epoch, statement.orderDesc))
	}
	return series, nil
}

// buildRawSeries renders {time, value} rows (raw SELECT).
func buildRawSeries(entry unfoldedEntry, points []types.Point, epoch string, desc bool) influxSeries {
	values := make([][]any, 0, len(points))
	for index := 0; index < len(points); index++ {
		point := points[index]
		if desc {
			point = points[len(points)-1-index]
		}
		values = append(values, []any{formatTime(point.Timestamp, epoch), wireValue(point.Value)})
	}
	return influxSeries{
		Name:    entry.measurement,
		Columns: []string{"time", entry.field},
		Values:  values,
		Tags:    nonEmptyTags(entry.tags),
	}
}

// wireValue renders a core value for InfluxQL rows (i64 as number).
func wireValue(value types.Value) any {
	switch value.Type() {
	case types.TypeInt64:
		i64, _ := value.AsInt64()
		return i64
	case types.TypeBool:
		bl, _ := value.AsBool()
		return bl
	case types.TypeString:
		str, _ := value.AsString()
		return str
	default:
		f64, _ := value.AsFloat64()
		return f64
	}
}

// nonEmptyTags returns nil for an empty tag set (the key is omitted on the wire).
func nonEmptyTags(tags map[string]string) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	return tags
}

// formatTime renders the time column (ISO by default, epoch units on request).
func formatTime(ms int64, epoch string) any {
	switch epoch {
	case "":
		return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z07:00")
	case "ns":
		return ms * 1_000_000
	case "us", "u":
		return ms * 1_000
	case "ms":
		return ms
	case "s":
		return ms / 1_000
	case "m":
		return ms / 60_000
	case "h":
		return ms / 3_600_000
	default:
		return ms
	}
}

// planWindowedSelect implements GROUP BY time(...) aggregation (mean = sum/count equal weight).
func (r *Router) planWindowedSelect(ctx context.Context, statement *queryStatement, db string,
	entries []unfoldedEntry, start int64, end int64, epoch string) ([]influxSeries, *influxQLError) {

	windowMs := statement.groupByTime
	if end < start {
		end = start
	}
	// Epoch-aligned windows and the window cap.
	firstWindow := ((start + windowMs - 1) / windowMs) * windowMs
	windowCount := 0
	if end >= firstWindow {
		windowCount = int((end-firstWindow)/windowMs) + 1
	}
	if windowCount > types.MaxAggregateWindows {
		return nil, &influxQLError{status: 400, code: "invalid",
			message: "Too many aggregation windows"}
	}

	series := []influxSeries{}
	for _, entry := range entries {
		metricName := foldedNameOf(r.Config.CompatInfluxMetricPrefix, entry)
		rows := [][]any{}
		var previous any
		for windowIndex := 0; windowIndex < windowCount; windowIndex++ {
			windowStart := firstWindow + int64(windowIndex)*windowMs
			windowEnd := windowStart + windowMs
			row, rowValue, qErr := r.aggregateWindow(ctx, statement, db, metricName, windowStart, windowEnd)
			if qErr != nil {
				return nil, qErr
			}
			if row == nil {
				// fill=none skips the window; others materialize the fill value.
				switch statement.fill {
				case "none":
					continue
				case "zero":
					rows = append(rows, []any{formatTime(windowStart, epoch), int64(0)})
				case "previous":
					if previous != nil {
						rows = append(rows, []any{formatTime(windowStart, epoch), previous})
					}
				default: // "" and "null"
					rows = append(rows, []any{formatTime(windowStart, epoch), nil})
				}
				continue
			}
			previous = rowValue
			rows = append(rows, row)
		}
		series = append(series, influxSeries{
			Name:    entry.measurement,
			Columns: []string{"time", statement.function},
			Values:  rows,
			Tags:    nonEmptyTags(entry.tags),
		})
	}
	return series, nil
}

// aggregateWindow computes one window row for the selected function.
func (r *Router) aggregateWindow(ctx context.Context, statement *queryStatement, db string,
	metricName string, windowStart int64, windowEnd int64) ([]any, any, *influxQLError) {

	switch statement.function {
	case "count":
		count, err := r.Engine.QueryCount(ctx, db, metricName, types.CountOptions{
			Start: windowStart, End: windowEnd - 1, Exact: true,
		})
		if err != nil {
			return nil, nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		row := []any{formatTime(windowStart, ""), count}
		return row, count, nil
	case "min", "max", "last":
		windows, err := r.Engine.QueryAggregate(ctx, db, metricName, types.AggregateOptions{
			Start: windowStart, End: windowEnd - 1, Type: statement.function, WindowMs: windowEnd - windowStart,
		})
		if err != nil {
			return nil, nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		if len(windows) == 0 || windows[0].Count == 0 {
			return nil, nil, nil
		}
		value := wireValue(windows[0].Value)
		return []any{formatTime(windowStart, ""), value}, value, nil
	case "sum", "mean":
		windows, err := r.Engine.QueryAggregate(ctx, db, metricName, types.AggregateOptions{
			Start: windowStart, End: windowEnd - 1, Type: "sum", WindowMs: windowEnd - windowStart,
		})
		if err != nil {
			return nil, nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		if len(windows) == 0 || windows[0].Count == 0 {
			return nil, nil, nil
		}
		sum, _ := windows[0].Value.AsFloat64()
		value := any(sum)
		if statement.function == "mean" {
			value = sum / float64(windows[0].Count)
		}
		return []any{formatTime(windowStart, ""), value}, value, nil
	case "first":
		result, err := r.Engine.QueryRange(ctx, db, metricName, types.RangeOptions{
			Start: windowStart, End: windowEnd - 1, Limit: 1, Order: "asc",
		})
		if err != nil {
			return nil, nil, &influxQLError{status: 500, code: "internal error", message: err.Error()}
		}
		if len(result.Points) == 0 {
			return nil, nil, nil
		}
		value := wireValue(result.Points[0].Value)
		return []any{formatTime(windowStart, ""), value}, value, nil
	default:
		return nil, nil, unsupportedStatement(strings.ToUpper(statement.function) + "()")
	}
}
