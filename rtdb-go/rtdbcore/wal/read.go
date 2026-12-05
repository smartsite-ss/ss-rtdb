// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"unicode/utf8"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// Entry is one parsed WAL line. Value follows the codec convention: float64, int64, bool or string.
type Entry struct {
	MetricName string
	Timestamp  int64
	Value      any
	Quality    uint8
}

// Report is the read-side result for one day file.
type Report struct {
	DateNumber uint32
	Path       string
	// Entries are the points of every complete line, in write order.
	Entries []Entry
	// ValidBytes covers the complete lines (the retention boundary for RepairTail).
	ValidBytes int64
	// DiscardedTailBytes belongs to a trailing line without `\n` (power-loss half line).
	DiscardedTailBytes int64
	FileBytes          int64
}

var decimalIntegerPattern = regexp.MustCompile(`^-?\d+$`)

// ReadFile parses every complete line of a day file. A trailing half line is reported, not parsed; a
// malformed middle line is real corruption and yields E_CORRUPT_SEGMENT with the file name and line.
func ReadFile(path string, dateNumber uint32) (Report, error) {
	report := Report{DateNumber: dateNumber, Path: path}
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return report, nil
		}
		return report, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: read %s", path)
	}
	report.FileBytes = int64(len(content))

	cursor := 0
	lineNumber := 0
	for cursor < len(content) {
		newline := bytes.IndexByte(content[cursor:], '\n')
		if newline < 0 {
			break
		}
		lineNumber++
		line := bytes.TrimSpace(content[cursor : cursor+newline])
		if len(line) > 0 {
			entry, parseErr := parseLine(line)
			if parseErr != nil {
				return report, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, parseErr, "wal: %s line %d", path, lineNumber)
			}
			report.Entries = append(report.Entries, entry)
		}
		cursor += newline + 1
		report.ValidBytes = int64(cursor)
	}
	report.DiscardedTailBytes = report.FileBytes - report.ValidBytes
	return report, nil
}

// RepairTail truncates the trailing half line: the file shrinks to validBytes. It returns the discarded
// byte count (0 when the file is missing or already short enough).
func RepairTail(path string, validBytes int64) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: stat %s", path)
	}
	if validBytes < 0 {
		return 0, rtdberrors.New(rtdberrors.CodeInternal, "wal: negative valid byte count %d for %s", validBytes, path)
	}
	if validBytes >= info.Size() {
		return 0, nil
	}
	if err := os.Truncate(path, validBytes); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: truncate the partial line of %s", path)
	}
	return info.Size() - validBytes, nil
}

// encodeLine renders one point as a WAL line, byte-compatible with the reference writer: i64 values use
// decimal text plus `"vt":2`, and a non-zero quality adds `"q"`.
func encodeLine(point Point) ([]byte, error) {
	return appendLine(nil, point)
}

// appendLine renders one point as a WAL line and appends it to dst. Callers writing a whole batch use
// this to build one buffer per day file, so the batch becomes a single write instead of one write per
// point.
func appendLine(dst []byte, point Point) ([]byte, error) {
	if point.MetricName == "" {
		return nil, fmt.Errorf("metric name must not be empty")
	}
	dst = append(dst, `{"m":`...)
	dst = appendJSONString(dst, point.MetricName)
	dst = append(dst, `,"t":`...)
	dst = strconv.AppendInt(dst, point.Timestamp, 10)
	dst = append(dst, `,"v":`...)
	switch value := point.Value.(type) {
	case int64:
		dst = append(dst, '"')
		dst = strconv.AppendInt(dst, value, 10)
		dst = append(dst, `","vt":2`...)
	case float64:
		encoded, marshalErr := appendJSONFloat(dst, value)
		if marshalErr != nil {
			return nil, fmt.Errorf("f64 value %v: %w", value, marshalErr)
		}
		dst = encoded
	case bool:
		if value {
			dst = append(dst, "true"...)
		} else {
			dst = append(dst, "false"...)
		}
	case string:
		dst = appendJSONString(dst, value)
	default:
		return nil, fmt.Errorf("unsupported value type %T (want float64, int64, bool or string)", point.Value)
	}
	if point.Quality != 0 {
		dst = append(dst, `,"q":`...)
		dst = strconv.AppendInt(dst, int64(point.Quality), 10)
	}
	dst = append(dst, '}', '\n')
	return dst, nil
}

// appendJSONFloat renders a float64 exactly like encoding/json (shortest round-trip form, exponent
// form below 1e-6 or at/above 1e21, and the `e-09` → `e-9` cleanup), without allocating.
func appendJSONFloat(dst []byte, value float64) ([]byte, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("json: unsupported value: %v", value)
	}
	abs := math.Abs(value)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	dst = strconv.AppendFloat(dst, value, format, -1, 64)
	if format == 'e' {
		if n := len(dst); n >= 4 && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst, nil
}

