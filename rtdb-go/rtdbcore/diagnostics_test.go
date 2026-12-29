// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func TestDiagnoseDataRootSummarizesBlocks(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.FlushIntervalMs = 60_000
	engine := openEngine(t, options)
	base := time.Date(2026, 12, 20, 8, 0, 0, 0, time.Local).UnixMilli()
	points := make([]types.WritePoint, 0, 5001)
	for index := 0; index < 5000; index++ {
		points = append(points, types.WritePoint{
			Metric: "station01.kwh",
			Point:  types.Point{Timestamp: base + int64(index)*1000, Value: types.Float64(float64(index) * 0.5)},
		})
	}
	points = append(points, types.WritePoint{
		Metric: "station01.status",
		Point:  types.Point{Timestamp: base, Value: types.Text("on")},
	})
	if _, err := engine.WriteBatch(context.Background(), "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	report := DiagnoseDataRoot(dataDir, "")
	if report.DataDir != dataDir {
		t.Fatalf("dataDir = %q, want %q", report.DataDir, dataDir)
	}
	if len(report.Databases) != 1 || report.Databases[0].Database != "plant" {
		t.Fatalf("databases = %+v", report.Databases)
	}
	if len(report.Databases[0].Days) != 1 {
		t.Fatalf("days = %d, want 1", len(report.Databases[0].Days))
	}
	totals := report.Totals
	if totals.Points != 5001 {
		t.Fatalf("points = %d, want 5001", totals.Points)
	}
	if totals.CorruptSegments != 0 {
		t.Fatalf("corruptSegments = %d, want 0", totals.CorruptSegments)
	}
	if totals.Segments != totals.SealedSegments+totals.UnsealedSegments {
		t.Fatalf("segments = %d sealed = %d unsealed = %d", totals.Segments, totals.SealedSegments, totals.UnsealedSegments)
	}
	if totals.Blocks < 2 {
		t.Fatalf("blocks = %d, want at least 2", totals.Blocks)
	}
	if totals.AvgPointsPerBlock <= 0 {
		t.Fatalf("avgPointsPerBlock = %f", totals.AvgPointsPerBlock)
	}
	if totals.ReceivedTimeBlocks != totals.Blocks {
		t.Fatalf("receivedTimeBlocks = %d, blocks = %d", totals.ReceivedTimeBlocks, totals.Blocks)
	}
	if totals.QualityBlocks != 0 || totals.BackfillBlocks != 0 {
		t.Fatalf("quality/backfill blocks = %d/%d, want 0/0", totals.QualityBlocks, totals.BackfillBlocks)
	}
	if totals.SegmentBytes != report.Databases[0].Days[0].SegmentBytes {
		t.Fatalf("day segment bytes mismatch")
	}
	if totals.BlockBytes <= 0 || totals.BlockBytes > totals.SegmentBytes {
		t.Fatalf("blockBytes = %d, segmentBytes = %d", totals.BlockBytes, totals.SegmentBytes)
	}
	if totals.IndexMirrorBytes <= 0 {
		t.Fatalf("indexMirrorBytes = %d, want > 0", totals.IndexMirrorBytes)
	}
	valueCodecTotal := 0
	for _, count := range totals.ValueCodecs {
		valueCodecTotal += count
	}
	if int64(valueCodecTotal) != totals.Blocks {
		t.Fatalf("valueCodecs = %v, blocks = %d", totals.ValueCodecs, totals.Blocks)
	}
}

func TestDiagnoseDataRootFiltersAndToleratesCorruptFiles(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	base := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local).UnixMilli()
	for _, database := range []string{"alpha", "beta"} {
		points := make([]types.WritePoint, 0, 100)
		for index := 0; index < 100; index++ {
			points = append(points, types.WritePoint{
				Metric: "counter",
				Point:  types.Point{Timestamp: base + int64(index)*1000, Value: types.Float64(float64(index))},
			})
		}
		if _, err := engine.WriteBatch(context.Background(), database, points); err != nil {
			t.Fatalf("write %s: %v", database, err)
		}
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	filtered := DiagnoseDataRoot(dataDir, "alpha")
	if len(filtered.Databases) != 1 || filtered.Databases[0].Database != "alpha" {
		t.Fatalf("filtered databases = %+v", filtered.Databases)
	}
	if filtered.Totals.Points != 100 {
		t.Fatalf("filtered points = %d, want 100", filtered.Totals.Points)
	}

	missing := DiagnoseDataRoot(dataDir, "does_not_exist")
	if len(missing.Databases) != 0 || missing.Totals.Segments != 0 || missing.Totals.BlockHeaderRatio != 0 {
		t.Fatalf("missing report = %+v", missing)
	}

	brokenDay := filepath.Join(dataDir, "broken", "20261222")
	if err := os.MkdirAll(brokenDay, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brokenDay, "20261222-001.seg"), []byte("not a segment"), 0o644); err != nil {
		t.Fatalf("write corrupt segment: %v", err)
	}
	withBroken := DiagnoseDataRoot(dataDir, "broken")
	if withBroken.Totals.Segments != 0 || withBroken.Totals.CorruptSegments != 1 || withBroken.Totals.Points != 0 {
		t.Fatalf("broken report = %+v", withBroken.Totals)
	}
}

func TestEngineReceivedTimeDisabledOmitsWindow(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.ReceivedTimeDisabled = true
	engine := openEngine(t, options)
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.Local).UnixMilli()
	points := make([]types.WritePoint, 0, 5000)
	for index := 0; index < 5000; index++ {
		points = append(points, types.WritePoint{
			Metric: "p.counter",
			Point:  types.Point{Timestamp: base + int64(index)*1000, Value: types.Float64(float64(index))},
		})
	}
	if _, err := engine.WriteBatch(context.Background(), "plain", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	report := DiagnoseDataRoot(dataDir, "plain")
	if report.Totals.Blocks < 1 {
		t.Fatalf("blocks = %d, want >= 1", report.Totals.Blocks)
	}
	if report.Totals.ReceivedTimeBlocks != 0 {
		t.Fatalf("receivedTimeBlocks = %d, want 0", report.Totals.ReceivedTimeBlocks)
	}
	if report.Totals.Points != 5000 {
		t.Fatalf("points = %d, want 5000", report.Totals.Points)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	series, err := reopened.QueryRange(context.Background(), "plain", "p.counter", types.RangeOptions{Start: base, End: base + 5000*1000})
	if err != nil {
		t.Fatalf("query range: %v", err)
	}
	if len(series.Points) != 5000 {
		t.Fatalf("points = %d, want 5000", len(series.Points))
	}
	if series.Received != nil {
		t.Fatalf("received = %+v, want nil", series.Received)
	}
}
