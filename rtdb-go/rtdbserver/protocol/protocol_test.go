// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package protocol

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"math"
	"strings"
	"testing"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func TestEncodeValue(t *testing.T) {
	checks := []struct {
		name   string
		value  types.Value
		wantV  any
		wantVt uint8
	}{
		{"f64", types.Float64(1.5), 1.5, VtFloat64},
		{"f64 integral stays a number", types.Float64(3), float64(3), VtFloat64},
		{"f64 NaN becomes null", types.Float64(math.NaN()), nil, VtFloat64},
		{"f64 +Inf becomes null", types.Float64(math.Inf(1)), nil, VtFloat64},
		{"i64 becomes decimal string", types.Int64(-42), "-42", VtInt64},
		{"i64 max safe integer", types.Int64(1 << 53), "9007199254740992", VtInt64},
		{"bool true", types.Bool(true), true, VtBool},
		{"bool false", types.Bool(false), false, VtBool},
		{"string", types.Text("hello"), "hello", VtString},
	}
	for _, check := range checks {
		value, marker := EncodeValue(check.value)
		if value != check.wantV || marker != check.wantVt {
			t.Errorf("%s: EncodeValue = (%v, %d), want (%v, %d)",
				check.name, value, marker, check.wantV, check.wantVt)
		}
	}
}

func TestEncodePointQuality(t *testing.T) {
	point := EncodePoint(types.Point{Timestamp: 100, Value: types.Float64(1)})
	if point.Q != nil {
		t.Errorf("quality 0 must omit q, got %d", *point.Q)
	}
	if point.T != 100 || point.V != 1.0 || point.Vt != VtFloat64 {
		t.Errorf("point = %+v", point)
	}
	quality := uint8(5)
	point = EncodePoint(types.Point{Timestamp: 100, Value: types.Int64(7), Quality: quality})
	if point.Q == nil || *point.Q != 5 {
		t.Errorf("quality 5 must be kept, got %+v", point.Q)
	}
	if point.V != "7" || point.Vt != VtInt64 {
		t.Errorf("i64 point = %+v", point)
	}
	// Field order on the wire: t, v, vt, q.
	encoded, err := json.Marshal(point)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if want := `{"t":100,"v":"7","vt":2,"q":5}`; string(encoded) != want {
		t.Errorf("wire shape = %s, want %s", encoded, want)
	}
}

func TestEncodeSeriesAndSummaries(t *testing.T) {
	received := types.ReceivedWindow{Min: 10, Max: 20}
	series := EncodeSeries(types.Series{
		Metric:   "m1",
		Points:   []types.Point{{Timestamp: 1, Value: types.Text("a")}},
		Received: &received,
	})
	if series.MetricName != "m1" || len(series.Points) != 1 || series.Received == nil {
		t.Errorf("series = %+v", series)
	}
	bare := EncodeSeries(types.Series{Metric: "m2", Points: []types.Point{}})
	if bare.Received != nil {
		t.Error("absent received window must be omitted")
	}

	windows := EncodeAggregateWindows([]types.AggregateWindow{
		{Start: 0, End: 10, Value: types.Float64(math.NaN()), Count: 0},
	})
	if windows[0].V != nil || windows[0].Count != 0 {
		t.Errorf("window = %+v", windows[0])
	}

	atPoints := EncodeAtPoints([]types.AtPoint{
		{Timestamp: 5, Value: types.Int64(9), State: types.AtExact},
		{Timestamp: 6, State: types.AtNoData},
	})
	if atPoints[0].V != "9" || atPoints[0].State != "exact" || atPoints[0].Q != nil {
		t.Errorf("atPoint[0] = %+v", atPoints[0])
	}
	if atPoints[1].V != nil || atPoints[1].Vt != VtFloat64 || atPoints[1].State != "no-data" {
		t.Errorf("atPoint[1] = %+v", atPoints[1])
	}

	// queryAt quality: 0 (= Good) omits q; non-zero flags (e.g. 0x20 Interpolated) travel as q.
	interpolated := EncodeAtPoints([]types.AtPoint{
		{Timestamp: 7, Value: types.Float64(2.5), State: types.AtInterpolated, Quality: 0x20},
	})
	if interpolated[0].Q == nil || *interpolated[0].Q != 0x20 {
		t.Errorf("interpolated atPoint q = %v, want 0x20", interpolated[0].Q)
	}
	encodedAt, err := json.Marshal(interpolated[0])
	if err != nil {
		t.Fatalf("marshal atPoint: %v", err)
	}
	if want := `{"t":7,"v":2.5,"vt":1,"q":32,"state":"interpolated"}`; string(encodedAt) != want {
		t.Errorf("atPoint wire shape = %s, want %s", encodedAt, want)
	}

	summaries := EncodeMetricSummaries([]types.MetricSummary{
		{Metric: "m1", FirstTs: 1, LastTs: 2, ValueType: types.TypeString},
		{Metric: "m2", FirstTs: 1, LastTs: 2, ValueType: types.TypeInvalid},
	})
	if *summaries[0].ValueType != VtString {
		t.Errorf("summary[0].valueType = %v", summaries[0].ValueType)
	}
	if summaries[1].ValueType != nil {
		t.Errorf("summary[1].valueType = %v, want null", summaries[1].ValueType)
	}
}

