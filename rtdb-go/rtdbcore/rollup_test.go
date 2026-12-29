// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func rollupBaseTimestamp() int64 {
	return time.Date(2026, time.December, 24, 0, 0, 0, 0, time.UTC).UnixMilli()
}

func TestRunRollupAggregatesCompletedWindows(t *testing.T) {
	dataDir := t.TempDir()
	base := rollupBaseTimestamp()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.Rollup = RollupOptions{
		Enabled:         true,
		TargetDatabase:  "rollup_avg",
		WindowMs:        60_000,
		IntervalMs:      3_600_000,
		LookbackWindows: 2,
		Aggregate:       RollupAvg,
	}
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	ctx := context.Background()
	points := []types.WritePoint{
		{Metric: "station.a.kwh", Point: types.Point{Timestamp: base, Value: types.Float64(10)}},
		{Metric: "station.a.kwh", Point: types.Point{Timestamp: base + 30_000, Value: types.Float64(20)}},
		{Metric: "station.a.kwh", Point: types.Point{Timestamp: base + 60_000, Value: types.Float64(30)}},
		{Metric: "station.a.kwh", Point: types.Point{Timestamp: base + 90_000, Value: types.Float64(40)}},
		{Metric: "station.a.count", Point: types.Point{Timestamp: base, Value: types.Int64(1)}},
		{Metric: "station.a.count", Point: types.Point{Timestamp: base + 60_000, Value: types.Int64(2)}},
		{Metric: "station.a.label", Point: types.Point{Timestamp: base, Value: types.Text("idle")}},
	}
	if _, err := engine.WriteBatch(ctx, "plant", points); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := engine.UpdateMetricMetadata(ctx, "plant", []store.DatabaseMetricInfo{
		{Name: "station.a.kwh", Label: "Energy", Unit: "kWh", Tags: map[string]string{"site": "A"}},
		{Name: "station.a.count", Tags: map[string]string{"site": "A"}},
	}); err != nil {
		t.Fatalf("metadata: %v", err)
	}

	result, err := engine.RunRollupAt(ctx, base+120_000)
	if err != nil {
		t.Fatalf("run rollup: %v", err)
	}
	if !result.Enabled || result.WindowStart != base+120_000 || result.RangeStart != base {
		t.Fatalf("result window: %+v", result)
	}
	if len(result.SourceDatabases) != 1 || result.SourceDatabases[0] != "plant" {
		t.Fatalf("sources: %+v", result.SourceDatabases)
	}
	if result.Metrics != 2 || result.Points != 4 || result.Accepted < 1 {
		t.Fatalf("result counts: %+v", result)
	}

	kwh, err := engine.QueryRange(ctx, "rollup_avg", "station.a.kwh", types.RangeOptions{Start: base, End: base + 180_000})
	if err != nil {
		t.Fatalf("query kwh: %v", err)
	}
	if len(kwh.Points) != 2 {
		t.Fatalf("kwh points: %+v", kwh.Points)
	}
	if kwh.Points[0].Timestamp != base || kwh.Points[0].Value.String() != "f64(20)" {
		t.Fatalf("kwh window 0: %+v", kwh.Points[0])
	}
	if kwh.Points[1].Timestamp != base+60_000 || kwh.Points[1].Value.String() != "f64(37.5)" {
		t.Fatalf("kwh window 1: %+v", kwh.Points[1])
	}

	count, err := engine.QueryRange(ctx, "rollup_avg", "station.a.count", types.RangeOptions{Start: base, End: base + 180_000})
	if err != nil {
		t.Fatalf("query count: %v", err)
	}
	if len(count.Points) != 2 || count.Points[0].Value.String() != "f64(1.5)" || count.Points[1].Value.String() != "f64(2)" {
		t.Fatalf("count points: %+v", count.Points)
	}

	summaries, err := engine.ListMetrics(ctx, "rollup_avg")
	if err != nil {
		t.Fatalf("list metrics: %v", err)
	}
	if len(summaries) != 2 || summaries[0].Metric != "station.a.count" || summaries[1].Metric != "station.a.kwh" {
		t.Fatalf("target metrics: %+v", summaries)
	}

	metadata, err := engine.ListMetricMetadata(ctx, "rollup_avg")
	if err != nil {
		t.Fatalf("list metadata: %v", err)
	}
	foundMetadata := false
	for _, entry := range metadata {
		if entry.Name != "station.a.kwh" {
			continue
		}
		foundMetadata = true
		if entry.Label != "Energy" || entry.Unit != "kWh" || entry.Tags["site"] != "A" {
			t.Fatalf("metadata copy: %+v", entry)
		}
	}
	if !foundMetadata {
		t.Fatalf("station.a.kwh metadata missing: %+v", metadata)
	}

	// A repeated tick recomputes the same windows idempotently.
	repeated, err := engine.RunRollupAt(ctx, base+120_000)
	if err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if repeated.Points != 4 {
		t.Fatalf("repeat points: %+v", repeated)
	}
	after, err := engine.QueryRange(ctx, "rollup_avg", "station.a.kwh", types.RangeOptions{Start: base, End: base + 180_000})
	if err != nil {
		t.Fatalf("query after repeat: %v", err)
	}
	if len(after.Points) != 2 {
		t.Fatalf("after repeat points: %d, want 2", len(after.Points))
	}
}

