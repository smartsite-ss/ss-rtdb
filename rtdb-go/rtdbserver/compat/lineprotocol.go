// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// The compat Line Protocol parser (Go counterpart of compat/influx/line-protocol.ts). Differences
// from the native parser: it never rejects the whole document (issues are collected per line),
// one line may carry a field set (one point per field), bare integer text is f64 (only the `i`
// suffix selects i64), timestamps carry a precision multiplier and duplicate keys are per-line
// errors. Folding decisions come from the caller via CompatParseOptions.

package compat

import (
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
)

// CompatIssue is one invalid line (1-based line number + message).
type CompatIssue struct {
	Line    int
	Message string
}

// CompatParseOptions carries the folding configuration and the resolved timestamp precision.
type CompatParseOptions struct {
	MetricPrefix string
	// FoldTags mirrors tagFolding=metric (false = ignore: parse then drop, counted).
	FoldTags bool
	// RejectMultiField mirrors fieldFolding=reject.
	RejectMultiField bool
	// Precision is the resolved request precision (absent = ns).
	Precision precisionFactor
}

// CompatParseResult is the outcome of one document parse.
type CompatParseResult struct {
	Points      []types.WritePoint
	Issues      []CompatIssue
	TagsFolded  int
	TagsDropped int
}

// precision multipliers: how many milliseconds one unit contributes (numerator/denominator form
// for the ns/us truncation).
type precisionFactor struct {
	multiplier int64 // applied when divisor == 1
	divisor    int64 // 1e6 for ns, 1e3 for us, 1 otherwise
}

var precisionTable = map[string]precisionFactor{
	"ns":           {1, 1_000_000},
	"nanosecond":   {1, 1_000_000},
	"nanoseconds":  {1, 1_000_000},
	"us":           {1, 1_000},
	"µs":           {1, 1_000},
	"microsecond":  {1, 1_000},
	"microseconds": {1, 1_000},
	"ms":           {1, 1},
	"millisecond":  {1, 1},
	"milliseconds": {1, 1},
	"s":            {1_000, 1},
	"sec":          {1_000, 1},
	"second":       {1_000, 1},
	"seconds":      {1_000, 1},
	"m":            {60_000, 1},
	"min":          {60_000, 1},
	"minute":       {60_000, 1},
	"minutes":      {60_000, 1},
	"h":            {3_600_000, 1},
	"hour":         {3_600_000, 1},
	"hours":        {3_600_000, 1},
}

// parsePrecision resolves the precision parameter (absent = ns; unknown = error).
func parsePrecision(text string) (precisionFactor, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(text))
	if trimmed == "" {
		return precisionTable["ns"], true
	}
	factor, ok := precisionTable[trimmed]
	return factor, ok
}

// ParseCompatLineProtocol parses a whole document; invalid lines become issues instead of failing.
func ParseCompatLineProtocol(text string, nowMs int64, options CompatParseOptions) CompatParseResult {
	result := CompatParseResult{Points: []types.WritePoint{}}
	for index, line := range strings.Split(text, "\n") {
		lineNumber := index + 1
		line = strings.TrimSuffix(line, "\r")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		points, folded, dropped, err := parseCompatLine(line, nowMs, options)
		if err != nil {
			result.Issues = append(result.Issues, CompatIssue{Line: lineNumber, Message: err.Error()})
			continue
		}
		result.Points = append(result.Points, points...)
		result.TagsFolded += folded
		result.TagsDropped += dropped
	}
	return result
}

