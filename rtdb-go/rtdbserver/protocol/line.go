// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Line Protocol line parsing (Detailed Design §3.1 "Line Protocol compatibility"). Syntax:
// `metric[,tag=value...] <value> [ts]`. The tag section is parsed but ignored (accumulating
// tagsIgnored); timestamps are nanoseconds truncated to milliseconds (default = current time);
// value detection: true/false/t/f → bool, "..." → string, integer text without a decimal point or
// with an `i` suffix → i64, otherwise f64; a leading `key=` field key is stripped; blank lines and
// `#` comments are skipped; any invalid line rejects the whole batch (E_INVALID_POINT, the details
// carry the line numbers).

package protocol

import (
	"math"
	"math/big"
	"strconv"
	"strings"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
)

// LineProtocolResult carries the parsed points and the accumulated ignored tag count.
type LineProtocolResult struct {
	Points      []types.WritePoint
	TagsIgnored int
}

// ParseLineProtocol parses a whole line-protocol document; one invalid line rejects the batch.
func ParseLineProtocol(text string, nowMs int64) (LineProtocolResult, error) {
	result := LineProtocolResult{Points: []types.WritePoint{}}
	var issues []string
	var lineNumbers []any
	for index, line := range strings.Split(text, "\n") {
		lineNumber := index + 1
		line = strings.TrimSuffix(line, "\r")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		point, tagsIgnored, err := parseLine(line, nowMs)
		if err != nil {
			issues = append(issues, "Line "+strconv.Itoa(lineNumber)+": "+err.Error())
			lineNumbers = append(lineNumbers, lineNumber)
			continue
		}
		result.Points = append(result.Points, point)
		result.TagsIgnored += tagsIgnored
	}
	if len(issues) > 0 {
		return LineProtocolResult{}, NewErrorWithDetails(rtdberrors.CodeInvalidPoint, lineNumbers,
			"Line Protocol contains invalid lines (%s)", strings.Join(issues, "; "))
	}
	return result, nil
}

// parseLine parses one physical line into a write point.
func parseLine(line string, nowMs int64) (types.WritePoint, int, error) {
	firstSpace := strings.IndexByte(line, ' ')
	if firstSpace < 0 {
		return types.WritePoint{}, 0, NewError(rtdberrors.CodeInvalidPoint, "Missing field value")
	}
	head := line[:firstSpace]
	remainder := strings.TrimSpace(line[firstSpace+1:])
	if remainder == "" {
		return types.WritePoint{}, 0, NewError(rtdberrors.CodeInvalidPoint, "Missing field value")
	}

	headParts := strings.Split(head, ",")
	metricName := headParts[0]
	if metricName == "" {
		return types.WritePoint{}, 0, NewError(rtdberrors.CodeInvalidPoint, "Missing metric name")
	}
	tagsIgnored := len(headParts) - 1

	valueSection := stripFieldKey(remainder)
	var valueToken string
	var timestampToken string
	if strings.HasPrefix(valueSection, "\"") {
		endQuote := findClosingQuote(valueSection)
		if endQuote < 0 {
			return types.WritePoint{}, 0, NewError(rtdberrors.CodeInvalidPoint,
				"String value is missing the closing quote")
		}
		valueToken = valueSection[:endQuote+1]
		timestampToken = strings.TrimSpace(valueSection[endQuote+1:])
	} else {
		spaceIndex := strings.IndexByte(valueSection, ' ')
		if spaceIndex < 0 {
			valueToken = valueSection
		} else {
			valueToken = valueSection[:spaceIndex]
			timestampToken = strings.TrimSpace(valueSection[spaceIndex+1:])
		}
	}

	value, err := decodeValueToken(valueToken)
	if err != nil {
		return types.WritePoint{}, 0, err
	}
	timestamp := nowMs
	if timestampToken != "" {
		timestamp, err = parseNanosecondTimestamp(timestampToken)
		if err != nil {
			return types.WritePoint{}, 0, err
		}
	}
	return types.WritePoint{
		Metric: metricName,
		Point:  types.Point{Timestamp: timestamp, Value: value},
	}, tagsIgnored, nil
}

