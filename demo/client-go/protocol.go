// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Wire value encoding/decoding of the Go SDK (SDKN protocol shape): i64 is a decimal string plus
// the `vt` marker (1=f64, 2=i64, 3=bool, 4=string); write-side `vt` is optional and inferred from
// the Go value type. Go counterpart of client-node/src/protocol.ts.

package client

import (
	"encoding/json"
	"strconv"
)

// Value type markers (identical to the server wire format).
const (
	VtFloat64 = 1
	VtInt64   = 2
	VtBool    = 3
	VtString  = 4
)

// WritePoint is one point for WriteBatch. Value accepts int64 (→ i64), float64 (→ f64), bool and
// string; Vt overrides the inference when set (1..4).
type WritePoint struct {
	Metric    string
	Timestamp int64
	Value     any
	Vt        uint8  // 0 = infer from Value
	Quality   uint8  // 0 = Good (omitted on the wire)
	Name      string // optional display label persisted into metrics.json label
}

// Point is one read point: i64 values decode to Go int64, f64 to float64, bool/string natively.
type Point struct {
	Timestamp int64
	Value     any
	Vt        uint8
	Quality   uint8
}

// Series is a range result (Received mirrors the server receive-time window).
type Series struct {
	MetricName string
	Points     []Point
	Received   *ReceivedWindow
}

// ReceivedWindow is the server receive-time window (block/batch granularity).
type ReceivedWindow struct {
	Min int64
	Max int64
}

// AggregateWindowResult is one aggregation window row.
type AggregateWindowResult struct {
	Start int64
	End   int64
	Value any
	Vt    uint8
	Count int
}

// AtPoint is one queryAt row (State: exact|interpolated|extrapolated|no-data).
type AtPoint struct {
	Timestamp int64
	Value     any
	Vt        uint8
	Quality   uint8 // 0 = Good (omitted on the wire)
	State     string
}

// MetricSummary is one metric listing item.
type MetricSummary struct {
	MetricName string
	FirstTs    int64
	LastTs     int64
	ValueType  *uint8
}

// MetricMetadata is one metric's persisted metadata (name / value type / label / unit / tags).
type MetricMetadata struct {
	Name      string
	ValueType *uint8
	Label     string
	Unit      string
	Tags      map[string]string
}

// encodeWritePoint renders one write point into the wire shape.
func encodeWritePoint(point WritePoint) (map[string]any, error) {
	if point.Metric == "" {
		return nil, newClientError(CodeInvalidArgument, "write point metric name must not be empty")
	}
	value := point.Value
	vt := point.Vt
	if vt == 0 {
		switch value.(type) {
		case int64, int:
			vt = VtInt64
		case float64:
			vt = VtFloat64
		case bool:
			vt = VtBool
		case string:
			vt = VtString
		default:
			return nil, newClientError(CodeInvalidArgument,
				"write point value must be int64, float64, bool or string (got %T)", value)
		}
	}
	body := map[string]any{"metricName": point.Metric, "timestamp": point.Timestamp}
	switch vt {
	case VtFloat64:
		f64, ok := value.(float64)
		if !ok {
			if asInt, isInt := value.(int); isInt {
				f64 = float64(asInt)
			} else {
				return nil, newClientError(CodeInvalidArgument, "vt=1(f64) requires a float64 value")
			}
		}
		body["value"] = f64
	case VtInt64:
		var i64 int64
		switch typed := value.(type) {
		case int64:
			i64 = typed
		case int:
			i64 = int64(typed)
		default:
			return nil, newClientError(CodeInvalidArgument, "vt=2(i64) requires an int64 value")
		}
		body["value"] = strconv.FormatInt(i64, 10)
		body["vt"] = VtInt64
	case VtBool:
		bl, ok := value.(bool)
		if !ok {
			return nil, newClientError(CodeInvalidArgument, "vt=3(bool) requires a bool value")
		}
		body["value"] = bl
	case VtString:
		str, ok := value.(string)
		if !ok {
			return nil, newClientError(CodeInvalidArgument, "vt=4(string) requires a string value")
		}
		body["value"] = str
	default:
		return nil, newClientError(CodeInvalidArgument, "vt must be 1..4 (got %d)", vt)
	}
	if point.Quality != 0 {
		body["quality"] = point.Quality
	}
	if point.Name != "" {
		body["name"] = point.Name
	}
	return body, nil
}

// decodePoint maps a wire point to the client shape (i64 strings → int64).
func decodePoint(raw map[string]any) (Point, error) {
	timestamp, err := numberToInt64(raw["t"], "point.t")
	if err != nil {
		return Point{}, err
	}
	marker, err := numberToUint8(raw["vt"], "point.vt")
	if err != nil {
		return Point{}, err
	}
	value, err := decodeWireValue(raw["v"], marker)
	if err != nil {
		return Point{}, err
	}
	point := Point{Timestamp: timestamp, Value: value, Vt: marker}
	if quality, ok := raw["q"]; ok && quality != nil {
		decoded, err := numberToUint8(quality, "point.q")
		if err != nil {
			return Point{}, err
		}
		point.Quality = decoded
	}
	return point, nil
}

