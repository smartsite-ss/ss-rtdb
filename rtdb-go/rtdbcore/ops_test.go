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

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func dayTimestampOn(year int, month time.Month, day int, hour int) int64 {
	return time.Date(year, month, day, hour, 0, 0, 0, time.Local).UnixMilli()
}

// writeSegmentedDay commits one block (blockTargetPoints = 4096) on the given day so the day
// directory holds a sealed-capacity segment and an empty WAL.
func writeSegmentedDay(t *testing.T, engine *Engine, database string, metric string, start int64, extra int) {
	t.Helper()
	writeFloatSeries(t, engine, database, metric, start, 4096)
	if extra > 0 {
		writeFloatSeries(t, engine, database, metric, start+4096, extra)
	}
}

func TestRunRetentionDeletesExpiredDays(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.RetentionDays = 30
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	oldFirst := dayTimestampOn(2026, time.November, 1, 8)
	oldSecond := dayTimestampOn(2026, time.November, 2, 8)
	today := dayTimestampOn(2026, time.December, 5, 8)
	writeSegmentedDay(t, engine, "plant", "m", oldFirst, 0)
	writeSegmentedDay(t, engine, "plant", "m", oldSecond, 0)
	writeSegmentedDay(t, engine, "plant", "m", today, 0)

	results, err := engine.RunRetention(context.Background())
	if err != nil {
		t.Fatalf("run retention: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	result := results[0]
	if result.RetentionDays != 30 {
		t.Fatalf("retention days = %d, want 30", result.RetentionDays)
	}
	if len(result.DeletedDateNumbers) != 2 {
		t.Fatalf("deleted = %v, want the two November days", result.DeletedDateNumbers)
	}
	if len(result.SkippedDateNumbers) != 0 || result.DeletedBytes <= 0 {
		t.Fatalf("skipped = %v, deleted bytes = %d", result.SkippedDateNumbers, result.DeletedBytes)
	}

	// The surviving days are today plus nothing older.
	series, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{
		Start: dayTimestampOn(2026, time.November, 1, 0), End: today + 4096,
	})
	if err != nil {
		t.Fatalf("query after sweep: %v", err)
	}
	if len(series.Points) != 4096 {
		t.Fatalf("points after sweep = %d, want only today's 4096", len(series.Points))
	}
}

func TestRunRetentionSkipsDaysWithUnflushedWal(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.RetentionDays = 30
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	oldDay := dayTimestampOn(2026, time.November, 1, 8)
	// Fewer points than one block: the data stays buffered and the day's WAL is non-empty.
	writeFloatSeries(t, engine, "plant", "m", oldDay, 10)

	results, err := engine.RunRetention(context.Background())
	if err != nil {
		t.Fatalf("run retention: %v", err)
	}
	if len(results) != 1 || len(results[0].DeletedDateNumbers) != 0 || len(results[0].SkippedDateNumbers) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if _, err := os.Stat(retention.DayDirectoryPath(dataDir, "plant", formatDateNumberOf(oldDay))); err != nil {
		t.Fatalf("the skipped day directory must survive: %v", err)
	}
}

func TestRunRetentionArchivesBeforeDelete(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.RetentionDays = 30
	options.ArchiveBeforeDelete = true
	engine := openEngine(t, options)

	oldDay := dayTimestampOn(2026, time.November, 1, 8)
	writeSegmentedDay(t, engine, "plant", "m", oldDay, 0)
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened := openEngine(t, options)
	defer func() { _ = reopened.Close(context.Background()) }()
	results, err := reopened.RunRetention(context.Background())
	if err != nil {
		t.Fatalf("run retention: %v", err)
	}
	if len(results) != 1 || len(results[0].Archived) != 1 {
		t.Fatalf("results = %+v", results)
	}
	archive := results[0].Archived[0]
	if _, err := os.Stat(archive.ArchiveFilePath); err != nil {
		t.Fatalf("archive file: %v", err)
	}
	entries, err := retention.ReadTarGzipEntries(archive.ArchiveFilePath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("the archive holds no entries")
	}
	for _, entry := range entries {
		if len(entry.Name) < 9 || entry.Name[8] != '/' {
			t.Fatalf("archive entry name %q is not prefixed with the day folder", entry.Name)
		}
	}
	// Extracting the archive restores the day directory byte-for-byte.
	extracted, err := retention.ExtractTarGzipArchive(retention.ExtractOptions{
		ArchiveFilePath:    archive.ArchiveFilePath,
		TargetDayDirectory: retention.DayDirectoryPath(dataDir, "plant", archive.DateNumber),
	})
	if err != nil {
		t.Fatalf("extract archive: %v", err)
	}
	if extracted.FileCount != len(entries) || extracted.TotalBytes <= 0 {
		t.Fatalf("extract result = %+v", extracted)
	}
}

func TestBackupAndRestoreReplacesWholeDatabase(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()
	base := dayTimestamp(9)
	writeSegmentedDay(t, engine, "plant", "m", base, 4)

	backupDir := filepath.Join(t.TempDir(), "backup")
	result, err := engine.Backup(context.Background(), "plant", backupDir, BackupOptions{})
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if result.Partial {
		t.Fatalf("whole-database backup reported partial = true")
	}
	if result.TotalBytes <= 0 || result.FileCount <= 0 {
		t.Fatalf("backup result = %+v", result)
	}

	// Mutate the live database, then restore it back to the snapshot.
	writeFloatSeries(t, engine, "plant", "m", base+8192, 4)
	before, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: base, End: base + 9000, Exact: true,
	})
	if err != nil || before != 4104 {
		t.Fatalf("count before restore = %d, %v", before, err)
	}

	restore, err := engine.Restore(context.Background(), backupDir, "plant")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restore.Mode != "replace" {
		t.Fatalf("restore mode = %q, want replace", restore.Mode)
	}
	after, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: base, End: base + 9000, Exact: true,
	})
	if err != nil || after != 4100 {
		t.Fatalf("count after restore = %d, %v", after, err)
	}
}

