// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// WalEntry is one parsed WAL line.
type WalEntry struct {
	MetricName string
	Timestamp  int64
	// Value is float64, bool, string, or int64 (the i64 case is written as decimal text with vt=2).
	Value   any
	Quality uint8
}

// WalReport is the parse result of one day's WAL file.
type WalReport struct {
	Entries            []WalEntry
	ValidBytes         int
	DiscardedTailBytes int
}

// walLine mirrors the on-disk JSON object; v stays raw so the value type can be resolved from vt.
type walLine struct {
	Metric    string          `json:"m"`
	Timestamp json.Number     `json:"t"`
	Value     json.RawMessage `json:"v"`
	ValueType *json.Number    `json:"vt"`
	Quality   *json.Number    `json:"q"`
}

// ParseWAL parses a complete WAL file. A trailing line without a newline is a power-loss artifact
// and is reported through DiscardedTailBytes instead of failing; a complete but invalid line is an
// error (the recovery path never guesses).
func ParseWAL(buf []byte) (WalReport, error) {
	lastNewline := bytes.LastIndexByte(buf, '\n')
	if lastNewline < 0 {
		return WalReport{ValidBytes: 0, DiscardedTailBytes: len(buf)}, nil
	}
	valid := buf[:lastNewline+1]
	report := WalReport{ValidBytes: len(valid), DiscardedTailBytes: len(buf) - len(valid)}
	lines := bytes.Split(valid[:len(valid)-1], []byte{'\n'})
	for index, raw := range lines {
		entry, err := parseWalLine(raw, index+1)
		if err != nil {
			return WalReport{}, err
		}
		report.Entries = append(report.Entries, entry)
	}
	return report, nil
}

func parseWalLine(raw []byte, lineNumber int) (WalEntry, error) {
	var line walLine
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&line); err != nil {
		return WalEntry{}, fmt.Errorf("format: WAL line %d is not valid JSON: %w", lineNumber, err)
	}
	if line.Metric == "" {
		return WalEntry{}, fmt.Errorf("format: WAL line %d has an empty metric name", lineNumber)
	}
	timestamp, err := strconv.ParseInt(line.Timestamp.String(), 10, 64)
	if err != nil {
		return WalEntry{}, fmt.Errorf("format: WAL line %d has an invalid timestamp: %w", lineNumber, err)
	}
	quality := uint8(0)
	if line.Quality != nil {
		parsed, err := strconv.ParseUint(line.Quality.String(), 10, 8)
		if err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d has invalid quality flags: %w", lineNumber, err)
		}
		quality = uint8(parsed)
	}

	if line.ValueType != nil {
		valueType, err := strconv.Atoi(line.ValueType.String())
		if err != nil || valueType != 2 {
			return WalEntry{}, fmt.Errorf("format: WAL line %d has an unsupported value type marker: %s", lineNumber, line.ValueType.String())
		}
		var text string
		if err := json.Unmarshal(line.Value, &text); err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d i64 value is not a decimal string: %w", lineNumber, err)
		}
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d i64 value is not a valid integer: %w", lineNumber, err)
		}
		return WalEntry{MetricName: line.Metric, Timestamp: timestamp, Value: value, Quality: quality}, nil
	}

	switch first := firstNonSpace(line.Value); first {
	case '"':
		var text string
		if err := json.Unmarshal(line.Value, &text); err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d string value is invalid: %w", lineNumber, err)
		}
		return WalEntry{MetricName: line.Metric, Timestamp: timestamp, Value: text, Quality: quality}, nil
	case 't', 'f':
		var flag bool
		if err := json.Unmarshal(line.Value, &flag); err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d boolean value is invalid: %w", lineNumber, err)
		}
		return WalEntry{MetricName: line.Metric, Timestamp: timestamp, Value: flag, Quality: quality}, nil
	default:
		var number json.Number
		decoder := json.NewDecoder(bytes.NewReader(line.Value))
		decoder.UseNumber()
		if err := decoder.Decode(&number); err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d numeric value is invalid: %w", lineNumber, err)
		}
		value, err := strconv.ParseFloat(number.String(), 64)
		if err != nil {
			return WalEntry{}, fmt.Errorf("format: WAL line %d numeric value is invalid: %w", lineNumber, err)
		}
		return WalEntry{MetricName: line.Metric, Timestamp: timestamp, Value: value, Quality: quality}, nil
	}
}

func firstNonSpace(raw []byte) byte {
	for _, value := range raw {
		switch value {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return value
		}
	}
	return 0
}
