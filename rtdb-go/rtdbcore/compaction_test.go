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

func compactionTimestampAtOffset(offset int, hour int) int64 {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day()-offset, hour, 0, 0, 0, time.Local).UnixMilli()
}

func compactionDayAtOffset(offset int) uint32 {
	now := time.Now()
	return format.DateNumberFromTimestamp(
		time.Date(now.Year(), now.Month(), now.Day()-offset, 12, 0, 0, 0, time.Local).UnixMilli())
}

func seedCompactionPoints(t *testing.T, dataDir string, points []types.WritePoint) {
	t.Helper()
	engine := openEngine(t, DefaultOptions(dataDir))
	if _, err := engine.WriteBatch(context.Background(), "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func seriesWritePoints(metric string, base int64, values []float64) []types.WritePoint {
	points := make([]types.WritePoint, 0, len(values))
	for index, value := range values {
		points = append(points, types.WritePoint{
			Metric: metric,
			Point:  types.Point{Timestamp: base + int64(index)*1000, Value: types.Float64(value)},
		})
	}
	return points
}

func TestCompactDatabaseDryRunPartialAndWalSkip(t *testing.T) {
	dataDir := t.TempDir()
	dayFresh := compactionDayAtOffset(3)
	dayMixed := compactionDayAtOffset(10)
	dayAll := compactionDayAtOffset(30)
	dayWal := compactionDayAtOffset(40)
	freshBase := compactionTimestampAtOffset(3, 10)
	mixedBase := compactionTimestampAtOffset(10, 10)
	allBase := compactionTimestampAtOffset(30, 10)

	points := make([]types.WritePoint, 0, 16)
	points = append(points, seriesWritePoints("temp.raw", freshBase, []float64{1, 2})...)
	points = append(points, seriesWritePoints("temp.raw", mixedBase, []float64{1, 2, 3})...)
	points = append(points, seriesWritePoints("keep.core", mixedBase, []float64{10, 20, 30})...)
	points = append(points, seriesWritePoints("temp.raw", allBase, []float64{4, 5})...)
	seedCompactionPoints(t, dataDir, points)

	if err := retention.WriteRetentionPolicyFile(filepath.Join(dataDir, "plant"), 60,
		[]retention.PrefixRule{{Prefix: "temp.", RetentionDays: 5}}); err != nil {
		t.Fatalf("write retention policy: %v", err)
	}
	walDayDirectory := filepath.Join(dataDir, "plant", formatDateLabel(dayWal))
	if err := os.MkdirAll(walDayDirectory, 0o755); err != nil {
		t.Fatalf("mkdir wal day: %v", err)
	}
	if err := os.WriteFile(filepath.Join(walDayDirectory, formatDateLabel(dayWal)+".wal"),
		[]byte("pending"), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}

	mixedDirectory := filepath.Join(dataDir, "plant", formatDateLabel(dayMixed))
	mixedSegmentPath := filepath.Join(mixedDirectory, formatDateLabel(dayMixed)+"-001.seg")
	mixedSegmentBefore, err := os.ReadFile(mixedSegmentPath)
	if err != nil {
		t.Fatalf("read mixed segment: %v", err)
	}
	nowMs := time.Now().UnixMilli()

	dryRun, err := CompactDatabase(dataDir, "plant", CompactionOptions{Expire: false, NowMs: nowMs})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if dryRun.Expire || !dryRun.DryRun {
		t.Fatalf("dry run flags = expire:%v dryRun:%v", dryRun.Expire, dryRun.DryRun)
	}
	if dryRun.ScannedDays != 4 || dryRun.RewrittenSegments != 1 || dryRun.DeletedSegments != 1 ||
		dryRun.DroppedBlocks != 2 || dryRun.DroppedPoints != 5 {
		t.Fatalf("dry run summary = %+v", dryRun)
	}
	if len(dryRun.DeletedDays) != 0 {
		t.Fatalf("dry run deletedDays = %v", dryRun.DeletedDays)
	}
	if !reflect.DeepEqual(dryRun.SkippedDays, []uint32{dayWal}) {
		t.Fatalf("dry run skippedDays = %v, want [%d]", dryRun.SkippedDays, dayWal)
	}
	if dryRun.FreedBytes != 0 {
		t.Fatalf("dry run freedBytes = %d, want 0", dryRun.FreedBytes)
	}
	afterSegment, err := os.ReadFile(mixedSegmentPath)
	if err != nil || !reflect.DeepEqual(afterSegment, mixedSegmentBefore) {
		t.Fatalf("dry run modified segment (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plant", formatDateLabel(dayAll))); err != nil {
		t.Fatalf("dry run removed dayAll directory: %v", err)
	}

	restricted, err := CompactDatabase(dataDir, "plant",
		CompactionOptions{Expire: false, NowMs: nowMs, DateNumber: &dayAll})
	if err != nil {
		t.Fatalf("restricted dry run: %v", err)
	}
	if restricted.ScannedDays != 1 || restricted.DroppedBlocks != 1 || restricted.DroppedPoints != 2 ||
		restricted.DeletedSegments != 1 || restricted.RewrittenSegments != 0 || len(restricted.DeletedDays) != 0 {
		t.Fatalf("restricted summary = %+v", restricted)
	}

	applied, err := CompactDatabase(dataDir, "plant", CompactionOptions{Expire: true, NowMs: nowMs})
	if err != nil {
		t.Fatalf("applied compaction: %v", err)
	}
	if !applied.Expire || applied.DryRun || applied.ScannedDays != 4 ||
		applied.RewrittenSegments != 1 || applied.DeletedSegments != 1 ||
		applied.DroppedBlocks != 2 || applied.DroppedPoints != 5 {
		t.Fatalf("applied summary = %+v", applied)
	}
	if !reflect.DeepEqual(applied.DeletedDays, []uint32{dayAll}) {
		t.Fatalf("deletedDays = %v, want [%d]", applied.DeletedDays, dayAll)
	}
	if !reflect.DeepEqual(applied.SkippedDays, []uint32{dayWal}) {
		t.Fatalf("skippedDays = %v, want [%d]", applied.SkippedDays, dayWal)
	}
	if applied.FreedBytes <= 0 {
		t.Fatalf("freedBytes = %d, want > 0", applied.FreedBytes)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plant", formatDateLabel(dayAll))); !os.IsNotExist(err) {
		t.Fatalf("dayAll still exists (err=%v)", err)
	}
	if _, err := os.Stat(walDayDirectory); err != nil {
		t.Fatalf("WAL day was removed: %v", err)
	}
	if _, err := os.Stat(mixedSegmentPath); err != nil {
		t.Fatalf("mixed segment missing: %v", err)
	}

	record, valid := store.ReadValidDatabaseMetricsFile(filepath.Join(dataDir, "plant"), "plant")
	if !valid {
		t.Fatal("metrics.json not valid after compaction")
	}
	if !reflect.DeepEqual(record.Metrics, []string{"keep.core", "temp.raw"}) {
		t.Fatalf("metrics = %v", record.Metrics)
	}
	recordDays := make([]uint32, 0, len(record.Days))
	for _, entry := range record.Days {
		recordDays = append(recordDays, entry.Day)
	}
	if !reflect.DeepEqual(recordDays, []uint32{dayMixed, dayFresh}) {
		t.Fatalf("record days = %v, want [%d %d]", recordDays, dayMixed, dayFresh)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	mixedTemp, err := reopened.QueryRange(context.Background(), "plant", "temp.raw",
		types.RangeOptions{Start: mixedBase, End: mixedBase + 2000})
	if err != nil || len(mixedTemp.Points) != 0 {
		t.Fatalf("mixed temp after compaction = %+v, %v", mixedTemp, err)
	}
	mixedKeep, err := reopened.QueryRange(context.Background(), "plant", "keep.core",
		types.RangeOptions{Start: mixedBase, End: mixedBase + 2000})
	if err != nil || len(mixedKeep.Points) != 3 {
		t.Fatalf("mixed keep after compaction = %+v, %v", mixedKeep, err)
	}
	for index, point := range mixedKeep.Points {
		value, _ := point.Value.AsFloat64()
		if value != float64((index+1)*10) {
			t.Fatalf("mixed keep[%d] = %v", index, value)
		}
	}
	freshTemp, err := reopened.QueryRange(context.Background(), "plant", "temp.raw",
		types.RangeOptions{Start: freshBase, End: freshBase + 1000})
	if err != nil || len(freshTemp.Points) != 2 {
		t.Fatalf("fresh temp after compaction = %+v, %v", freshTemp, err)
	}
}

func TestCompactDatabaseUnsealedSegmentRewrite(t *testing.T) {
	dataDir := t.TempDir()
	dayOld := compactionDayAtOffset(20)
	base := compactionTimestampAtOffset(20, 10)
	points := make([]types.WritePoint, 0, 8)
	points = append(points, seriesWritePoints("temp.raw", base, []float64{1, 2, 3})...)
	points = append(points, seriesWritePoints("keep.core", base, []float64{7, 8, 9})...)
	seedCompactionPoints(t, dataDir, points)
	if err := retention.WriteRetentionPolicyFile(filepath.Join(dataDir, "plant"), 60,
		[]retention.PrefixRule{{Prefix: "temp.", RetentionDays: 5}}); err != nil {
		t.Fatalf("write retention policy: %v", err)
	}

	dayLabel := formatDateLabel(dayOld)
	dayDirectory := filepath.Join(dataDir, "plant", dayLabel)
	segmentPath := filepath.Join(dayDirectory, dayLabel+"-001.seg")
	indexPath := filepath.Join(dayDirectory, dayLabel+"-001.idx")
	segmentBytes, err := os.ReadFile(segmentPath)
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	indexInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	footerStart := len(segmentBytes) - int(indexInfo.Size()) - 16
	if footerStart <= 0 {
		t.Fatalf("unexpected segment layout: size=%d index=%d", len(segmentBytes), indexInfo.Size())
	}
	if err := os.WriteFile(segmentPath, segmentBytes[:footerStart], 0o644); err != nil {
		t.Fatalf("truncate segment: %v", err)
	}
	if err := os.Remove(indexPath); err != nil {
		t.Fatalf("remove index: %v", err)
	}

	summary, err := CompactDatabase(dataDir, "plant", CompactionOptions{Expire: true, NowMs: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("compaction: %v", err)
	}
	if summary.RewrittenSegments != 1 || summary.DeletedSegments != 0 ||
		summary.DroppedBlocks != 1 || summary.DroppedPoints != 3 || summary.FreedBytes <= 0 {
		t.Fatalf("summary = %+v", summary)
	}
	if _, err := os.Stat(segmentPath); err != nil {
		t.Fatalf("rewritten segment missing: %v", err)
	}
	if _, err := os.Stat(indexPath); !os.IsNotExist(err) {
		t.Fatalf("unsealed segment index should stay removed (err=%v)", err)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	temp, err := reopened.QueryRange(context.Background(), "plant", "temp.raw",
		types.RangeOptions{Start: base, End: base + 2000})
	if err != nil || len(temp.Points) != 0 {
		t.Fatalf("temp after rewrite = %+v, %v", temp, err)
	}
	keep, err := reopened.QueryRange(context.Background(), "plant", "keep.core",
		types.RangeOptions{Start: base, End: base + 2000})
	if err != nil || len(keep.Points) != 3 {
		t.Fatalf("keep after rewrite = %+v, %v", keep, err)
	}
	for index, point := range keep.Points {
		value, _ := point.Value.AsFloat64()
		if value != float64(index+7) {
			t.Fatalf("keep[%d] = %v, want %d", index, value, index+7)
		}
	}
}

func formatDateLabel(day uint32) string {
	return retention.FormatDateFolderName(day)
}
