// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"math"
	"testing"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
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
