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
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func seedFragmentedReblockDay(t *testing.T, dataDir string, base int64) {
	t.Helper()
	for session := 0; session < 5; session++ {
		engine := openEngine(t, DefaultOptions(dataDir))
		writeFloatSeries(t, engine, "plant", "m.block", base+int64(session)*1_000_000, 1000)
		if err := engine.Close(context.Background()); err != nil {
			t.Fatalf("close session %d: %v", session, err)
		}
	}
}

func TestReblockDryRunAndApply(t *testing.T) {
	dataDir := t.TempDir()
	base := time.Date(2026, time.January, 12, 1, 0, 0, 0, time.Local).UnixMilli()
	day := format.DateNumberFromTimestamp(base)
	seedFragmentedReblockDay(t, dataDir, base)
	dayDirectory := retention.DayDirectoryPath(dataDir, "plant", day)
	segmentPath := filepath.Join(dayDirectory, formatDateLabel(day)+"-001.seg")
	segmentBefore, err := os.ReadFile(segmentPath)
	if err != nil {
		t.Fatalf("read first segment: %v", err)
	}

	planned, err := ReblockDatabase(dataDir, "plant", ReblockOptions{Apply: false, TargetPoints: 4096})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !planned.DryRun || planned.DateNumber != nil || planned.TargetPoints != 4096 {
		t.Fatalf("dry run header = %+v", planned)
	}
	if planned.ScannedDays != 1 || planned.ScannedSegments != 5 || planned.ScannedBlocks != 5 || planned.ScannedPoints != 5000 {
		t.Fatalf("dry run scan = %+v", planned)
	}
	if planned.WrittenSegments != 1 || planned.WrittenBlocks != 2 {
		t.Fatalf("dry run write = %+v", planned)
	}
	if !reflect.DeepEqual(planned.RewrittenDays, []uint32{day}) || len(planned.SkippedDays) != 0 {
		t.Fatalf("dry run days = %+v", planned)
	}
	if planned.AfterBytes <= 0 || planned.SavedBytes != planned.BeforeBytes-planned.AfterBytes {
		t.Fatalf("dry run bytes = %+v", planned)
	}
	segmentAfterDryRun, err := os.ReadFile(segmentPath)
	if err != nil {
		t.Fatalf("read segment after dry run: %v", err)
	}
	if string(segmentAfterDryRun) != string(segmentBefore) {
		t.Fatalf("dry run modified the segment bytes")
	}

	walDay := uint32(20260501)
	walDirectory := retention.DayDirectoryPath(dataDir, "plant", walDay)
	if err := os.MkdirAll(walDirectory, 0o755); err != nil {
		t.Fatalf("mkdir wal day: %v", err)
	}
	if err := os.WriteFile(filepath.Join(walDirectory, formatDateLabel(walDay)+".wal"), []byte("pending"), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	bfillDay := uint32(20260502)
	bfillDirectory := retention.DayDirectoryPath(dataDir, "plant", bfillDay)
	if err := os.MkdirAll(bfillDirectory, 0o755); err != nil {
		t.Fatalf("mkdir bfill day: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bfillDirectory, format.FormatBackfillSegmentFileName(bfillDay)), []byte{}, 0o644); err != nil {
		t.Fatalf("write bfill marker: %v", err)
	}

	applied, err := ReblockDatabase(dataDir, "plant", ReblockOptions{Apply: true, TargetPoints: 4096})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if applied.DryRun {
		t.Fatalf("applied summary still dry run: %+v", applied)
	}
	if !reflect.DeepEqual(applied.RewrittenDays, []uint32{day}) ||
		!reflect.DeepEqual(applied.SkippedDays, []uint32{walDay, bfillDay}) {
		t.Fatalf("applied days = %+v", applied)
	}
	if applied.WrittenSegments != 1 || applied.WrittenBlocks != 2 {
		t.Fatalf("applied write = %+v", applied)
	}

	sequences, err := store.ListSegments(dataDir, "plant")
	if err != nil {
		t.Fatalf("list segments: %v", err)
	}
	daySequences := 0
	for _, descriptor := range sequences {
		if descriptor.DateNumber == day {
			daySequences++
		}
	}
	if daySequences != 1 {
		t.Fatalf("rewritten day segments = %d, want 1", daySequences)
	}
	refs, err := store.ScanBlockRefs(dataDir, "plant")
	if err != nil {
		t.Fatalf("scan block refs: %v", err)
	}
	blockCounts := make([]uint32, 0, 2)
	totalPoints := int64(0)
	for _, ref := range refs {
		if ref.DateNumber != day {
			continue
		}
		blockCounts = append(blockCounts, ref.PointCount)
		totalPoints += int64(ref.PointCount)
	}
	if !reflect.DeepEqual(blockCounts, []uint32{4096, 904}) || totalPoints != 5000 {
		t.Fatalf("rewritten block counts = %v (total %d)", blockCounts, totalPoints)
	}
	if matches, _ := filepath.Glob(filepath.Join(dataDir, "plant", ".reblock-tmp*")); len(matches) != 0 {
		t.Fatalf("leftover temp directories: %v", matches)
	}
	if _, statErr := os.Stat(segmentPath + ".reblock-old"); !os.IsNotExist(statErr) {
		t.Fatalf("leftover backup file (err=%v)", statErr)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	series, err := reopened.QueryRange(context.Background(), "plant", "m.block",
		types.RangeOptions{Start: base, End: base + int64(5_000_000)})
	if err != nil {
		t.Fatalf("query after reblock: %v", err)
	}
	if len(series.Points) != 5000 {
		t.Fatalf("points after reblock = %d, want 5000", len(series.Points))
	}
	for index, point := range series.Points {
		session := index / 1000
		within := index % 1000
		wantTimestamp := base + int64(session)*1_000_000 + int64(within)
		if point.Timestamp != wantTimestamp {
			t.Fatalf("point %d timestamp = %d, want %d", index, point.Timestamp, wantTimestamp)
		}
		value, ok := point.Value.AsFloat64()
		if !ok || value != float64(within) {
			t.Fatalf("point %d value = %v, want %d", index, value, within)
		}
	}
}