func TestBackupRangeAndMergeRestore(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)

	oldDay := dayTimestampOn(2026, time.November, 1, 8)
	today := dayTimestamp(9)
	writeSegmentedDay(t, engine, "plant", "m", oldDay, 0)
	writeSegmentedDay(t, engine, "plant", "m", today, 0)

	oldDayNumber := formatDateNumberOf(oldDay)
	backupDir := filepath.Join(t.TempDir(), "backup")
	result, err := engine.Backup(context.Background(), "plant", backupDir,
		BackupOptions{StartDay: &oldDayNumber, EndDay: &oldDayNumber})
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if !result.Partial || len(result.Days) != 1 || result.Days[0] != oldDayNumber {
		t.Fatalf("backup result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(result.TargetDirectory, BackupManifestFileName)); err != nil {
		t.Fatalf("range backup manifest: %v", err)
	}

	// Extend the old day on the live database; the merge restore must revert exactly that day.
	writeFloatSeries(t, engine, "plant", "m", oldDay+8192, 8)
	extended, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: oldDay, End: oldDay + 9000, Exact: true,
	})
	if err != nil || extended != 4104 {
		t.Fatalf("count after extension = %d, %v", extended, err)
	}

	restore, err := engine.Restore(context.Background(), backupDir, "plant")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restore.Mode != "merge" || len(restore.Days) != 1 {
		t.Fatalf("restore result = %+v", restore)
	}
	reverted, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: oldDay, End: oldDay + 9000, Exact: true,
	})
	if err != nil || reverted != 4096 {
		t.Fatalf("count after merge = %d, %v", reverted, err)
	}
	kept, err := engine.QueryCount(context.Background(), "plant", "m", types.CountOptions{
		Start: today, End: today + 9000, Exact: true,
	})
	if err != nil || kept != 4096 {
		t.Fatalf("today's points survived = %d, %v", kept, err)
	}
}

func TestBackupValidatesRange(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestampOn(2026, time.December, 5, 8)
	writeFloatSeries(t, engine, "plant", "m", base, 10)

	if _, err := engine.Backup(context.Background(), "missing", filepath.Join(t.TempDir(), "b"), BackupOptions{}); !rtdberrors.IsCode(err, rtdberrors.CodeDatabaseNotFound) {
		t.Fatalf("missing database error = %v", err)
	}
	first := uint32(20261205)
	second := uint32(20261201)
	if _, err := engine.Backup(context.Background(), "plant", filepath.Join(t.TempDir(), "b"),
		BackupOptions{StartDay: &first, EndDay: &second}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("reversed range error = %v", err)
	}
	emptyDay := uint32(20200101)
	emptyEnd := uint32(20200102)
	if _, err := engine.Backup(context.Background(), "plant", filepath.Join(t.TempDir(), "b"),
		BackupOptions{StartDay: &emptyDay, EndDay: &emptyEnd}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidRange) {
		t.Fatalf("empty range error = %v", err)
	}
}