// parseCompatLine parses one line into one point per field key.
func parseCompatLine(line string, nowMs int64, options CompatParseOptions) ([]types.WritePoint, int, int, error) {
	// First unescaped space splits the head (measurement + tags) from the field set.
	spaceIndex := findUnescaped(line, 0, ' ', false)
	if spaceIndex < 0 {
		return nil, 0, 0, compatError("Missing field set")
	}
	head := unescapeKey(line[:spaceIndex])
	rest := strings.TrimLeft(line[spaceIndex+1:], " ")

	// Head: split on unescaped commas; first segment is the measurement.
	headSegments := splitUnescapedQuoteAware(head, ',')
	measurement := unescapeKey(headSegments[0])
	if measurement == "" {
		return nil, 0, 0, compatError("Missing measurement")
	}
	tags := map[string]string{}
	for _, segment := range headSegments[1:] {
		equals := indexUnescaped(segment, '=')
		if equals <= 0 {
			return nil, 0, 0, compatError("Malformed tag segment: " + segment)
		}
		key := unescapeKey(segment[:equals])
		if _, duplicate := tags[key]; duplicate {
			return nil, 0, 0, compatError("Duplicate tag key: " + key)
		}
		tags[key] = unescapeKey(segment[equals+1:])
	}

	// Field set + optional timestamp: split at the first unescaped space outside quotes.
	fields, timestampToken := splitFieldSetAndTimestamp(rest)
	pairs, err := parseFieldSet(fields)
	if err != nil {
		return nil, 0, 0, err
	}
	if options.RejectMultiField && len(pairs) > 1 {
		return nil, 0, 0, compatError("Multi-field line is rejected by fieldFolding=reject")
	}

	timestampMs, err := compatTimestampWithFactor(timestampToken, options.Precision, nowMs)
	if err != nil {
		return nil, 0, 0, err
	}

	points := make([]types.WritePoint, 0, len(pairs))
	for _, pair := range pairs {
		metricName := foldMetricName(options.MetricPrefix, measurement, pair.key, tags, options.FoldTags)
		if len(metricName) > types.MetricNameMaxBytes || strings.ContainsFunc(metricName, isControlRune) {
			return nil, 0, 0, compatError("Folded metric name is invalid or too long: " + metricName)
		}
		points = append(points, types.WritePoint{
			Metric: metricName,
			Point:  types.Point{Timestamp: timestampMs, Value: pair.value},
		})
	}
	if options.FoldTags {
		return points, len(tags) * len(points), 0, nil
	}
	return points, 0, len(tags) * len(points), nil
}

// isControlRune reports whether the rune is an ASCII control character or DEL.
func isControlRune(character rune) bool {
	return character < 0x20 || character == 0x7f
}

// compatError is a small error type for per-line issues.
type compatError string

func (e compatError) Error() string { return string(e) }

// fieldPair is one parsed `key=value` of the field set.
type fieldPair struct {
	key   string
	value types.Value
}

// parseFieldSet splits and decodes the field set.
func parseFieldSet(fields string) ([]fieldPair, error) {
	segments := splitUnescapedQuoteAware(fields, ',')
	pairs := make([]fieldPair, 0, len(segments))
	seen := map[string]bool{}
	for _, segment := range segments {
		equals := indexUnescaped(segment, '=')
		if equals <= 0 {
			return nil, compatError("Malformed field segment: " + segment)
		}
		key := unescapeKey(segment[:equals])
		if seen[key] {
			return nil, compatError("Duplicate field key: " + key)
		}
		seen[key] = true
		value, err := parseFieldValue(segment[equals+1:])
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, fieldPair{key: key, value: value})
	}
	return pairs, nil
}

// parseFieldValue decodes one field value (compat rules: bare integer = f64).
func parseFieldValue(token string) (types.Value, error) {
	if token == "" {
		return types.Value{}, compatError("Unsupported field value: (empty)")
	}
	if strings.HasPrefix(token, "\"") {
		if len(token) < 2 || !strings.HasSuffix(token, "\"") {
			return types.Value{}, compatError("String value is missing the closing quote")
		}
		inner := unescapeQuoted(token[1 : len(token)-1])
		if len(inner) > types.StringValueMaxBytes {
			return types.Value{}, compatError("String value exceeds 256 bytes")
		}
		return types.Text(inner), nil
	}
	lowered := strings.ToLower(token)
	if lowered == "true" || lowered == "t" {
		return types.Bool(true), nil
	}
	if lowered == "false" || lowered == "f" {
		return types.Bool(false), nil
	}
	if strings.HasSuffix(token, "i") {
		body := token[:len(token)-1]
		i64, err := strconv.ParseInt(body, 10, 64)
		if err != nil || i64 > types.Int64MaxSafeInteger || i64 < -types.Int64MaxSafeInteger {
			return types.Value{}, compatError("Integer value is invalid or exceeds the ±2^53 range: " + token)
		}
		return types.Int64(i64), nil
	}
	if strings.HasSuffix(token, "u") {
		return types.Value{}, compatError("Unsigned field values are not supported: " + token)
	}
	if isDecimalText(token) {
		// Compat decision: bare integer text is f64 (only `i` selects i64).
		f64, err := strconv.ParseFloat(token, 64)
		if err == nil && !math.IsInf(f64, 0) && !math.IsNaN(f64) {
			return types.Float64(f64), nil
		}
	}
	f64, err := strconv.ParseFloat(token, 64)
	if err != nil || strings.ContainsAny(token, "_xXpP") || math.IsInf(f64, 0) || math.IsNaN(f64) {
		return types.Value{}, compatError("Unsupported field value: " + token)
	}
	return types.Float64(f64), nil
}

