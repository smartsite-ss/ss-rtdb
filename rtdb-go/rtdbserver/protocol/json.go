// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// JSON point encoding and decoding (Detailed Design §3.1, S8 protocol decision): i64 is expressed
// in JSON as a decimal string plus a `vt` type marker (1=f64, 2=i64, 3=bool, 4=string). The read
// side always carries `vt`; the write side `vt` is optional and defaults to inference by JSON value
// type (number→f64, boolean→bool, string→string). Short aliases: t/v/q; long keys take precedence.

package protocol

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// Value type markers on the wire (identical to the WAL row format and types.ValueType codes).
const (
	VtFloat64 = uint8(types.TypeFloat64)
	VtInt64   = uint8(types.TypeInt64)
	VtBool    = uint8(types.TypeBool)
	VtString  = uint8(types.TypeString)
)

// JsonPoint is one point on the wire (field order mirrors the reference implementation).
type JsonPoint struct {
	T  int64  `json:"t"`
	V  any    `json:"v"` // f64→number; i64→decimal string; bool→boolean; string→string; non-finite f64→null
	Vt uint8  `json:"vt"`
	Q  *uint8 `json:"q,omitempty"`
}

// JsonSeries is one range-read series on the wire.
type JsonSeries struct {
	MetricName string                `json:"metricName"`
	Points     []JsonPoint           `json:"points"`
	Received   *types.ReceivedWindow `json:"received,omitempty"`
}

// JsonWindow is one aggregation window on the wire.
type JsonWindow struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	V     any   `json:"v"`
	Vt    uint8 `json:"vt"`
	Count int   `json:"count"`
}

// JsonAtPoint is one queryAt result on the wire.
type JsonAtPoint struct {
	T     int64  `json:"t"`
	V     any    `json:"v"` // null = no-data
	Vt    uint8  `json:"vt"`
	State string `json:"state"`
}

// JsonMetricSummary is one metric listing item on the wire.
type JsonMetricSummary struct {
	MetricName string `json:"metricName"`
	FirstTs    int64  `json:"firstTs"`
	LastTs     int64  `json:"lastTs"`
	ValueType  *uint8 `json:"valueType"` // null when unknown
}

// EncodeValue maps a core value to its JSON representation and type marker.
func EncodeValue(value types.Value) (any, uint8) {
	switch value.Type() {
	case types.TypeInt64:
		i64, _ := value.AsInt64()
		return strconv.FormatInt(i64, 10), VtInt64
	case types.TypeBool:
		bl, _ := value.AsBool()
		return bl, VtBool
	case types.TypeString:
		str, _ := value.AsString()
		return str, VtString
	default:
		f64, _ := value.AsFloat64()
		if math.IsInf(f64, 0) || math.IsNaN(f64) {
			return nil, VtFloat64
		}
		return f64, VtFloat64
	}
}

// EncodePoint maps a core point to the wire shape; quality 0 (= Good) omits `q`.
func EncodePoint(point types.Point) JsonPoint {
	value, marker := EncodeValue(point.Value)
	jsonPoint := JsonPoint{T: point.Timestamp, V: value, Vt: marker}
	if point.Quality != 0 {
		quality := point.Quality
		jsonPoint.Q = &quality
	}
	return jsonPoint
}

// EncodeSeries maps a range result to the wire shape.
func EncodeSeries(series types.Series) JsonSeries {
	points := make([]JsonPoint, 0, len(series.Points))
	for _, point := range series.Points {
		points = append(points, EncodePoint(point))
	}
	return JsonSeries{
		MetricName: series.Metric,
		Points:     points,
		Received:   series.Received,
	}
}

// EncodeAggregateWindows maps aggregation windows to the wire shape.
func EncodeAggregateWindows(windows []types.AggregateWindow) []JsonWindow {
	encoded := make([]JsonWindow, 0, len(windows))
	for _, window := range windows {
		value, marker := EncodeValue(window.Value)
		encoded = append(encoded, JsonWindow{
			Start: window.Start,
			End:   window.End,
			V:     value,
			Vt:    marker,
			Count: window.Count,
		})
	}
	return encoded
}

// EncodeAtPoints maps queryAt results to the wire shape (no-data keeps a null value).
func EncodeAtPoints(points []types.AtPoint) []JsonAtPoint {
	encoded := make([]JsonAtPoint, 0, len(points))
	for _, point := range points {
		var value any
		var marker uint8
		if point.State == types.AtNoData {
			value, marker = nil, VtFloat64
		} else {
			value, marker = EncodeValue(point.Value)
		}
		encoded = append(encoded, JsonAtPoint{
			T:     point.Timestamp,
			V:     value,
			Vt:    marker,
			State: string(point.State),
		})
	}
	return encoded
}

// EncodeMetricSummaries maps a metric listing to the wire shape.
func EncodeMetricSummaries(summaries []types.MetricSummary) []JsonMetricSummary {
	encoded := make([]JsonMetricSummary, 0, len(summaries))
	for _, summary := range summaries {
		var valueType *uint8
		if summary.ValueType.Valid() {
			marker := uint8(summary.ValueType)
			valueType = &marker
		}
		encoded = append(encoded, JsonMetricSummary{
			MetricName: summary.Metric,
			FirstTs:    summary.FirstTs,
			LastTs:     summary.LastTs,
			ValueType:  valueType,
		})
	}
	return encoded
}