// stripFieldKey removes a leading `key=` field key (an equals sign after a space or quote is part
// of the value and not stripped).
func stripFieldKey(text string) string {
	equalsIndex := strings.IndexByte(text, '=')
	if equalsIndex < 0 {
		return text
	}
	spaceIndex := strings.IndexByte(text, ' ')
	if spaceIndex >= 0 && spaceIndex < equalsIndex {
		return text
	}
	quoteIndex := strings.IndexByte(text, '"')
	if quoteIndex >= 0 && quoteIndex < equalsIndex {
		return text
	}
	return strings.TrimSpace(text[equalsIndex+1:])
}

// findClosingQuote returns the index of the closing quote, honoring backslash escapes.
func findClosingQuote(text string) int {
	for index := 1; index < len(text); index++ {
		character := text[index]
		if character == '\\' {
			index++
			continue
		}
		if character == '"' {
			return index
		}
	}
	return -1
}

// decodeValueToken detects the value type of one field token.
func decodeValueToken(token string) (types.Value, error) {
	if token == "" {
		return types.Value{}, NewError(rtdberrors.CodeInvalidPoint, "Field value is empty")
	}

	lowered := strings.ToLower(token)
	if lowered == "true" || lowered == "t" {
		return types.Bool(true), nil
	}
	if lowered == "false" || lowered == "f" {
		return types.Bool(false), nil
	}

	if strings.HasPrefix(token, "\"") {
		if len(token) < 2 || !strings.HasSuffix(token, "\"") {
			return types.Value{}, NewError(rtdberrors.CodeInvalidPoint, "String value quotes are unbalanced")
		}
		return types.Text(unescapeString(token[1 : len(token)-1])), nil
	}

	if strings.HasSuffix(token, "i") {
		return parseIntegerLiteral(token[:len(token)-1])
	}
	// S8 protocol decision: integer text without a decimal point → i64.
	if isDecimalString(token) {
		return parseIntegerLiteral(token)
	}

	// Go's ParseFloat accepts Go-literal extensions ("1_000", hex floats) that JS Number() rejects;
	// only accept the plain decimal/scientific shape shared with the reference implementation.
	f64, err := strconv.ParseFloat(token, 64)
	if err != nil || strings.ContainsAny(token, "_xXpP") || math.IsInf(f64, 0) || math.IsNaN(f64) {
		return types.Value{}, NewError(rtdberrors.CodeInvalidPoint, "Failed to parse field value: %s", token)
	}
	return types.Float64(f64), nil
}

// parseIntegerLiteral parses a decimal integer literal into an i64 value.
func parseIntegerLiteral(token string) (types.Value, error) {
	if !isDecimalString(token) {
		return types.Value{}, NewError(rtdberrors.CodeInvalidPoint, "Invalid integer literal: %s", token)
	}
	i64, err := strconv.ParseInt(token, 10, 64)
	if err != nil {
		return types.Value{}, NewError(rtdberrors.CodeInvalidPoint, "Invalid integer literal: %s", token)
	}
	return types.Int64(i64), nil
}

// parseNanosecondTimestamp parses a (possibly huge) nanosecond timestamp and truncates to
// milliseconds, rejecting results beyond the safe integer range (mirrors the BigInt reference).
func parseNanosecondTimestamp(token string) (int64, error) {
	if !isDecimalString(token) {
		return 0, NewError(rtdberrors.CodeInvalidPoint, "Invalid timestamp: %s", token)
	}
	nanos, ok := new(big.Int).SetString(strings.TrimPrefix(token, "+"), 10)
	if !ok {
		return 0, NewError(rtdberrors.CodeInvalidPoint, "Invalid timestamp: %s", token)
	}
	milliseconds := new(big.Int).Div(nanos, big.NewInt(1_000_000))
	limit := big.NewInt(types.Int64MaxSafeInteger)
	if milliseconds.Cmp(limit) > 0 || milliseconds.Cmp(new(big.Int).Neg(limit)) < 0 {
		return 0, NewError(rtdberrors.CodeInvalidPoint,
			"Timestamp exceeds the safe integer range: %s", token)
	}
	return milliseconds.Int64(), nil
}

// unescapeString resolves the `\"` and `\\` escapes inside a quoted string token.
func unescapeString(text string) string {
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(text)
}
