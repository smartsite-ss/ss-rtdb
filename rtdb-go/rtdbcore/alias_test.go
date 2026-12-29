// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func TestMetricAliasesRedirectQueryPrimitives(t *testing.T) {
	dataDir := t.TempDir()
	base := time.Date(2026, 11, 24, 10, 0, 0, 0, time.Local).UnixMilli()
	ctx := context.Background()

	engine := openEngine(t, DefaultOptions(dataDir))
	if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
		{Metric: "station.kwh.v2", Point: types.Point{Timestamp: base, Value: types.Float64(10)}},
		{Metric: "station.kwh.v2", Point: types.Point{Timestamp: base + 1000, Value: types.Float64(20)}},
		{Metric: "station.kwh.v2", Point: types.Point{Timestamp: base + 2000, Value: types.Float64(30)}},
	}); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	record := store.MetricAliasRecord{
		Version:  store.MetricAliasesVersion,
		Database: "plant",
		Aliases: map[string]string{
			"station.kwh.v1":  "station.kwh.mid",
			"station.kwh.mid": "station.kwh.v2",
		},
	}
	if !store.WriteMetricAliases(filepath.Join(dataDir, "plant"), record) {
		t.Fatal("write aliases failed")
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(ctx) }()

	if got := reopened.ResolveMetricAlias("plant", "station.kwh.v1"); got != "station.kwh.v2" {
		t.Fatalf("resolved alias = %q, want station.kwh.v2", got)
	}
	if got := reopened.ResolveMetricAlias("plant", "station.kwh.v9"); got != "station.kwh.v9" {
		t.Fatalf("unknown alias = %q", got)
	}
	if ok, err := reopened.HasMetric(ctx, "plant", "station.kwh.v1"); err != nil || !ok {
		t.Fatalf("has metric alias = %v, %v", ok, err)
	}
	if ok, err := reopened.HasMetric(ctx, "plant", "station.kwh.v9"); err != nil || ok {
		t.Fatalf("has metric unknown = %v, %v", ok, err)
	}

	series, err := reopened.QueryRange(ctx, "plant", "station.kwh.v1",
		types.RangeOptions{Start: base, End: base + 2000})
	if err != nil {
		t.Fatalf("query range: %v", err)
	}
	if series.Metric != "station.kwh.v1" {
		t.Fatalf("series metric = %q, want requested name", series.Metric)
	}
	if len(series.Points) != 3 {
		t.Fatalf("range points = %d, want 3", len(series.Points))
	}
	wantValues := []float64{10, 20, 30}
	for index, point := range series.Points {
		value, ok := point.Value.AsFloat64()
		if !ok || value != wantValues[index] {
			t.Fatalf("point[%d] = %v ok=%v, want %v", index, value, ok, wantValues[index])
		}
	}

	last, err := reopened.QueryLast(ctx, "plant", "station.kwh.v1", types.LastOptions{})
	if err != nil || last == nil {
		t.Fatalf("query last = %v, %v", last, err)
	}
	if value, _ := last.Value.AsFloat64(); value != 30 {
		t.Fatalf("last value = %v, want 30", value)
	}
	lastMany, err := reopened.QueryLastMany(ctx, "plant",
		[]string{"station.kwh.v1", "missing.metric"}, types.LastOptions{})
	if err != nil || len(lastMany) != 2 {
		t.Fatalf("query last many = %v, %v", lastMany, err)
	}
	if lastMany[0].Metric != "station.kwh.v1" || lastMany[0].Point == nil {
		t.Fatalf("last many[0] = %+v", lastMany[0])
	}
	if value, _ := lastMany[0].Point.Value.AsFloat64(); value != 30 {
		t.Fatalf("last many[0] value = %v, want 30", value)
	}
	if lastMany[1].Point != nil {
		t.Fatalf("last many[1] = %+v, want nil point", lastMany[1])
	}

	count, err := reopened.QueryCount(ctx, "plant", "station.kwh.v1",
		types.CountOptions{Start: base, End: base + 2000})
	if err != nil || count != 3 {
		t.Fatalf("estimate count = %d, %v", count, err)
	}
	count, err = reopened.QueryCount(ctx, "plant", "station.kwh.v1",
		types.CountOptions{Start: base, End: base + 2000, Exact: true})
	if err != nil || count != 3 {
		t.Fatalf("exact count = %d, %v", count, err)
	}

	aliasAggregate, err := reopened.QueryAggregate(ctx, "plant", "station.kwh.v1", types.AggregateOptions{
		Start: base, End: base + 2000, Type: AggregateMax, WindowMs: 1000,
	})
	if err != nil {
		t.Fatalf("alias aggregate: %v", err)
	}
	targetAggregate, err := reopened.QueryAggregate(ctx, "plant", "station.kwh.v2", types.AggregateOptions{
		Start: base, End: base + 2000, Type: AggregateMax, WindowMs: 1000,
	})
	if err != nil {
		t.Fatalf("target aggregate: %v", err)
	}
	if !reflect.DeepEqual(aliasAggregate, targetAggregate) {
		t.Fatalf("alias aggregate = %+v, target = %+v", aliasAggregate, targetAggregate)
	}
	hasThirty := false
	for _, window := range aliasAggregate {
		if value, ok := window.Value.AsFloat64(); ok && value == 30 {
			hasThirty = true
		}
	}
	if !hasThirty {
		t.Fatalf("alias aggregate windows = %+v, want a window with value 30", aliasAggregate)
	}

	at, err := reopened.QueryAt(ctx, "plant", "station.kwh.v1", types.AtOptions{
		Timestamps: []int64{base + 500, base + 1500},
		Mode:       InterpolationLinear,
	})
	if err != nil || len(at) != 2 {
		t.Fatalf("query at = %v, %v", at, err)
	}
	if value, _ := at[0].Value.AsFloat64(); value != 15 || at[0].State != types.AtInterpolated {
		t.Fatalf("at[0] = %+v, want 15 interpolated", at[0])
	}
	if value, _ := at[1].Value.AsFloat64(); value != 25 {
		t.Fatalf("at[1] = %+v, want 25", at[1])
	}

	backupRoot := t.TempDir()
	day := format.DateNumberFromTimestamp(base)
	backup, err := reopened.Backup(ctx, "plant", backupRoot, BackupOptions{StartDay: &day, EndDay: &day})
	if err != nil {
		t.Fatalf("range backup: %v", err)
	}
	if !backup.Partial {
		t.Fatalf("range backup partial = %v, want true", backup.Partial)
	}
	aliasesPath := filepath.Join(backup.TargetDirectory, store.MetricAliasesFileName)
	if _, err := os.Stat(aliasesPath); err != nil {
		t.Fatalf("aliases.json missing from range backup: %v", err)
	}
	backedUp, valid := store.ReadMetricAliases(backup.TargetDirectory, "plant")
	if !valid || !reflect.DeepEqual(backedUp.Aliases, record.Aliases) {
		t.Fatalf("backed up aliases = %+v valid=%v", backedUp, valid)
	}
}