// DecodeWritePointBatch decodes a WritePoint[] JSON body. Any invalid point rejects the whole batch
// (E_INVALID_POINT with the offending indexes as details), mirroring the reference implementation.
func DecodeWritePointBatch(raw []byte) ([]types.WritePoint, error) {
	// The struct path parses each point once; the detailed path below re-parses raw messages so a
	// malformed body still reports the exact invalid indexes.
	if points, ok := decodeWritePointBatchFast(raw); ok {
		return points, nil
	}
	return decodeWritePointBatchDetailed(raw)
}

// writePointJSON is the fast-path wire shape. Pointers tell an absent (or null) field from a present
// one, and RawMessage keeps the value/marker bytes for decodeValue. An absent or null metric name
// decodes to the empty string, which the validation below already rejects.
type writePointJSON struct {
	MetricName string          `json:"metricName"`
	Timestamp  *int64          `json:"timestamp"`
	T          *int64          `json:"t"`
	Value      json.RawMessage `json:"value"`
	V          json.RawMessage `json:"v"`
	Vt         json.RawMessage `json:"vt"`
	Quality    *int64          `json:"quality"`
	Q          *int64          `json:"q"`
}

// decodeWritePointBatchFast decodes the whole batch in one pass. ok=false means the body is not a
// WritePoint[] array, is malformed or holds an invalid point, so the caller falls back to the detailed
// path for the E_INVALID_POINT indexes.
func decodeWritePointBatchFast(raw []byte) ([]types.WritePoint, bool) {
	var input []writePointJSON
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, false
	}
	points := make([]types.WritePoint, 0, len(input))
	for _, item := range input {
		if item.MetricName == "" {
			return nil, false
		}
		timestamp, ok := pickTimestamp(item)
		if !ok {
			return nil, false
		}
		valueRaw := item.Value
		if valueRaw == nil {
			valueRaw = item.V
		}
		if valueRaw == nil {
			return nil, false
		}
		value, err := decodeValue(valueRaw, item.Vt)
		if err != nil {
			return nil, false
		}
		point := types.WritePoint{
			Metric: item.MetricName,
			Point:  types.Point{Timestamp: timestamp, Value: value},
		}
		if quality, ok := pickQuality(item); ok {
			point.Quality = quality
		}
		points = append(points, point)
	}
	return points, true
}

// pickTimestamp applies the long-key-first fallback of the reference implementation.
func pickTimestamp(item writePointJSON) (int64, bool) {
	if item.Timestamp != nil {
		return *item.Timestamp, true
	}
	if item.T != nil {
		return *item.T, true
	}
	return 0, false
}

// pickQuality reads the quality, preferring the long key; an out-of-range value is ignored.
func pickQuality(item writePointJSON) (uint8, bool) {
	for _, candidate := range []*int64{item.Quality, item.Q} {
		if candidate == nil {
			continue
		}
		if *candidate < 0 || *candidate > 255 {
			return 0, false
		}
		return uint8(*candidate), true
	}
	return 0, false
}

// decodeWritePointBatchDetailed is the validation-heavy path: it reports every invalid point index.
func decodeWritePointBatchDetailed(raw []byte) ([]types.WritePoint, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var input []json.RawMessage
	if err := decoder.Decode(&input); err != nil {
		return nil, NewError(rtdberrors.CodeInvalidPoint, "Write body must be a WritePoint[] array")
	}
	points := make([]types.WritePoint, 0, len(input))
	var issues []string
	var indexes []any
	for index, item := range input {
		point, ok := decodeWritePoint(item)
		if !ok {
			issues = append(issues, "index "+strconv.Itoa(index))
			indexes = append(indexes, index)
			continue
		}
		points = append(points, point)
	}
	if len(issues) > 0 {
		return nil, NewErrorWithDetails(rtdberrors.CodeInvalidPoint, indexes,
			"Write body contains invalid points (%s)", strings.Join(issues, "; "))
	}
	return points, nil
}

// decodeWritePoint decodes one write point; ok=false marks a structurally invalid entry.
func decodeWritePoint(raw json.RawMessage) (types.WritePoint, bool) {
	var record map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&record); err != nil {
		return types.WritePoint{}, false
	}

	metricName, ok := stringField(record, "metricName")
	if !ok || metricName == "" {
		return types.WritePoint{}, false
	}

	timestamp, ok := integerField(record, "timestamp", "t")
	if !ok {
		return types.WritePoint{}, false
	}

	longValue, hasLongValue := record["value"]
	shortValue, hasShortValue := record["v"]
	if !hasLongValue && !hasShortValue {
		return types.WritePoint{}, false
	}
	valueRaw := longValue
	if !hasLongValue {
		valueRaw = shortValue
	}
	var marker json.RawMessage
	if raw, ok := record["vt"]; ok {
		marker = raw
	}
	value, err := decodeValue(valueRaw, marker)
	if err != nil {
		return types.WritePoint{}, false
	}

	point := types.WritePoint{Metric: metricName, Point: types.Point{Timestamp: timestamp, Value: value}}
	quality, ok := integerField(record, "quality", "q")
	if ok && quality >= 0 && quality <= 255 {
		point.Quality = uint8(quality)
	}
	return point, true
}

