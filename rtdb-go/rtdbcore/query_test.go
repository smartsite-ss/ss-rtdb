// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"math"
	"testing"
	"time"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// writeFloatSeries writes `count` f64 points starting at `base` with a one-ms step.
func writeFloatSeries(t *testing.T, engine *Engine, database string, metric string, base int64, count int) {
	t.Helper()
	points := make([]types.WritePoint, count)
	for index := range points {
		points[index] = types.WritePoint{
			Metric: metric,
			Point:  types.Point{Timestamp: base + int64(index), Value: types.Float64(float64(index))},
		}
	}
	if _, err := engine.WriteBatch(context.Background(), database, points); err != nil {
		t.Fatalf("write %d points of %s: %v", count, metric, err)
	}
}

func requireFloatSeries(t *testing.T, points []types.Point, expected []float64) {
	t.Helper()
	if len(points) != len(expected) {
		t.Fatalf("got %d points, want %d", len(points), len(expected))
	}
	for index := range expected {
		value, ok := points[index].Value.AsFloat64()
		if !ok {
			t.Fatalf("point %d is not f64: %s", index, points[index].Value.String())
		}
		if value != expected[index] {
			t.Fatalf("point %d value = %v, want %v", index, value, expected[index])
		}
	}
}

func TestQueryRangeMergesSegmentsAndBuffer(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	// The first batch commits one block; the second batch stays in the write buffer.
	writeFloatSeries(t, engine, "plant", "m", base, 4096)
	writeFloatSeries(t, engine, "plant", "m", base+4096, 4)

	series, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: base, End: base + 4099})
	if err != nil {
		t.Fatalf("query range: %v", err)
	}
	if len(series.Points) != 4100 {
		t.Fatalf("points = %d, want 4100", len(series.Points))
	}
	if first := series.Points[0]; first.Timestamp != base {
		t.Fatalf("first timestamp = %d, want %d", first.Timestamp, base)
	}
	if last := series.Points[len(series.Points)-1]; last.Timestamp != base+4099 {
		t.Fatalf("last timestamp = %d, want %d", last.Timestamp, base+4099)
	}
	if series.Received == nil || series.Received.Min <= 0 || series.Received.Min > series.Received.Max {
		t.Fatalf("received window = %+v", series.Received)
	}

	descending, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{
		Start: base, End: base + 4099, Limit: 3, Order: orderDescending,
	})
	if err != nil {
		t.Fatalf("query range desc: %v", err)
	}
	requireFloatSeries(t, descending.Points, []float64{3, 2, 1})

	subrange, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{
		Start: base + 4094, End: base + 4097,
	})
	if err != nil {
		t.Fatalf("query subrange: %v", err)
	}
	requireFloatSeries(t, subrange.Points, []float64{4094, 4095, 0, 1})

	empty, err := engine.QueryRange(context.Background(), "plant", "unknown", types.RangeOptions{Start: base, End: base + 10})
	if err != nil {
		t.Fatalf("query unknown metric: %v", err)
	}
	if len(empty.Points) != 0 {
		t.Fatalf("unknown metric returned %d points", len(empty.Points))
	}
}

func TestQueryRangeRebuildsSnapshotAfterNewBlocks(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	writeFloatSeries(t, engine, "plant", "m", base, 4096)
	if _, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: base, End: base + 4095}); err != nil {
		t.Fatalf("first query: %v", err)
	}
	writeFloatSeries(t, engine, "plant", "m", base+4096, 4096)
	series, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: base, End: base + 8191})
	if err != nil {
		t.Fatalf("second query: %v", err)
	}
	if len(series.Points) != 8192 {
		t.Fatalf("points = %d, want 8192", len(series.Points))
	}
}