// decodeWireValue converts one JSON value plus marker to the client representation.
func decodeWireValue(value any, marker uint8) (any, error) {
	if value == nil {
		return nil, nil
	}
	switch marker {
	case VtInt64:
		return numberToInt64(value, "point.v")
	case VtFloat64:
		f64, ok := value.(float64)
		if !ok {
			return nil, newClientError(CodeTransport, "point.v must be a number for vt=1")
		}
		return f64, nil
	case VtBool:
		bl, ok := value.(bool)
		if !ok {
			return nil, newClientError(CodeTransport, "point.v must be a boolean for vt=3")
		}
		return bl, nil
	case VtString:
		str, ok := value.(string)
		if !ok {
			return nil, newClientError(CodeTransport, "point.v must be a string for vt=4")
		}
		return str, nil
	default:
		return nil, newClientError(CodeTransport, "unknown vt marker: %d", marker)
	}
}

// decodeSeries maps a wire series to the client shape.
func decodeSeries(raw map[string]any) (Series, error) {
	metricName, _ := raw["metricName"].(string)
	pointsRaw, ok := raw["points"].([]any)
	if !ok {
		return Series{}, newClientError(CodeTransport, "series.points must be an array")
	}
	series := Series{MetricName: metricName, Points: make([]Point, 0, len(pointsRaw))}
	for _, item := range pointsRaw {
		entry, ok := item.(map[string]any)
		if !ok {
			return Series{}, newClientError(CodeTransport, "series.points entries must be objects")
		}
		point, err := decodePoint(entry)
		if err != nil {
			return Series{}, err
		}
		series.Points = append(series.Points, point)
	}
	if received, ok := raw["received"].(map[string]any); ok {
		min, errMin := numberToInt64(received["min"], "series.received.min")
		max, errMax := numberToInt64(received["max"], "series.received.max")
		if errMin == nil && errMax == nil {
			series.Received = &ReceivedWindow{Min: min, Max: max}
		}
	}
	return series, nil
}

// decodeAggregateWindows maps wire windows to the client shape.
func decodeAggregateWindows(raw []any) ([]AggregateWindowResult, error) {
	windows := make([]AggregateWindowResult, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "windows entries must be objects")
		}
		start, err := numberToInt64(entry["start"], "window.start")
		if err != nil {
			return nil, err
		}
		end, err := numberToInt64(entry["end"], "window.end")
		if err != nil {
			return nil, err
		}
		marker, err := numberToUint8(entry["vt"], "window.vt")
		if err != nil {
			return nil, err
		}
		value, err := decodeWireValue(entry["v"], marker)
		if err != nil {
			return nil, err
		}
		count, err := numberToInt64(entry["count"], "window.count")
		if err != nil {
			return nil, err
		}
		windows = append(windows, AggregateWindowResult{
			Start: start, End: end, Value: value, Vt: marker, Count: int(count),
		})
	}
	return windows, nil
}

// decodeAtPoints maps wire queryAt rows to the client shape.
func decodeAtPoints(raw []any) ([]AtPoint, error) {
	points := make([]AtPoint, 0, len(raw))
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "at points entries must be objects")
		}
		timestamp, err := numberToInt64(entry["t"], "atPoint.t")
		if err != nil {
			return nil, err
		}
		marker, err := numberToUint8(entry["vt"], "atPoint.vt")
		if err != nil {
			return nil, err
		}
		value, err := decodeWireValue(entry["v"], marker)
		if err != nil {
			return nil, err
		}
		state, _ := entry["state"].(string)
		point := AtPoint{Timestamp: timestamp, Value: value, Vt: marker, State: state}
		if quality, ok := entry["q"]; ok && quality != nil {
			decoded, err := numberToUint8(quality, "atPoint.q")
			if err != nil {
				return nil, err
			}
			point.Quality = decoded
		}
		points = append(points, point)
	}
	return points, nil
}

// numberToInt64 converts a JSON number (float64 from encoding/json) to int64.
func numberToInt64(value any, field string) (int64, error) {
	switch typed := value.(type) {
	case float64:
		return int64(typed), nil
	case json.Number:
		return typed.Int64()
	case string:
		parsed, err := strconv.ParseInt(typed, 10, 64)
		if err != nil {
			return 0, newClientError(CodeTransport, "%s must be a decimal integer: %s", field, typed)
		}
		return parsed, nil
	default:
		return 0, newClientError(CodeTransport, "%s must be a number", field)
	}
}

// numberToUint8 converts a JSON number to uint8 (value type markers, quality).
func numberToUint8(value any, field string) (uint8, error) {
	i64, err := numberToInt64(value, field)
	if err != nil {
		return 0, err
	}
	if i64 < 0 || i64 > 255 {
		return 0, newClientError(CodeTransport, "%s must be within 0..255", field)
	}
	return uint8(i64), nil
}