// decodeValue applies the vt marker (or infers from the JSON value when absent).
func decodeValue(raw json.RawMessage, marker json.RawMessage) (types.Value, error) {
	if len(marker) == 0 || string(bytes.TrimSpace(marker)) == "null" {
		return inferValue(raw)
	}

	var markerValue int64
	markerDecoder := json.NewDecoder(bytes.NewReader(marker))
	if err := markerDecoder.Decode(&markerValue); err != nil {
		return types.Value{}, NewError(rtdberrors.CodeInvalidPoint, "Unknown vt type marker: %s", string(marker))
	}
	switch markerValue {
	case int64(VtFloat64):
		var f64 float64
		if err := strictNumber(raw, &f64); err != nil {
			return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
				"vt=1(f64) expected number, got %s", jsonKindOf(raw))
		}
		return types.Float64(f64), nil
	case int64(VtInt64):
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(trimmed, "\"") {
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				return types.Value{}, err
			}
			if !isDecimalString(text) {
				return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
					"vt=2(i64) expected a decimal string: %s", text)
			}
			i64, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
					"vt=2(i64) expected a decimal string: %s", text)
			}
			return types.Int64(i64), nil
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var number json.Number
		if err := decoder.Decode(&number); err != nil {
			return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
				"vt=2(i64) expected a decimal string or integer, got %s", jsonKindOf(raw))
		}
		i64, err := number.Int64()
		if err != nil {
			return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
				"vt=2(i64) expected a decimal string or integer, got %s", jsonKindOf(raw))
		}
		return types.Int64(i64), nil
	case int64(VtBool):
		var bl bool
		if err := json.Unmarshal(raw, &bl); err != nil {
			return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
				"vt=3(bool) expected boolean, got %s", jsonKindOf(raw))
		}
		return types.Bool(bl), nil
	case int64(VtString):
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
				"vt=4(string) expected string, got %s", jsonKindOf(raw))
		}
		return types.Text(str), nil
	default:
		return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
			"Unknown vt type marker: %s", string(marker))
	}
}

// inferValue maps an unmarked JSON value to its type: number→f64, boolean→bool, string→string. A
// number keeps the same precision as the previous json.Number path because both end in a float64.
func inferValue(raw json.RawMessage) (types.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '"':
			var text string
			if err := json.Unmarshal(trimmed, &text); err == nil {
				return types.Text(text), nil
			}
		case 't', 'f':
			var flag bool
			if err := json.Unmarshal(trimmed, &flag); err == nil {
				return types.Bool(flag), nil
			}
		default:
			// null, objects and arrays are not inferable; only a JSON number reaches Float64.
			if !bytes.Equal(trimmed, []byte("null")) {
				var number float64
				if err := json.Unmarshal(trimmed, &number); err == nil {
					return types.Float64(number), nil
				}
			}
		}
	}
	return types.Value{}, NewError(rtdberrors.CodeInvalidPoint,
		"Value type cannot be inferred from the JSON value; provide a vt marker")
}

// strictNumber decodes raw as exactly one JSON number.
func strictNumber(raw []byte, target *float64) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var number json.Number
	if err := decoder.Decode(&number); err != nil {
		return err
	}
	value, err := number.Float64()
	if err != nil {
		return err
	}
	*target = value
	return nil
}

// jsonKindOf renders the JSON kind of raw for error messages (close to the JS typeof wording).
func jsonKindOf(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	switch {
	case trimmed == "" || trimmed == "null":
		return "null"
	case strings.HasPrefix(trimmed, "\""):
		return "string"
	case strings.HasPrefix(trimmed, "{"):
		return "object"
	case strings.HasPrefix(trimmed, "["):
		return "array"
	case trimmed == "true" || trimmed == "false":
		return "boolean"
	default:
		return "number"
	}
}

// isDecimalString reports whether text is an optionally signed decimal integer.
func isDecimalString(text string) bool {
	body := strings.TrimPrefix(strings.TrimPrefix(text, "+"), "-")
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

// stringField reads a string-valued field (the long key first; the short alias only when the long
// key is absent or null, matching the `??` fallback of the reference implementation).
func stringField(record map[string]json.RawMessage, keys ...string) (string, bool) {
	for _, key := range keys {
		raw, ok := record[key]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "null" {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", false
		}
		return value, true
	}
	return "", false
}

// integerField reads an integer-valued field with the same long-key-first fallback.
func integerField(record map[string]json.RawMessage, keys ...string) (int64, bool) {
	for _, key := range keys {
		raw, ok := record[key]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "null" {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var number json.Number
		if err := decoder.Decode(&number); err != nil {
			return 0, false
		}
		value, err := number.Int64()
		if err != nil {
			return 0, false
		}
		return value, true
	}
	return 0, false
}