func TestQueryRangeServesSealedSegmentsAfterReopen(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	base := dayTimestamp(9)

	engine := openEngine(t, options)
	writeFloatSeries(t, engine, "plant", "m", base, 4096)
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened := openEngine(t, options)
	defer func() { _ = reopened.Close(context.Background()) }()
	series, err := reopened.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: base, End: base + 4095})
	if err != nil {
		t.Fatalf("query range: %v", err)
	}
	if len(series.Points) != 4096 {
		t.Fatalf("points = %d, want 4096", len(series.Points))
	}
	if last := series.Points[len(series.Points)-1]; last.Timestamp != base+4095 {
		t.Fatalf("last timestamp = %d", last.Timestamp)
	}
}

func TestQueryRangeRejectsInvalidOptions(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	if _, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: 10, End: 5}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("reversed range error = %v", err)
	}
	if _, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: 0, End: 10, Limit: -1}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("negative limit error = %v", err)
	}
	if _, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: 0, End: 10, Order: "sideways"}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("bad order error = %v", err)
	}
}

func TestQueryLastAndLastMany(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m1", Point: types.Point{Timestamp: base, Value: types.Float64(10)}},
		{Metric: "m1", Point: types.Point{Timestamp: base + 10, Value: types.Float64(20)}},
		{Metric: "m1", Point: types.Point{Timestamp: base + 20, Value: types.Float64(30)}},
		{Metric: "m2", Point: types.Point{Timestamp: base + 5, Value: types.Text("ok")}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	latest, err := engine.QueryLast(context.Background(), "plant", "m1", types.LastOptions{})
	if err != nil || latest == nil {
		t.Fatalf("query last = %+v, %v", latest, err)
	}
	if value, _ := latest.Value.AsFloat64(); value != 30 || latest.Timestamp != base+20 {
		t.Fatalf("latest = %+v", latest)
	}

	before := base + 15
	bounded, err := engine.QueryLast(context.Background(), "plant", "m1", types.LastOptions{Before: &before})
	if err != nil || bounded == nil {
		t.Fatalf("query last before = %+v, %v", bounded, err)
	}
	if value, _ := bounded.Value.AsFloat64(); value != 20 {
		t.Fatalf("bounded value = %v, want 20", value)
	}

	missing, err := engine.QueryLast(context.Background(), "plant", "missing", types.LastOptions{})
	if err != nil || missing != nil {
		t.Fatalf("missing metric = %+v, %v", missing, err)
	}

	results, err := engine.QueryLastMany(context.Background(), "plant", []string{"m1", "missing", "m2"}, types.LastOptions{})
	if err != nil {
		t.Fatalf("query last many: %v", err)
	}
	if len(results) != 3 || results[0].Point == nil || results[1].Point != nil || results[2].Point == nil {
		t.Fatalf("last many = %+v", results)
	}
	if text, _ := results[2].Point.Value.AsString(); text != "ok" {
		t.Fatalf("m2 last = %q", text)
	}

	if _, err := engine.QueryLastMany(context.Background(), "plant", nil, types.LastOptions{}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("empty metric list error = %v", err)
	}
}

func TestQueryCountEstimateAndExact(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	writeFloatSeries(t, engine, "plant", "m", base, 4096)
	writeFloatSeries(t, engine, "plant", "m", base+4096, 10)

	estimate, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{Start: base, End: base + 9999})
	if err != nil {
		t.Fatalf("estimate count: %v", err)
	}
	if estimate != 4106 {
		t.Fatalf("estimate = %d, want 4106", estimate)
	}

	exact, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: base + 100, End: base + 199, Exact: true,
	})
	if err != nil {
		t.Fatalf("exact count: %v", err)
	}
	if exact != 100 {
		t.Fatalf("exact = %d, want 100", exact)
	}

	fullExact, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: base, End: base + 9999, Exact: true,
	})
	if err != nil {
		t.Fatalf("exact full count: %v", err)
	}
	if fullExact != 4106 {
		t.Fatalf("exact full = %d, want 4106", fullExact)
	}
}