// isDecimalText reports whether the token is an optionally signed decimal integer.
func isDecimalText(token string) bool {
	body := strings.TrimPrefix(strings.TrimPrefix(token, "+"), "-")
	if body == "" {
		return false
	}
	for _, character := range body {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

// unescapeKey resolves the four key escapes (`\,` `\ ` `\=` `\\`).
func unescapeKey(text string) string {
	replacer := strings.NewReplacer(`\,`, ",", `\ `, " ", `\=`, "=", `\\`, `\`)
	return replacer.Replace(text)
}

// unescapeQuoted resolves the `\"` and `\\` escapes inside a quoted field value.
func unescapeQuoted(text string) string {
	replacer := strings.NewReplacer(`\"`, `"`, `\\`, `\`)
	return replacer.Replace(text)
}

// findUnescaped returns the index of the first non-escaped occurrence of the byte.
func findUnescaped(text string, start int, target byte, quoteAware bool) int {
	escaped := false
	for index := start; index < len(text); index++ {
		character := text[index]
		if escaped {
			escaped = false
			continue
		}
		if character == '\\' {
			escaped = true
			continue
		}
		if quoteAware && character == '"' {
			// Skip the whole quoted span.
			index++
			for index < len(text) {
				if text[index] == '\\' {
					index++
				} else if text[index] == '"' {
					break
				}
				index++
			}
			continue
		}
		if character == target {
			return index
		}
	}
	return -1
}

// splitUnescapedQuoteAware splits on non-escaped separators (quote-aware for field sets).
func splitUnescapedQuoteAware(text string, separator byte) []string {
	parts := []string{}
	current := strings.Builder{}
	escaped := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if escaped {
			current.WriteByte(character)
			escaped = false
			continue
		}
		if character == '\\' {
			current.WriteByte(character)
			escaped = true
			continue
		}
		if character == '"' {
			// Copy the whole quoted span verbatim.
			current.WriteByte(character)
			index++
			for index < len(text) {
				current.WriteByte(text[index])
				if text[index] == '\\' && index+1 < len(text) {
					index++
					current.WriteByte(text[index])
				} else if text[index] == '"' {
					break
				}
				index++
			}
			continue
		}
		if character == separator {
			parts = append(parts, current.String())
			current.Reset()
			continue
		}
		current.WriteByte(character)
	}
	parts = append(parts, current.String())
	return parts
}

// splitFieldSetAndTimestamp separates the field set from the timestamp token.
func splitFieldSetAndTimestamp(rest string) (string, string) {
	spaceIndex := findUnescaped(rest, 0, ' ', true)
	if spaceIndex < 0 {
		return rest, ""
	}
	return rest[:spaceIndex], strings.TrimSpace(rest[spaceIndex+1:])
}

// compatTimestampWithFactor converts the integer timestamp from the request precision to
// milliseconds (BigInt-exact for huge ns values, truncating toward zero like the reference).
func compatTimestampWithFactor(token string, factor precisionFactor, nowMs int64) (int64, error) {
	if token == "" {
		return nowMs, nil
	}
	if !isDecimalText(token) {
		return 0, compatError("Invalid timestamp: " + token)
	}
	value, ok := new(big.Int).SetString(strings.TrimPrefix(token, "+"), 10)
	if !ok {
		return 0, compatError("Invalid timestamp: " + token)
	}
	var milliseconds *big.Int
	if factor.divisor == 1 {
		milliseconds = new(big.Int).Mul(value, big.NewInt(factor.multiplier))
	} else {
		milliseconds = new(big.Int).Quo(value, big.NewInt(factor.divisor))
	}
	limit := big.NewInt(types.Int64MaxSafeInteger)
	if milliseconds.Cmp(limit) > 0 || milliseconds.Cmp(new(big.Int).Neg(limit)) < 0 {
		return 0, compatError("Timestamp exceeds the safe integer range: " + token)
	}
	return milliseconds.Int64(), nil
}

// mergeSameMillisecond merges in-request points that share (metric, timestamp ms). The policy
// `last` keeps the later point, `first` the earlier; the merge count is returned either way.
func mergeSameMillisecond(points []types.WritePoint, keepLast bool) ([]types.WritePoint, int) {
	type key struct {
		metric    string
		timestamp int64
	}
	merged := 0
	indexByKey := make(map[key]int, len(points))
	result := make([]types.WritePoint, 0, len(points))
	for _, point := range points {
		k := key{metric: point.Metric, timestamp: point.Timestamp}
		existingIndex, ok := indexByKey[k]
		if !ok {
			indexByKey[k] = len(result)
			result = append(result, point)
			continue
		}
		merged++
		if keepLast {
			result[existingIndex] = point
		}
	}
	return result, merged
}