func TestRunRollupDisabledAndExplicitSources(t *testing.T) {
	ctx := context.Background()
	base := rollupBaseTimestamp()

	disabledData := t.TempDir()
	disabledOptions := DefaultOptions(disabledData)
	disabledOptions.BlockTargetPoints = 4096
	disabled := openEngine(t, disabledOptions)
	disabledResult, err := disabled.RunRollupAt(ctx, base)
	if err != nil {
		t.Fatalf("disabled rollup: %v", err)
	}
	if disabledResult.Enabled || disabledResult.Points != 0 || len(disabledResult.SourceDatabases) != 0 {
		t.Fatalf("disabled result: %+v", disabledResult)
	}
	if err := disabled.Close(ctx); err != nil {
		t.Fatalf("close disabled: %v", err)
	}

	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.Rollup = RollupOptions{
		Enabled:         true,
		TargetDatabase:  "summary",
		SourceDatabases: []string{"alpha", "beta", "summary", "alpha"},
		WindowMs:        60_000,
		IntervalMs:      3_600_000,
		LookbackWindows: 1,
		Aggregate:       RollupSum,
	}
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(ctx) }()
	if _, err := engine.WriteBatch(ctx, "alpha", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1.5)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 20_000, Value: types.Float64(2.5)}},
	}); err != nil {
		t.Fatalf("write alpha: %v", err)
	}
	if _, err := engine.WriteBatch(ctx, "beta", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(7)}},
	}); err != nil {
		t.Fatalf("write beta: %v", err)
	}
	if _, err := engine.WriteBatch(ctx, "gamma", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(9)}},
	}); err != nil {
		t.Fatalf("write gamma: %v", err)
	}
	result, err := engine.RunRollupAt(ctx, base+60_000)
	if err != nil {
		t.Fatalf("rollup: %v", err)
	}
	if len(result.SourceDatabases) != 2 || result.SourceDatabases[0] != "alpha" || result.SourceDatabases[1] != "beta" {
		t.Fatalf("sources: %+v", result.SourceDatabases)
	}
	if result.Points != 2 {
		t.Fatalf("points: %+v", result)
	}
	alpha, err := engine.QueryRange(ctx, "summary", "m", types.RangeOptions{Start: base, End: base + 60_000})
	if err != nil {
		t.Fatalf("query summary: %v", err)
	}
	if len(alpha.Points) != 1 || alpha.Points[0].Timestamp != base || alpha.Points[0].Value.String() != "f64(4)" {
		t.Fatalf("summary points: %+v", alpha.Points)
	}
}

func TestNormalizeRollupOptions(t *testing.T) {
	defaults := normalizeRollupOptions(RollupOptions{})
	if defaults.Enabled || defaults.TargetDatabase != "rollup" || defaults.WindowMs != 60_000 ||
		defaults.IntervalMs != 60_000 || defaults.LookbackWindows != 3 || defaults.Aggregate != RollupAvg {
		t.Fatalf("defaults: %+v", defaults)
	}
	normalized := normalizeRollupOptions(RollupOptions{
		Enabled:         true,
		TargetDatabase:  "bad name!",
		SourceDatabases: []string{"a", "a", "bad name", "rollup", "b"},
		WindowMs:        10,
		IntervalMs:      9_999_999_999,
		LookbackWindows: -5,
		Aggregate:       "median",
	})
	if normalized.TargetDatabase != "rollup" {
		t.Fatalf("target: %q", normalized.TargetDatabase)
	}
	if len(normalized.SourceDatabases) != 2 || normalized.SourceDatabases[0] != "a" || normalized.SourceDatabases[1] != "b" {
		t.Fatalf("sources: %+v", normalized.SourceDatabases)
	}
	if normalized.WindowMs != 1_000 || normalized.IntervalMs != 3_600_000 || normalized.LookbackWindows != 1 ||
		normalized.Aggregate != RollupAvg {
		t.Fatalf("clamps: %+v", normalized)
	}
}