func TestQueryAggregateOperators(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(0)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 10, Value: types.Float64(10)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 20, Value: types.Float64(20)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 30, Value: types.Float64(30)}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	cases := []struct {
		operator string
		expected []float64
	}{
		{AggregateCount, []float64{1, 1, 1}},
		{AggregateSum, []float64{0, 10, 20}},
		{AggregateMin, []float64{0, 10, 20}},
		{AggregateMax, []float64{0, 10, 20}},
		{AggregateLast, []float64{0, 10, 20}},
		{AggregateAvg, []float64{5, 15, 25}},
	}
	for _, testCase := range cases {
		windows, err := engine.QueryAggregate(context.Background(), "plant", "m", types.AggregateOptions{
			Start: base, End: base + 29, Type: testCase.operator, WindowMs: 10,
		})
		if err != nil {
			t.Fatalf("aggregate %s: %v", testCase.operator, err)
		}
		if len(windows) != len(testCase.expected) {
			t.Fatalf("aggregate %s returned %d windows, want %d", testCase.operator, len(windows), len(testCase.expected))
		}
		for index, window := range windows {
			value, ok := window.Value.AsFloat64()
			if !ok {
				t.Fatalf("aggregate %s window %d is not f64", testCase.operator, index)
			}
			if value != testCase.expected[index] {
				t.Fatalf("aggregate %s window %d = %v, want %v", testCase.operator, index, value, testCase.expected[index])
			}
			if window.Start != base+int64(index)*10 || window.End != base+int64(index+1)*10 {
				t.Fatalf("aggregate %s window %d bounds = [%d, %d)", testCase.operator, index, window.Start, window.End)
			}
		}
	}
}

// TestQueryAggregateAvgInterpolatesAcrossEmptyWindows covers the time-weighted average of a window
// without interior points: the area comes from the pair straddling the window.
func TestQueryAggregateAvgInterpolatesAcrossEmptyWindows(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(0)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 60, Value: types.Float64(60)}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	windows, err := engine.QueryAggregate(context.Background(), "plant", "m", types.AggregateOptions{
		Start: base, End: base + 59, Type: AggregateAvg, WindowMs: 10,
	})
	if err != nil {
		t.Fatalf("aggregate avg: %v", err)
	}
	if len(windows) != 6 {
		t.Fatalf("windows = %d, want 6", len(windows))
	}
	for index, window := range windows {
		value, _ := window.Value.AsFloat64()
		expected := float64(index*10 + 5)
		if value != expected {
			t.Fatalf("window %d avg = %v, want %v", index, value, expected)
		}
		expectedCount := 0
		if index == 0 {
			// Only the leading point is interior; the point at base+60 is the `after` neighbour.
			expectedCount = 1
		}
		if window.Count != expectedCount {
			t.Fatalf("window %d count = %d, want %d", index, window.Count, expectedCount)
		}
	}
}