func TestDecodeWritePointBatch(t *testing.T) {
	body := `[
		{"metricName":"m1","timestamp":100,"value":1.5},
		{"metricName":"m2","t":200,"v":"9007199254740992","vt":2},
		{"metricName":"m3","timestamp":300,"value":true,"vt":3},
		{"metricName":"m4","timestamp":400,"value":"hi","vt":4,"quality":7},
		{"metricName":"m5","timestamp":500,"v":42},
		{"metricName":"m6","timestamp":600,"value":"9223372036854775807","vt":2,"q":3},
		{"metricName":"m7","timestamp":700,"v":9,"name":"Device A.Power"}
	]`
	points, err := DecodeWritePointBatch([]byte(body))
	if err != nil {
		t.Fatalf("DecodeWritePointBatch() error = %v", err)
	}
	if len(points) != 7 {
		t.Fatalf("points = %d, want 7", len(points))
	}
	if points[0].Value.Type() != types.TypeFloat64 || points[0].Point.Timestamp != 100 {
		t.Errorf("points[0] = %+v", points[0].Point)
	}
	if i64, _ := points[1].Value.AsInt64(); i64 != 9007199254740992 {
		t.Errorf("points[1].value = %d", i64)
	}
	if bl, _ := points[2].Value.AsBool(); !bl {
		t.Errorf("points[2].value = %v", points[2].Value)
	}
	if str, _ := points[3].Value.AsString(); str != "hi" || points[3].Quality != 7 {
		t.Errorf("points[3] = %+v", points[3].Point)
	}
	if f64, _ := points[4].Value.AsFloat64(); f64 != 42 || points[4].Value.Type() != types.TypeFloat64 {
		t.Errorf("points[4] unmarked number must infer f64, got %v", points[4].Value)
	}
	if i64, _ := points[5].Value.AsInt64(); i64 != math.MaxInt64 || points[5].Quality != 3 {
		t.Errorf("points[5] = %+v", points[5].Point)
	}
	if points[6].Name != "Device A.Power" {
		t.Errorf("points[6].Name = %q, want %q", points[6].Name, "Device A.Power")
	}
}

func TestDecodeWritePointBatchRejectsInvalid(t *testing.T) {
	cases := []string{
		`{"metricName":"m1"}`, // not an array
		`[{}]`,                // missing everything
		`[{"metricName":"","timestamp":1,"value":1}]`,            // empty metric
		`[{"metricName":"m","timestamp":1.5,"value":1}]`,         // fractional timestamp
		`[{"metricName":"m","timestamp":1}]`,                     // missing value
		`[{"metricName":"m","timestamp":1,"value":"x","vt":1}]`,  // vt=1 with a string
		`[{"metricName":"m","timestamp":1,"value":"x1","vt":2}]`, // vt=2 with a non-decimal string
		`[{"metricName":"m","timestamp":1,"value":true,"vt":4}]`, // vt=4 with a boolean
		`[{"metricName":"m","timestamp":1,"value":[1,2]}]`,       // non-inferable value
		`[{"metricName":"m","timestamp":1,"value":1,"vt":9}]`,    // unknown marker
	}
	for _, body := range cases {
		_, err := DecodeWritePointBatch([]byte(body))
		if err == nil {
			t.Errorf("body %s must be rejected", body)
			continue
		}
		var protocolErr *Error
		if !stderrors.As(err, &protocolErr) || protocolErr.Code != rtdberrors.CodeInvalidPoint {
			t.Errorf("body %s: code = %v, want E_INVALID_POINT", body, protocolErr.Code)
		}
	}

	// Index details survive the batch rejection.
	_, err := DecodeWritePointBatch([]byte(`[{"metricName":"m","timestamp":1,"value":1},{"metricName":"m"}]`))
	var protocolErr *Error
	if err == nil || !stderrors.As(err, &protocolErr) {
		t.Fatalf("batch rejection must be a *Error, got %v", err)
	}
	if len(protocolErr.Details) != 1 || protocolErr.Details[0] != 1 {
		t.Errorf("details = %v, want [1]", protocolErr.Details)
	}
	if !strings.Contains(protocolErr.Message, "index 1") {
		t.Errorf("message = %q", protocolErr.Message)
	}
}