func TestMetricAliasesCycleLeavesRequestedNameUntouched(t *testing.T) {
	dataDir := t.TempDir()
	base := time.Date(2026, 11, 24, 10, 0, 0, 0, time.Local).UnixMilli()
	ctx := context.Background()

	engine := openEngine(t, DefaultOptions(dataDir))
	if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
		{Metric: "a.metric", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
		{Metric: "b.metric", Point: types.Point{Timestamp: base, Value: types.Float64(2)}},
	}); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	record := store.MetricAliasRecord{
		Version:  store.MetricAliasesVersion,
		Database: "plant",
		Aliases: map[string]string{
			"a.metric": "b.metric",
			"b.metric": "a.metric",
		},
	}
	if !store.WriteMetricAliases(filepath.Join(dataDir, "plant"), record) {
		t.Fatal("write aliases failed")
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(ctx) }()
	if got := reopened.ResolveMetricAlias("plant", "a.metric"); got != "a.metric" {
		t.Fatalf("cycle resolution = %q, want a.metric", got)
	}
	series, err := reopened.QueryRange(ctx, "plant", "a.metric",
		types.RangeOptions{Start: base, End: base})
	if err != nil || len(series.Points) != 1 {
		t.Fatalf("cycle range = %+v, %v", series, err)
	}
	if value, _ := series.Points[0].Value.AsFloat64(); value != 1 {
		t.Fatalf("cycle range value = %v, want 1", value)
	}
}

func TestEngineListMetricNamesByTagsUsesTagIndex(t *testing.T) {
	dataDir := t.TempDir()
	base := time.Date(2026, 11, 24, 0, 0, 0, 0, time.Local).UnixMilli()
	ctx := context.Background()

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(ctx) }()
	if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
		{Metric: "m.a", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
		{Metric: "m.b", Point: types.Point{Timestamp: base, Value: types.Float64(2)}},
	}); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if _, err := engine.UpdateMetricMetadata(ctx, "plant", []store.DatabaseMetricInfo{
		{Name: "m.a", Tags: map[string]string{"site": "A"}},
		{Name: "m.b", Tags: map[string]string{"site": "B"}},
	}); err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	directory := filepath.Join(dataDir, "plant")
	if _, err := os.Stat(store.TagIndexFilePath(directory)); err != nil {
		t.Fatalf("tag-index.json not written: %v", err)
	}
	matches, err := engine.ListMetricNamesByTags(ctx, "plant", [][2]string{{"site", "A"}})
	if err != nil || !reflect.DeepEqual(matches, []string{"m.a"}) {
		t.Fatalf("tags A = %v, %v", matches, err)
	}
	matches, err = engine.ListMetricNamesByTags(ctx, "plant", [][2]string{{"site", "B"}})
	if err != nil || !reflect.DeepEqual(matches, []string{"m.b"}) {
		t.Fatalf("tags B = %v, %v", matches, err)
	}

	if err := os.Remove(store.TagIndexFilePath(directory)); err != nil {
		t.Fatalf("remove tag index: %v", err)
	}
	if _, err := engine.UpdateMetricMetadata(ctx, "plant", []store.DatabaseMetricInfo{
		{Name: "m.b", Tags: map[string]string{"site": "A"}},
	}); err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	if _, err := os.Stat(store.TagIndexFilePath(directory)); err != nil {
		t.Fatalf("tag-index.json not recreated: %v", err)
	}
	matches, err = engine.ListMetricNamesByTags(ctx, "plant", [][2]string{{"site", "A"}})
	if err != nil || !reflect.DeepEqual(matches, []string{"m.a", "m.b"}) {
		t.Fatalf("tags A after update = %v, %v", matches, err)
	}
	matches, err = engine.ListMetricNamesByTags(ctx, "plant", [][2]string{{"site", "B"}})
	if err != nil || len(matches) != 0 {
		t.Fatalf("tags B after update = %v, %v", matches, err)
	}
	index, valid := store.ReadValidTagIndexFile(directory, "plant")
	if !valid || len(index.Entries) != 1 {
		t.Fatalf("tag index = %+v, valid=%v", index, valid)
	}
}