func TestQueryAggregateEdgeCases(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "status", Point: types.Point{Timestamp: base, Value: types.Text("on")}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	empty, err := engine.QueryAggregate(context.Background(), "plant", "missing", types.AggregateOptions{
		Start: base, End: base + 10, Type: AggregateCount, WindowMs: 10,
	})
	if err != nil {
		t.Fatalf("aggregate empty metric: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty metric windows = %d, want 0", len(empty))
	}

	if _, err := engine.QueryAggregate(context.Background(), "plant", "status", types.AggregateOptions{
		Start: base, End: base + 10, Type: AggregateAvg, WindowMs: 10,
	}); !rtdberrors.IsCode(err, rtdberrors.CodeTypeMismatch) {
		t.Fatalf("avg on string error = %v", err)
	}
	if _, err := engine.QueryAggregate(context.Background(), "plant", "status", types.AggregateOptions{
		Start: base, End: base + 10, Type: AggregateMin, WindowMs: 10,
	}); !rtdberrors.IsCode(err, rtdberrors.CodeTypeMismatch) {
		t.Fatalf("min on string error = %v", err)
	}
	counted, err := engine.QueryAggregate(context.Background(), "plant", "status", types.AggregateOptions{
		Start: base, End: base + 10, Type: AggregateCount, WindowMs: 10,
	})
	if err != nil {
		t.Fatalf("count on string: %v", err)
	}
	if len(counted) != 2 || counted[0].Count != 1 {
		t.Fatalf("count on string windows = %+v", counted)
	}

	if _, err := engine.QueryAggregate(context.Background(), "plant", "status", types.AggregateOptions{
		Start: base, End: base + 10, Type: "median", WindowMs: 10,
	}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("unknown operator error = %v", err)
	}
	if _, err := engine.QueryAggregate(context.Background(), "plant", "status", types.AggregateOptions{
		Start: base, End: base + 10, Type: AggregateCount, WindowMs: 0,
	}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("zero window error = %v", err)
	}
	if _, err := engine.QueryAggregate(context.Background(), "plant", "status", types.AggregateOptions{
		Start: 0, End: types.MaxAggregateWindows * 2, Type: AggregateCount, WindowMs: 1,
	}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("too many windows error = %v", err)
	}
}

func TestQueryAtStepHoldsPreviousValue(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base + 10, Value: types.Float64(1)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 20, Value: types.Float64(2)}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	results, err := engine.QueryAt(context.Background(), "plant", "m", types.AtOptions{
		Timestamps: []int64{base + 20, base + 5, base + 10, base + 15, base + 25},
	})
	if err != nil {
		t.Fatalf("query at: %v", err)
	}
	expectedStates := []types.AtState{types.AtExact, types.AtNoData, types.AtExact, types.AtExact, types.AtExact}
	expectedValues := []float64{2, math.NaN(), 1, 1, 2}
	for index, result := range results {
		if result.Timestamp != []int64{base + 20, base + 5, base + 10, base + 15, base + 25}[index] {
			t.Fatalf("result %d echoes timestamp %d", index, result.Timestamp)
		}
		if result.State != expectedStates[index] {
			t.Fatalf("result %d state = %q, want %q", index, result.State, expectedStates[index])
		}
		if result.State == types.AtNoData {
			if result.Value.IsValid() {
				t.Fatalf("no-data result %d carries a value", index)
			}
			continue
		}
		value, _ := result.Value.AsFloat64()
		if value != expectedValues[index] {
			t.Fatalf("result %d value = %v, want %v", index, value, expectedValues[index])
		}
	}
}