func TestParseLineProtocol(t *testing.T) {
	text := "# comment line\n" +
		"\n" +
		"station01.kwh 1.5 1750000000000000000\n" +
		"station01.kwh,site=a,zone=b 42i\n" +
		"m.bool true\n" +
		"m.bool2 f\n" +
		"m.str \"hello \\\"world\\\"\" 1750000001000000000\n" +
		"m.field k=7 1750000002000000000\n" +
		"m.defaulted 1\n"
	result, err := ParseLineProtocol(text, 12345)
	if err != nil {
		t.Fatalf("ParseLineProtocol() error = %v", err)
	}
	if len(result.Points) != 7 {
		t.Fatalf("points = %d, want 7", len(result.Points))
	}
	if result.TagsIgnored != 2 {
		t.Errorf("tagsIgnored = %d, want 2", result.TagsIgnored)
	}
	// Nanoseconds truncated to milliseconds.
	if result.Points[0].Timestamp != 1750000000000 {
		t.Errorf("points[0].timestamp = %d", result.Points[0].Timestamp)
	}
	if i64, _ := result.Points[1].Value.AsInt64(); i64 != 42 {
		t.Errorf("points[1].value = %v", result.Points[1].Value)
	}
	if bl, _ := result.Points[2].Value.AsBool(); !bl {
		t.Errorf("points[2].value = %v", result.Points[2].Value)
	}
	if bl, _ := result.Points[3].Value.AsBool(); bl {
		t.Errorf("points[3].value = %v", result.Points[3].Value)
	}
	if str, _ := result.Points[4].Value.AsString(); str != `hello "world"` {
		t.Errorf("points[4].value = %q", str)
	}
	if i64, _ := result.Points[5].Value.AsInt64(); i64 != 7 {
		t.Errorf("points[5] field-key form = %v", result.Points[5].Value)
	}
	// Missing timestamp falls back to nowMs.
	if result.Points[6].Timestamp != 12345 {
		t.Errorf("points[6].timestamp = %d, want nowMs", result.Points[6].Timestamp)
	}
	// Integer text without a decimal point → i64 (S8).
	if result.Points[6].Value.Type() != types.TypeInt64 {
		t.Errorf("points[6].value type = %v", result.Points[6].Value.Type())
	}
}

func TestParseLineProtocolRejectsInvalidLines(t *testing.T) {
	text := "good 1\n" +
		"bad\n" +
		",tag=x 1\n" +
		"m not-a-number\n" +
		"m \"unterminated 5\n"
	_, err := ParseLineProtocol(text, 1)
	var protocolErr *Error
	if err == nil || !stderrors.As(err, &protocolErr) {
		t.Fatalf("batch must be rejected, got %v", err)
	}
	if protocolErr.Code != rtdberrors.CodeInvalidPoint {
		t.Errorf("code = %v", protocolErr.Code)
	}
	if len(protocolErr.Details) != 4 {
		t.Fatalf("details = %v, want line numbers [2,3,4,5]", protocolErr.Details)
	}
	if protocolErr.Details[0] != 2 || protocolErr.Details[3] != 5 {
		t.Errorf("details = %v, want [2,3,4,5]", protocolErr.Details)
	}
}

func TestParseLineProtocolTimestamps(t *testing.T) {
	// Negative timestamp.
	result, err := ParseLineProtocol("m 1 -1000000000\n", 0)
	if err != nil {
		t.Fatalf("ParseLineProtocol() error = %v", err)
	}
	if result.Points[0].Timestamp != -1000 {
		t.Errorf("negative ns timestamp = %d, want -1000", result.Points[0].Timestamp)
	}
	// Beyond int64 nanoseconds but within safe milliseconds.
	result, err = ParseLineProtocol("m 1 92233720368547758070\n", 0)
	if err != nil {
		t.Fatalf("ParseLineProtocol() big timestamp error = %v", err)
	}
	if result.Points[0].Timestamp != 92233720368547 {
		t.Errorf("big ns timestamp = %d", result.Points[0].Timestamp)
	}
	// Beyond the safe millisecond range.
	if _, err := ParseLineProtocol("m 1 999999999999999999999999999\n", 0); err == nil {
		t.Error("huge timestamp must be rejected")
	}
	// Non-numeric timestamp.
	if _, err := ParseLineProtocol("m 1 abc\n", 0); err == nil {
		t.Error("non-numeric timestamp must be rejected")
	}
}

