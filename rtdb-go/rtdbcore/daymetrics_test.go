// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func metricCountPoint(metric string, timestamp int64) types.WritePoint {
	return types.WritePoint{
		Metric: metric,
		Point:  types.Point{Timestamp: timestamp, Value: types.Float64(1)},
	}
}

// writeClosedDayMetrics writes points into a closed database (engine close flushes and seals everything).
func writeClosedDayMetrics(t *testing.T, dataDir string, database string, points []types.WritePoint) {
	t.Helper()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	if _, err := engine.WriteBatch(context.Background(), database, points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
}

func listMetricNames(t *testing.T, engine *Engine, database string) []string {
	t.Helper()
	metrics, err := engine.ListMetrics(context.Background(), database)
	if err != nil {
		t.Fatalf("list metrics: %v", err)
	}
	names := make([]string, len(metrics))
	for index, metric := range metrics {
		names[index] = metric.Metric
	}
	return names
}

func TestMetricCountTracksBufferedSealedAndCrossDay(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayB := time.Date(2020, time.January, 11, 10, 0, 0, 0, time.Local).UnixMilli()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.BlockMinPoints = 64
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()

	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.one", dayA)}); err != nil {
		t.Fatalf("write m.one: %v", err)
	}
	count, err := engine.MetricCount(ctx, "db")
	if err != nil || count != 1 {
		t.Fatalf("metric count = %d, err = %v, want 1", count, err)
	}
	if names := listMetricNames(t, engine, "db"); len(names) != 1 {
		t.Fatalf("list metrics = %v, want 1 entry", names)
	}

	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.two", dayA+1000)}); err != nil {
		t.Fatalf("write m.two: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count = %d, err = %v, want 2", count, err)
	}

	// Flush a full block so the active unsealed segment also holds data while the buffer drains.
	fullBlock := make([]types.WritePoint, 4096)
	for index := range fullBlock {
		fullBlock[index] = metricCountPoint("m.full", dayA+2000+int64(index))
	}
	if _, err := engine.WriteBatch(ctx, "db", fullBlock); err != nil {
		t.Fatalf("write m.full: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 3 {
		t.Fatalf("metric count = %d, err = %v, want 3", count, err)
	}
	if names := listMetricNames(t, engine, "db"); len(names) != 3 {
		t.Fatalf("list metrics = %v, want 3 entries", names)
	}

	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.other-day", dayB)}); err != nil {
		t.Fatalf("write m.other-day: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 4 {
		t.Fatalf("metric count = %d, err = %v, want 4", count, err)
	}
	if names := listMetricNames(t, engine, "db"); len(names) != 4 {
		t.Fatalf("list metrics = %v, want 4 entries", names)
	}
}

func TestMetricCountPersistsSidecarOnlyForInactiveDays(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayNumber := format.DateNumberFromTimestamp(dayA)
	sidecarPath := filepath.Join(dataDir, "db", fmt.Sprintf("%08d", dayNumber), format.FormatDayMetricsFileName(dayNumber))

	engine := openEngine(t, DefaultOptions(dataDir))
	if _, err := engine.WriteBatch(context.Background(), "db", []types.WritePoint{metricCountPoint("m.one", dayA)}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if count, err := engine.MetricCount(context.Background(), "db"); err != nil || count != 1 {
		t.Fatalf("metric count = %d, err = %v, want 1", count, err)
	}
	if _, err := os.Stat(sidecarPath); !os.IsNotExist(err) {
		t.Fatalf("an active day must not persist a sidecar, stat error = %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close engine: %v", err)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	if count, err := reopened.MetricCount(context.Background(), "db"); err != nil || count != 1 {
		t.Fatalf("reopened metric count = %d, err = %v, want 1", count, err)
	}
	if _, err := os.Stat(sidecarPath); err != nil {
		t.Fatalf("a sealed historical day must persist a sidecar: %v", err)
	}
}

func TestMetricCountDropsRetentionRemovedDays(t *testing.T) {
	dataDir := t.TempDir()
	now := time.Now()
	expiredTimestamp := time.Date(now.Year(), now.Month(), now.Day()-30, 10, 0, 0, 0, time.Local).UnixMilli()
	keptTimestamp := time.Date(now.Year(), now.Month(), now.Day()-1, 10, 0, 0, 0, time.Local).UnixMilli()
	expiredNumber := format.DateNumberFromTimestamp(expiredTimestamp)
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{
		metricCountPoint("old.only", expiredTimestamp),
		metricCountPoint("recent.metric", keptTimestamp),
	})

	options := DefaultOptions(dataDir)
	options.RetentionDays = 7
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()

	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count before retention = %d, err = %v, want 2", count, err)
	}
	results, err := engine.RunRetention(ctx)
	if err != nil {
		t.Fatalf("run retention: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("retention results = %d, want 1", len(results))
	}
	if len(results[0].DeletedDateNumbers) != 1 || results[0].DeletedDateNumbers[0] != expiredNumber {
		t.Fatalf("deleted days = %v, want [%d]", results[0].DeletedDateNumbers, expiredNumber)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 1 {
		t.Fatalf("metric count after retention = %d, err = %v, want 1", count, err)
	}
	names := listMetricNames(t, engine, "db")
	if len(names) != 1 || names[0] != "recent.metric" {
		t.Fatalf("list metrics after retention = %v, want [recent.metric]", names)
	}
}

func TestMetricCountInvalidatesAfterRestore(t *testing.T) {
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	sourceDir := t.TempDir()
	writeClosedDayMetrics(t, sourceDir, "db", []types.WritePoint{
		metricCountPoint("restored.a", dayA),
		metricCountPoint("restored.b", dayA+1000),
	})
	backupRoot := filepath.Join(t.TempDir(), "backup")
	source := openEngine(t, DefaultOptions(sourceDir))
	if _, err := source.MetricCount(context.Background(), "db"); err != nil {
		t.Fatalf("source metric count: %v", err)
	}
	if _, err := source.Backup(context.Background(), "db", backupRoot, BackupOptions{}); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if err := source.Close(context.Background()); err != nil {
		t.Fatalf("close source: %v", err)
	}

	targetDir := t.TempDir()
	writeClosedDayMetrics(t, targetDir, "db", []types.WritePoint{metricCountPoint("before.metric", dayA)})
	target := openEngine(t, DefaultOptions(targetDir))
	defer func() { _ = target.Close(context.Background()) }()
	ctx := context.Background()
	if count, err := target.MetricCount(ctx, "db"); err != nil || count != 1 {
		t.Fatalf("target metric count before restore = %d, err = %v, want 1", count, err)
	}
	if _, err := target.Restore(ctx, backupRoot, "db"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if count, err := target.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("target metric count after restore = %d, err = %v, want 2", count, err)
	}
	names := listMetricNames(t, target, "db")
	if len(names) != 2 || names[0] != "restored.a" || names[1] != "restored.b" {
		t.Fatalf("list metrics after restore = %v, want [restored.a restored.b]", names)
	}
}