func TestQueryAtLinearInterpolatesAndExtrapolates(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base + 10, Value: types.Float64(0)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 20, Value: types.Float64(100)}},
		{Metric: "counts", Point: types.Point{Timestamp: base + 10, Value: types.Int64(0)}},
		{Metric: "counts", Point: types.Point{Timestamp: base + 20, Value: types.Int64(10)}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	results, err := engine.QueryAt(context.Background(), "plant", "m", types.AtOptions{
		Timestamps: []int64{base + 5, base + 15, base + 25},
		Mode:       InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("query at linear: %v", err)
	}
	if results[1].State != types.AtInterpolated {
		t.Fatalf("middle state = %q, want interpolated", results[1].State)
	}
	if value, _ := results[1].Value.AsFloat64(); value != 50 {
		t.Fatalf("middle value = %v, want 50", value)
	}
	if results[1].Quality != qualityInterpolated {
		t.Fatalf("interpolated quality = 0x%02x, want 0x%02x", results[1].Quality, qualityInterpolated)
	}
	if results[0].State != types.AtExtrapolated || results[2].State != types.AtExtrapolated {
		t.Fatalf("edge states = %q, %q", results[0].State, results[2].State)
	}
	if value, _ := results[0].Value.AsFloat64(); value != 0 {
		t.Fatalf("left extrapolated value = %v, want 0", value)
	}
	if value, _ := results[2].Value.AsFloat64(); value != 100 {
		t.Fatalf("right extrapolated value = %v, want 100", value)
	}

	integer, err := engine.QueryAt(context.Background(), "plant", "counts", types.AtOptions{
		Timestamps: []int64{base + 15},
		Mode:       InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("query at i64: %v", err)
	}
	if value, ok := integer[0].Value.AsInt64(); !ok || value != 5 {
		t.Fatalf("i64 interpolated value = %s", integer[0].Value.String())
	}
}

func TestQueryAtCarriesWorstQualityWhileInterpolating(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base + 10, Value: types.Float64(0), Quality: 0x85}},
		{Metric: "m", Point: types.Point{Timestamp: base + 20, Value: types.Float64(10), Quality: qualityGood}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	results, err := engine.QueryAt(context.Background(), "plant", "m", types.AtOptions{
		Timestamps: []int64{base + 15},
		Mode:       InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("query at: %v", err)
	}
	if results[0].Quality != 0xA5 {
		t.Fatalf("interpolated quality = 0x%02x, want 0xa5", results[0].Quality)
	}

	exact, err := engine.QueryAt(context.Background(), "plant", "m", types.AtOptions{Timestamps: []int64{base + 10}})
	if err != nil {
		t.Fatalf("query at exact: %v", err)
	}
	if exact[0].Quality != 0x85 {
		t.Fatalf("exact quality = 0x%02x, want 0x85", exact[0].Quality)
	}
}

func TestQueryAtRejectsInvalidRequests(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "status", Point: types.Point{Timestamp: base, Value: types.Text("on")}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := engine.QueryAt(context.Background(), "plant", "status", types.AtOptions{}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidPoint) {
		t.Fatalf("empty timestamps error = %v", err)
	}
	if _, err := engine.QueryAt(context.Background(), "plant", "status", types.AtOptions{
		Timestamps: []int64{base}, Mode: "nearest",
	}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidPoint) {
		t.Fatalf("unknown mode error = %v", err)
	}
	tooMany := make([]int64, types.MaxQueryAtTimestamps+1)
	if _, err := engine.QueryAt(context.Background(), "plant", "status", types.AtOptions{Timestamps: tooMany}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidPoint) {
		t.Fatalf("too many timestamps error = %v", err)
	}
	if _, err := engine.QueryAt(context.Background(), "plant", "status", types.AtOptions{
		Timestamps: []int64{base}, Mode: InterpolationLinear,
	}); !rtdberrors.IsCode(err, rtdberrors.CodeTypeMismatch) {
		t.Fatalf("linear on string error = %v", err)
	}
}

// TestQueryRangeExposesStoredQuality checks that the quality array reaches the query result.
func TestQueryRangeExposesStoredQuality(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1), Quality: 0x85}},
		{Metric: "m", Point: types.Point{Timestamp: base + 1, Value: types.Float64(2)}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	series, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: base, End: base + 1})
	if err != nil {
		t.Fatalf("query range: %v", err)
	}
	if len(series.Points) != 2 {
		t.Fatalf("points = %d, want 2", len(series.Points))
	}
	if series.Points[0].Quality != 0x85 || series.Points[1].Quality != qualityGood {
		t.Fatalf("qualities = 0x%02x, 0x%02x", series.Points[0].Quality, series.Points[1].Quality)
	}
}

func crossDayTime(day int, hour int, minute int, second int) int64 {
	return time.Date(2026, 1, day, hour, minute, second, 0, time.Local).UnixMilli()
}