func TestDatabaseStatsAndEngineStats(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	options.RetentionDays = 30
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	// SegmentsBytesToday measures the local current day, so the block must be written to today's date
	// instead of a hardcoded one (which only passed on the day the fixture was written).
	now := time.Now()
	base := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, time.Local).UnixMilli()
	writeSegmentedDay(t, engine, "plant", "m", base, 4)
	writeFloatSeries(t, engine, "plant", "buffered", base, 4)

	stats, err := engine.DatabaseStats(context.Background(), "plant")
	if err != nil {
		t.Fatalf("database stats: %v", err)
	}
	if len(stats.Metrics) != 2 {
		t.Fatalf("metrics = %d, want 2", len(stats.Metrics))
	}
	if stats.Points != 4096 {
		// `points` counts stored block points only; the 4 buffered points are not in a block yet.
		t.Fatalf("points = %d, want 4096", stats.Points)
	}
	if stats.Segments != 1 || stats.Sealed != 0 || stats.Active != 1 {
		// The block landed in the still-unsealed active segment; sealing happens on close or roll.
		t.Fatalf("segments = %+v", stats)
	}
	if stats.EffectiveRetentionDays != 30 || stats.RetentionDays != nil {
		t.Fatalf("retention = %+v", stats)
	}
	if !stats.HasRange || stats.FirstTs != base {
		t.Fatalf("range = %+v", stats)
	}
	for _, metric := range stats.Metrics {
		if metric.Metric == "buffered" && metric.Points != 0 {
			t.Fatalf("buffered-only metric stats = %+v", metric)
		}
	}

	if _, err := engine.QueryRange(context.Background(), "plant", "m", types.RangeOptions{Start: base, End: base + 4099}); err != nil {
		t.Fatalf("warm the query stats: %v", err)
	}
	overview, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("engine stats: %v", err)
	}
	if overview.Databases != 1 || overview.Metrics != 2 {
		t.Fatalf("overview = %+v", overview)
	}
	if overview.Write.AcceptedPoints != 4104 || overview.Query.Count < 1 {
		t.Fatalf("overview = %+v", overview)
	}
	if overview.Memory.SysBytes == 0 || overview.SegmentsBytesToday <= 0 {
		t.Fatalf("overview = %+v", overview)
	}
}

func TestBlockStatsHistogram(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	initial, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("initial stats: %v", err)
	}
	if initial.Blocks.Count != 0 || initial.Blocks.SumPoints != 0 || initial.Blocks.AvgPoints != 0 {
		t.Fatalf("initial blocks = %+v, want zero", initial.Blocks)
	}
	if len(initial.Blocks.Buckets) != len(BlockPointBuckets)+1 {
		t.Fatalf("initial buckets = %v, want length %d", initial.Blocks.Buckets, len(BlockPointBuckets)+1)
	}

	base := dayTimestamp(9)
	writeFloatSeries(t, engine, "plant", "blocks", base, 4096)
	first, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("first stats: %v", err)
	}
	if first.Blocks.Count != 1 || first.Blocks.SumPoints != 4096 || first.Blocks.AvgPoints != 4096 {
		t.Fatalf("first blocks = %+v", first.Blocks)
	}
	wantFirst := []int64{0, 0, 0, 1, 1, 1, 1}
	for index, want := range wantFirst {
		if first.Blocks.Buckets[index] != want {
			t.Fatalf("first buckets = %v, want %v", first.Blocks.Buckets, wantFirst)
		}
	}

	writeFloatSeries(t, engine, "plant", "blocks", base+10_000, 4096)
	second, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("second stats: %v", err)
	}
	if second.Blocks.Count != 2 || second.Blocks.SumPoints != 8192 || second.Blocks.AvgPoints != 4096 {
		t.Fatalf("second blocks = %+v", second.Blocks)
	}
	wantSecond := []int64{0, 0, 0, 2, 2, 2, 2}
	for index, want := range wantSecond {
		if second.Blocks.Buckets[index] != want {
			t.Fatalf("second buckets = %v, want %v", second.Blocks.Buckets, wantSecond)
		}
	}
}