const hexDigits = "0123456789abcdef"

// appendJSONString appends value as a JSON string literal with the same escaping as encoding/json with
// SetEscapeHTML(false): quote, backslash and control characters are escaped, invalid UTF-8 becomes
// U+FFFD, and U+2028/U+2029 stay escaped.
func appendJSONString(dst []byte, value string) []byte {
	dst = append(dst, '"')
	start := 0
	for index := 0; index < len(value); {
		if b := value[index]; b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' {
				index++
				continue
			}
			dst = append(dst, value[start:index]...)
			switch b {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xF])
			}
			index++
			start = index
			continue
		}
		decoded, size := utf8.DecodeRuneInString(value[index:])
		if decoded == utf8.RuneError && size == 1 {
			dst = append(dst, value[start:index]...)
			dst = append(dst, `\ufffd`...)
			index++
			start = index
			continue
		}
		if decoded == '\u2028' || decoded == '\u2029' {
			dst = append(dst, value[start:index]...)
			dst = append(dst, `\u202`...)
			dst = append(dst, hexDigits[decoded&0xF])
			index += size
			start = index
			continue
		}
		index += size
	}
	dst = append(dst, value[start:]...)
	dst = append(dst, '"')
	return dst
}

// parseLine decodes one line with JSON-number precision preserved (timestamps and i64 values never pass
// through float64 unless the text itself is fractional).
func parseLine(line []byte) (Entry, error) {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return Entry{}, fmt.Errorf("line is not valid JSON: %w", err)
	}
	record, ok := decoded.(map[string]any)
	if !ok {
		return Entry{}, fmt.Errorf("line is not a JSON object")
	}

	metricName, ok := record["m"].(string)
	if !ok || metricName == "" {
		return Entry{}, fmt.Errorf("line has an illegal metric name")
	}
	timestampRaw, ok := record["t"].(json.Number)
	if !ok {
		return Entry{}, fmt.Errorf("line has an illegal timestamp")
	}
	timestamp, err := parseInteger(timestampRaw)
	if err != nil {
		return Entry{}, fmt.Errorf("line has an illegal timestamp %q: %w", timestampRaw.String(), err)
	}

	quality := uint8(0)
	if raw, exists := record["q"]; exists {
		number, ok := raw.(json.Number)
		if !ok {
			return Entry{}, fmt.Errorf("line has illegal quality flags")
		}
		parsed, err := strconv.ParseInt(number.String(), 10, 64)
		if err != nil || parsed < 0 || parsed > 0xff {
			return Entry{}, fmt.Errorf("line has illegal quality flags %q", number.String())
		}
		quality = uint8(parsed)
	}

	value, err := parseValue(record)
	if err != nil {
		return Entry{}, err
	}
	return Entry{MetricName: metricName, Timestamp: timestamp, Value: value, Quality: quality}, nil
}

func parseValue(record map[string]any) (any, error) {
	raw, exists := record["v"]
	if !exists {
		return nil, fmt.Errorf("line has no value")
	}
	if typeRaw, hasType := record["vt"]; hasType {
		typeNumber, ok := typeRaw.(json.Number)
		if !ok {
			return nil, fmt.Errorf("line has an illegal value type %v", typeRaw)
		}
		valueType, err := strconv.ParseInt(typeNumber.String(), 10, 64)
		if err != nil || valueType != 2 {
			return nil, fmt.Errorf("line has an illegal i64 value type %q (want 2)", typeNumber.String())
		}
		text, ok := raw.(string)
		if !ok || !decimalIntegerPattern.MatchString(text) {
			return nil, fmt.Errorf("line has an illegal i64 value (decimal text required)")
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line has an out-of-range i64 value %q", text)
		}
		return parsed, nil
	}
	switch value := raw.(type) {
	case string:
		return value, nil
	case bool:
		return value, nil
	case json.Number:
		parsed, err := value.Float64()
		if err != nil {
			return nil, fmt.Errorf("line has an illegal number value %q", value.String())
		}
		return parsed, nil
	default:
		return nil, fmt.Errorf("line has an illegal value of type %T", raw)
	}
}

// parseInteger accepts integral JSON numbers; a fractional spelling such as `1.0` is accepted when it
// has no fractional part, matching `Number.isInteger` on the reference reader.
func parseInteger(number json.Number) (int64, error) {
	if parsed, err := strconv.ParseInt(number.String(), 10, 64); err == nil {
		return parsed, nil
	}
	asFloat, err := number.Float64()
	if err != nil {
		return 0, err
	}
	if asFloat != math.Trunc(asFloat) || math.Abs(asFloat) > 9007199254740992 {
		return 0, fmt.Errorf("not an integer")
	}
	return int64(asFloat), nil
}

// marshalJSONString encodes a JSON string without HTML escaping, matching `JSON.stringify`.
func marshalJSONString(value string) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, fmt.Errorf("encode string: %w", err)
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}