func TestQueryAtCrossDaySemantics(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	day1Late := crossDayTime(10, 23, 0, 0)
	day2Midnight := crossDayTime(11, 0, 0, 0)
	day2One := crossDayTime(11, 1, 0, 0)
	day2Thirteen := crossDayTime(11, 13, 0, 0)
	day3Midnight := crossDayTime(12, 0, 0, 0)
	day3One := crossDayTime(12, 1, 0, 0)

	if _, err := engine.WriteBatch(context.Background(), "xday_main", []types.WritePoint{
		{Metric: "m.xday.f64", Point: types.Point{Timestamp: day1Late, Value: types.Float64(10)}},
		{Metric: "m.xday.f64", Point: types.Point{Timestamp: day2Midnight, Value: types.Float64(20)}},
		{Metric: "m.xday.f64", Point: types.Point{Timestamp: day2One, Value: types.Float64(40)}},
		{Metric: "m.xday.f64", Point: types.Point{Timestamp: day3One, Value: types.Float64(100)}},
	}); err != nil {
		t.Fatalf("write cross-day points: %v", err)
	}

	series, err := engine.QueryRange(context.Background(), "xday_main", "m.xday.f64", types.RangeOptions{
		Start: crossDayTime(10, 0, 0, 0), End: day3One,
	})
	if err != nil {
		t.Fatalf("range cross-day: %v", err)
	}
	if len(series.Points) != 4 || series.Points[0].Timestamp != day1Late || series.Points[3].Timestamp != day3One {
		t.Fatalf("cross-day range points = %+v", series.Points)
	}

	linear, err := engine.QueryAt(context.Background(), "xday_main", "m.xday.f64", types.AtOptions{
		Timestamps: []int64{
			crossDayTime(10, 23, 30, 0),
			day2Midnight,
			crossDayTime(11, 0, 30, 0),
			day2Thirteen,
			day3Midnight,
			crossDayTime(10, 22, 0, 0),
			crossDayTime(12, 2, 0, 0),
		},
		Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("linear cross-day: %v", err)
	}
	expectedStates := []types.AtState{
		types.AtInterpolated, types.AtExact, types.AtInterpolated, types.AtInterpolated,
		types.AtInterpolated, types.AtExtrapolated, types.AtExtrapolated,
	}
	expectedValues := []float64{15, 20, 30, 70, 97.5, 10, 100}
	for index, point := range linear {
		value, _ := point.Value.AsFloat64()
		if point.State != expectedStates[index] || value != expectedValues[index] {
			t.Fatalf("linear[%d] = state %q value %v, want state %q value %v",
				index, point.State, value, expectedStates[index], expectedValues[index])
		}
	}
	if linear[2].Quality != qualityInterpolated {
		t.Fatalf("cross-day interpolated quality = 0x%02x, want 0x%02x", linear[2].Quality, qualityInterpolated)
	}

	step, err := engine.QueryAt(context.Background(), "xday_main", "m.xday.f64", types.AtOptions{
		Timestamps: []int64{
			crossDayTime(10, 22, 0, 0),
			crossDayTime(10, 23, 30, 0),
			day2Midnight,
			crossDayTime(11, 0, 30, 0),
			crossDayTime(11, 22, 0, 0),
		},
	})
	if err != nil {
		t.Fatalf("step cross-day: %v", err)
	}
	stepStates := []types.AtState{types.AtNoData, types.AtExact, types.AtExact, types.AtExact, types.AtExact}
	stepValues := []float64{0, 10, 20, 20, 40}
	for index, point := range step {
		if point.State != stepStates[index] {
			t.Fatalf("step[%d] state = %q, want %q", index, point.State, stepStates[index])
		}
		if point.State == types.AtNoData {
			continue
		}
		if value, _ := point.Value.AsFloat64(); value != stepValues[index] {
			t.Fatalf("step[%d] value = %v, want %v", index, value, stepValues[index])
		}
	}

	// Empty-day gap: only the two endpoint day directories exist, geometric expansion must still find both.
	sparseDir := t.TempDir()
	sparseEngine := openEngine(t, DefaultOptions(sparseDir))
	sparseMidpoint := crossDayTime(12, 12, 0, 0)
	if _, err := sparseEngine.WriteBatch(context.Background(), "xday_sparse", []types.WritePoint{
		{Metric: "m.sparse.mid", Point: types.Point{Timestamp: crossDayTime(10, 12, 0, 0), Value: types.Float64(0)}},
		{Metric: "m.sparse.mid", Point: types.Point{Timestamp: crossDayTime(14, 12, 0, 0), Value: types.Float64(400)}},
	}); err != nil {
		t.Fatalf("write sparse points: %v", err)
	}
	sparseLinear, err := sparseEngine.QueryAt(context.Background(), "xday_sparse", "m.sparse.mid", types.AtOptions{
		Timestamps: []int64{sparseMidpoint}, Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("sparse linear: %v", err)
	}
	if value, _ := sparseLinear[0].Value.AsFloat64(); sparseLinear[0].State != types.AtInterpolated || value != 200 {
		t.Fatalf("sparse midpoint = %+v, want interpolated 200", sparseLinear[0])
	}
	if err := sparseEngine.Close(context.Background()); err != nil {
		t.Fatalf("close sparse engine: %v", err)
	}
	sparseDays, err := store.ListDayDirectories(sparseDir, "xday_sparse")
	if err != nil {
		t.Fatalf("list sparse days: %v", err)
	}
	if len(sparseDays) != 2 || sparseDays[0] != 20260110 || sparseDays[1] != 20260114 {
		t.Fatalf("sparse day directories = %v, want [20260110 20260114]", sparseDays)
	}
}

func TestQueryAtCrossDayBackfillMixedBatch(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	day1Late := crossDayTime(10, 23, 0, 0)
	day2Midnight := crossDayTime(11, 0, 0, 0)
	day2One := crossDayTime(11, 1, 0, 0)
	day2Three := crossDayTime(11, 3, 0, 0)

	result, err := engine.WriteBatch(context.Background(), "xday_backfill", []types.WritePoint{
		{Metric: "m.backfill", Point: types.Point{Timestamp: day2One, Value: types.Float64(40)}},
		{Metric: "m.backfill", Point: types.Point{Timestamp: day1Late, Value: types.Float64(10)}},
		{Metric: "m.backfill", Point: types.Point{Timestamp: day2Three, Value: types.Float64(60)}},
	})
	if err != nil {
		t.Fatalf("write mixed-day batch: %v", err)
	}
	if result.Accepted != 3 {
		t.Fatalf("accepted = %d, want 3", result.Accepted)
	}
	stats, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Write.BackfilledPoints != 1 {
		t.Fatalf("backfilled points = %d, want 1", stats.Write.BackfilledPoints)
	}

	dayOne, err := engine.QueryRange(context.Background(), "xday_backfill", "m.backfill", types.RangeOptions{
		Start: day1Late, End: day1Late,
	})
	if err != nil || len(dayOne.Points) != 1 || dayOne.Points[0].Timestamp != day1Late {
		t.Fatalf("day1 range while buffered = %+v, %v", dayOne, err)
	}
	dayTwo, err := engine.QueryRange(context.Background(), "xday_backfill", "m.backfill", types.RangeOptions{
		Start: day2Midnight, End: day2Three,
	})
	if err != nil || len(dayTwo.Points) != 2 || dayTwo.Points[0].Timestamp != day2One || dayTwo.Points[1].Timestamp != day2Three {
		t.Fatalf("day2 range while buffered = %+v, %v", dayTwo, err)
	}
	interpolated, err := engine.QueryAt(context.Background(), "xday_backfill", "m.backfill", types.AtOptions{
		Timestamps: []int64{day2Midnight}, Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("query at backfill midpoint: %v", err)
	}
	if value, _ := interpolated[0].Value.AsFloat64(); interpolated[0].State != types.AtInterpolated || value != 25 {
		t.Fatalf("backfill midpoint = %+v, want interpolated 25", interpolated[0])
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close engine: %v", err)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	reopenedDayOne, err := reopened.QueryRange(context.Background(), "xday_backfill", "m.backfill", types.RangeOptions{
		Start: day1Late, End: day1Late,
	})
	if err != nil || len(reopenedDayOne.Points) != 1 || reopenedDayOne.Points[0].Timestamp != day1Late {
		t.Fatalf("reopened day1 range = %+v, %v", reopenedDayOne, err)
	}
	reopenedAt, err := reopened.QueryAt(context.Background(), "xday_backfill", "m.backfill", types.AtOptions{
		Timestamps: []int64{day2Midnight}, Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("reopened query at: %v", err)
	}
	if value, _ := reopenedAt[0].Value.AsFloat64(); reopenedAt[0].State != types.AtInterpolated || value != 25 {
		t.Fatalf("reopened midpoint = %+v, want interpolated 25", reopenedAt[0])
	}
	days, err := store.ListDayDirectories(dataDir, "xday_backfill")
	if err != nil {
		t.Fatalf("list backfill days: %v", err)
	}
	if len(days) != 2 || days[0] != 20260110 || days[1] != 20260111 {
		t.Fatalf("backfill day directories = %v, want [20260110 20260111]", days)
	}
}

func TestQueryAtCrossDayI64RoundingAndQuality(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	beforeMidnight := crossDayTime(10, 23, 59, 59)
	afterMidnight := crossDayTime(11, 0, 0, 1)
	day2Midnight := crossDayTime(11, 0, 0, 0)
	if _, err := engine.WriteBatch(context.Background(), "xday_types", []types.WritePoint{
		{Metric: "m.i64neg", Point: types.Point{Timestamp: beforeMidnight, Value: types.Int64(-2)}},
		{Metric: "m.i64neg", Point: types.Point{Timestamp: afterMidnight, Value: types.Int64(-1)}},
		{Metric: "m.i64pos", Point: types.Point{Timestamp: beforeMidnight, Value: types.Int64(1)}},
		{Metric: "m.i64pos", Point: types.Point{Timestamp: afterMidnight, Value: types.Int64(4)}},
		{Metric: "m.qc", Point: types.Point{Timestamp: crossDayTime(10, 23, 0, 0), Value: types.Float64(10)}},
		{Metric: "m.qc", Point: types.Point{Timestamp: crossDayTime(11, 1, 0, 0), Value: types.Float64(40), Quality: 0x83}},
	}); err != nil {
		t.Fatalf("write i64/quality points: %v", err)
	}

	negative, err := engine.QueryAt(context.Background(), "xday_types", "m.i64neg", types.AtOptions{
		Timestamps: []int64{day2Midnight}, Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("negative query at: %v", err)
	}
	if value, ok := negative[0].Value.AsInt64(); !ok || value != -2 {
		t.Fatalf("negative i64 midpoint = %s, want -2 (half away from zero)", negative[0].Value.String())
	}
	positive, err := engine.QueryAt(context.Background(), "xday_types", "m.i64pos", types.AtOptions{
		Timestamps: []int64{day2Midnight}, Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("positive query at: %v", err)
	}
	if value, ok := positive[0].Value.AsInt64(); !ok || value != 3 {
		t.Fatalf("positive i64 midpoint = %s, want 3", positive[0].Value.String())
	}

	quality, err := engine.QueryAt(context.Background(), "xday_types", "m.qc", types.AtOptions{
		Timestamps: []int64{day2Midnight}, Mode: InterpolationLinear,
	})
	if err != nil {
		t.Fatalf("quality query at: %v", err)
	}
	if value, _ := quality[0].Value.AsFloat64(); value != 25 || quality[0].State != types.AtInterpolated {
		t.Fatalf("cross-day quality point = %+v, want interpolated 25", quality[0])
	}
	if quality[0].Quality != 0xA3 {
		t.Fatalf("cross-day interpolated quality = 0x%02x, want 0xa3", quality[0].Quality)
	}
}