func TestParseLineProtocolValues(t *testing.T) {
	cases := []struct {
		token    string
		wantType types.ValueType
		wantF64  float64
		wantI64  int64
		wantBool bool
		wantText string
	}{
		{"1.25", types.TypeFloat64, 1.25, 0, false, ""},
		{"-2.5e3", types.TypeFloat64, -2500, 0, false, ""},
		{"1e5", types.TypeFloat64, 100000, 0, false, ""},
		{"7i", types.TypeInt64, 0, 7, false, ""},
		{"-7i", types.TypeInt64, 0, -7, false, ""},
		{"0", types.TypeInt64, 0, 0, false, ""},
		{"T", types.TypeBool, 0, 0, true, ""},
		{"FALSE", types.TypeBool, 0, 0, false, ""},
		{`"plain"`, types.TypeString, 0, 0, false, "plain"},
		{`"a\\b"`, types.TypeString, 0, 0, false, `a\b`},
	}
	for _, testCase := range cases {
		point, _, err := parseLine("m "+testCase.token, 0)
		if err != nil {
			t.Errorf("token %s: error = %v", testCase.token, err)
			continue
		}
		if point.Value.Type() != testCase.wantType {
			t.Errorf("token %s: type = %v, want %v", testCase.token, point.Value.Type(), testCase.wantType)
			continue
		}
		switch testCase.wantType {
		case types.TypeFloat64:
			if f64, _ := point.Value.AsFloat64(); f64 != testCase.wantF64 {
				t.Errorf("token %s: value = %v", testCase.token, f64)
			}
		case types.TypeInt64:
			if i64, _ := point.Value.AsInt64(); i64 != testCase.wantI64 {
				t.Errorf("token %s: value = %v", testCase.token, i64)
			}
		case types.TypeBool:
			if bl, _ := point.Value.AsBool(); bl != testCase.wantBool {
				t.Errorf("token %s: value = %v", testCase.token, bl)
			}
		case types.TypeString:
			if str, _ := point.Value.AsString(); str != testCase.wantText {
				t.Errorf("token %s: value = %q", testCase.token, str)
			}
		}
	}

	rejections := []string{"", "inf", "nan", "0x10", "1_000", "1.2.3", `"unbalanced`}
	for _, token := range rejections {
		if _, _, err := parseLine("m "+token, 0); err == nil {
			t.Errorf("token %q must be rejected", token)
		}
	}
	// Field key after a space is part of the value; the trailing "5000000" is a ns timestamp (5 ms).
	point, _, err := parseLine("m k=1 5000000", 0)
	if err != nil {
		t.Fatalf("parseLine() error = %v", err)
	}
	if i64, _ := point.Value.AsInt64(); i64 != 1 || point.Timestamp != 5 {
		t.Errorf("field-key-after-space point = %+v", point.Point)
	}
}

func TestErrorBodyAndStatus(t *testing.T) {
	protocolErr := NewErrorWithDetails(rtdberrors.CodeInvalidPoint, []any{2, 4}, "bad points")
	body := ErrorBody(protocolErr)
	if body.Error != "E_INVALID_POINT" || body.Message != "bad points" || len(body.Details) != 2 {
		t.Errorf("body = %+v", body)
	}
	if HTTPStatusOf(protocolErr) != 400 {
		t.Errorf("status = %d, want 400", HTTPStatusOf(protocolErr))
	}

	coreErr := rtdberrors.New(rtdberrors.CodeAuth, "no credential")
	body = ErrorBody(coreErr)
	if body.Error != "E_AUTH" || body.Details != nil {
		t.Errorf("core body = %+v", body)
	}
	if HTTPStatusOf(coreErr) != 401 {
		t.Errorf("core status = %d, want 401", HTTPStatusOf(coreErr))
	}

	// A wrapped protocol error keeps its code and details.
	wrapped := fmt.Errorf("context: %w", NewError(rtdberrors.CodeBatchTooLarge, "too big"))
	body = ErrorBody(wrapped)
	if body.Error != "E_BATCH_TOO_LARGE" || body.Message != "too big" {
		t.Errorf("wrapped body = %+v", body)
	}
	if HTTPStatusOf(wrapped) != 413 {
		t.Errorf("wrapped status = %d, want 413", HTTPStatusOf(wrapped))
	}

	plain := stderrors.New("boom")
	body = ErrorBody(plain)
	if body.Error != "E_INTERNAL" || body.Message != "boom" {
		t.Errorf("plain body = %+v", body)
	}
	if HTTPStatusOf(plain) != 500 {
		t.Errorf("plain status = %d, want 500", HTTPStatusOf(plain))
	}
}