func TestStatsCachesMetricNamesWithoutBuildingBlockMap(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	now := time.Now()
	base := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, time.Local).UnixMilli()
	writeFloatSeries(t, engine, "plant", "m", base, 4096)

	stats, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("first stats: %v", err)
	}
	if stats.Metrics != 1 {
		t.Fatalf("metrics = %d, want 1", stats.Metrics)
	}
	entry := engine.metricSnapshots["plant"]
	if entry == nil || entry.generation != 1 {
		t.Fatalf("metric snapshot = %+v, want generation 1", entry)
	}
	// Stats must not populate the query block map; that cache is only built by queries.
	if len(engine.snapshots) != 0 {
		t.Fatalf("block map cache entries = %d, want 0", len(engine.snapshots))
	}

	// More blocks of the same metric advance committedBlocks but not the metric generation.
	writeFloatSeries(t, engine, "plant", "m", base+4096, 4096)
	stats, err = engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("second stats: %v", err)
	}
	if stats.Metrics != 1 {
		t.Fatalf("metrics after another block = %d, want 1", stats.Metrics)
	}
	if engine.metricSnapshots["plant"] != entry {
		t.Fatalf("metric snapshot was rebuilt after a block commit")
	}
	if !engine.bytesTodayCache.valid {
		t.Fatalf("bytesToday cache should be warm between scrapes")
	}

	// A new metric name must invalidate and rebuild the cached set.
	writeFloatSeries(t, engine, "plant", "other", base, 4)
	stats, err = engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("third stats: %v", err)
	}
	if stats.Metrics != 2 {
		t.Fatalf("metrics after new metric = %d, want 2", stats.Metrics)
	}
	if engine.metricSnapshots["plant"] == entry {
		t.Fatalf("metric snapshot was not rebuilt after a new metric")
	}
}

func TestQualityOverridePerDatabase(t *testing.T) {
	dataDir := t.TempDir()
	if err := retention.WriteQualityStore(dataDir, "strict", "good"); err != nil {
		t.Fatalf("write quality.json: %v", err)
	}
	options := DefaultOptions(dataDir)
	options.QualityOnReject = QualityDrop
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	if _, err := engine.WriteBatch(context.Background(), "strict", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1), Quality: 0x85}},
		{Metric: "m", Point: types.Point{Timestamp: base + 1, Value: types.Float64(2)}},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	overview, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if overview.Write.QualityDropped != 1 {
		t.Fatalf("quality dropped = %d, want 1", overview.Write.QualityDropped)
	}

	// A database without the override keeps the global default (`all`), so the same point is stored.
	if _, err := engine.WriteBatch(context.Background(), "loose", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1), Quality: 0x85}},
	}); err != nil {
		t.Fatalf("write without override: %v", err)
	}
	series, err := engine.QueryRange(context.Background(), "loose", "m", types.RangeOptions{Start: base, End: base})
	if err != nil || len(series.Points) != 1 || series.Points[0].Quality != 0x85 {
		t.Fatalf("unrestricted database series = %+v, %v", series, err)
	}
}

func TestQualityRejectPolicyFailsWholeBatch(t *testing.T) {
	dataDir := t.TempDir()
	if err := retention.WriteQualityStore(dataDir, "strict", "good"); err != nil {
		t.Fatalf("write quality.json: %v", err)
	}
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(9)
	_, err := engine.WriteBatch(context.Background(), "strict", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1), Quality: 0x85}},
	})
	if !rtdberrors.IsCode(err, rtdberrors.CodeQualityRejected) {
		t.Fatalf("error = %v, want E_QUALITY_REJECTED", err)
	}
	series, err := engine.QueryRange(context.Background(), "strict", "m", types.RangeOptions{Start: base, End: base})
	if err != nil || len(series.Points) != 0 {
		t.Fatalf("rejected batch must write nothing: %+v, %v", series, err)
	}
}

// formatDateNumberOf converts a timestamp to its `yyyyMMdd` day number (test helper).
func formatDateNumberOf(timestamp int64) uint32 {
	return format.DateNumberFromTimestamp(timestamp)
}
