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

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/wal"
)

// Engine-level coverage of the second-level derived metadata (`{database}/metrics.json`): metricCount
// fast path / runtime overlay, forced range rebuilds, idempotency and immediate refresh after
// retention and restore. Mirrors `__tests__/database-metrics.test.ts` on the Node side.

func requireDatabaseMetricsRecord(t *testing.T, dataDir, database string) store.DatabaseMetricsFileRecord {
	t.Helper()
	record, ok := store.ReadValidDatabaseMetricsFile(filepath.Join(dataDir, database), database)
	if !ok {
		t.Fatalf("metrics.json for %s is missing or invalid", database)
	}
	return record
}

func requireDatabaseMetricsDays(t *testing.T, record store.DatabaseMetricsFileRecord, expected ...uint32) {
	t.Helper()
	if len(record.Days) != len(expected) {
		t.Fatalf("record days = %v, want %v", record.Days, expected)
	}
	for index := range expected {
		if record.Days[index].Day != expected[index] {
			t.Fatalf("record days = %v, want %v", record.Days, expected)
		}
	}
}

func requireEngineMetricNames(t *testing.T, record store.DatabaseMetricsFileRecord, expected ...string) {
	t.Helper()
	if len(record.Metrics) != len(expected) {
		t.Fatalf("record metrics = %v, want %v", record.Metrics, expected)
	}
	for index := range expected {
		if record.Metrics[index] != expected[index] {
			t.Fatalf("record metrics = %v, want %v", record.Metrics, expected)
		}
	}
}

func requireSidecarNames(t *testing.T, dataDir, database string, day uint32, expected ...string) bool {
	t.Helper()
	snapshot, err := store.LoadDayMetrics(store.DayMetricsLoadOptions{
		DataDir: dataDir, Database: database, DateNumber: day, Persist: false,
	})
	if err != nil {
		t.Fatalf("load day sidecar %d: %v", day, err)
	}
	requireEngineMetricNames(t, store.DatabaseMetricsFileRecord{Metrics: snapshot.Metrics}, expected...)
	return snapshot.Rebuilt
}

func tamperEngineDaySidecar(t *testing.T, dataDir, database string, day uint32, metrics []string, fingerprint string) {
	t.Helper()
	path := filepath.Join(dataDir, database, fmt.Sprintf("%08d", day), format.FormatDayMetricsFileName(day))
	items := ""
	for index, metric := range metrics {
		if index > 0 {
			items += ","
		}
		items += fmt.Sprintf("%q", metric)
	}
	document := fmt.Sprintf(`{"version":%d,"day":%d,"fingerprint":%q,"metrics":[%s]}`,
		store.DayMetricsVersion, day, fingerprint, items)
	if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
		t.Fatalf("tamper day sidecar %d: %v", day, err)
	}
}

func daySidecarFingerprint(t *testing.T, dataDir, database string, day uint32) string {
	t.Helper()
	snapshot, err := store.LoadDayMetrics(store.DayMetricsLoadOptions{
		DataDir: dataDir, Database: database, DateNumber: day, Persist: false,
	})
	if err != nil {
		t.Fatalf("load day sidecar %d: %v", day, err)
	}
	return snapshot.Fingerprint
}

func databaseMetricsBytes(t *testing.T, dataDir, database string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, database, format.DatabaseMetricsFileName))
	if err != nil {
		t.Fatalf("read metrics.json for %s: %v", database, err)
	}
	return string(raw)
}

func TestOpenPreloadsMetricMetadata(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayANumber := format.DateNumberFromTimestamp(dayA)
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{
		metricCountPoint("m.a", dayA),
		metricCountPoint("m.b", dayA+1000),
	})
	if err := os.RemoveAll(filepath.Join(dataDir, "db", fmt.Sprintf("%08d", dayANumber), format.FormatDayMetricsFileName(dayANumber))); err != nil {
		t.Fatalf("remove day sidecar: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dataDir, "db", format.DatabaseMetricsFileName)); err != nil {
		t.Fatalf("remove metrics.json: %v", err)
	}

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	record := requireDatabaseMetricsRecord(t, dataDir, "db")
	requireDatabaseMetricsDays(t, record, dayANumber)
	requireEngineMetricNames(t, record, "m.a", "m.b")
	requireSidecarNames(t, dataDir, "db", dayANumber, "m.a", "m.b")
}

func TestOpenPreloadsWALOnlyDaySidecar(t *testing.T) {
	dataDir := t.TempDir()
	today := time.Now().UnixMilli()
	todayNumber := format.DateNumberFromTimestamp(today)
	log, err := wal.Open(wal.Options{DataDir: dataDir, Database: "db"})
	if err != nil {
		t.Fatalf("open WAL: %v", err)
	}
	if _, err := log.Append([]wal.Point{{MetricName: "wal.today", Timestamp: today, Value: 1.0}}); err != nil {
		_ = log.Close()
		t.Fatalf("append WAL point: %v", err)
	}
	if err := log.Close(); err != nil {
		t.Fatalf("close WAL: %v", err)
	}

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	record := requireDatabaseMetricsRecord(t, dataDir, "db")
	requireDatabaseMetricsDays(t, record, todayNumber)
	requireEngineMetricNames(t, record, "wal.today")
	requireSidecarNames(t, dataDir, "db", todayNumber, "wal.today")
}

func TestDatabaseMetricsFileCreatedByMetricCountAndPersistsToday(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayB := dayA + 24*time.Hour.Milliseconds()
	dayANumber := format.DateNumberFromTimestamp(dayA)
	dayBNumber := format.DateNumberFromTimestamp(dayB)
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{
		metricCountPoint("m.a", dayA),
		metricCountPoint("m.b", dayA+1000),
		metricCountPoint("m.b", dayB),
		metricCountPoint("m.c", dayB+1000),
	})

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 3 {
		t.Fatalf("metric count = %d, err = %v, want 3", count, err)
	}
	record := requireDatabaseMetricsRecord(t, dataDir, "db")
	requireDatabaseMetricsDays(t, record, dayANumber, dayBNumber)
	requireEngineMetricNames(t, record, "m.a", "m.b", "m.c")
	requireSidecarNames(t, dataDir, "db", dayANumber, "m.a", "m.b")
	requireSidecarNames(t, dataDir, "db", dayBNumber, "m.b", "m.c")

	todayTimestamp := time.Now().UnixMilli()
	today := format.DateNumberFromTimestamp(todayTimestamp)
	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.today", todayTimestamp)}); err != nil {
		t.Fatalf("write today: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 4 {
		t.Fatalf("metric count after today's write = %d, err = %v, want 4", count, err)
	}
	afterToday := requireDatabaseMetricsRecord(t, dataDir, "db")
	requireDatabaseMetricsDays(t, afterToday, dayANumber, dayBNumber, today)
	requireEngineMetricNames(t, afterToday, "m.a", "m.b", "m.c", "m.today")
	requireSidecarNames(t, dataDir, "db", today, "m.today")
}

func TestMetricCountRefreshesOnNewKeyAndRepairsOnForcedRebuild(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayANumber := format.DateNumberFromTimestamp(dayA)
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{
		metricCountPoint("m.a", dayA),
		metricCountPoint("m.b", dayA+1000),
	})

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count = %d, err = %v, want 2", count, err)
	}
	fingerprint := daySidecarFingerprint(t, dataDir, "db", dayANumber)
	tamperEngineDaySidecar(t, dataDir, "db", dayANumber, []string{"ghost.metric"}, fingerprint)

	// A new key triggers one refresh: the tampered sidecar is still trusted (its fingerprint matches), and the
	// buffered key is persisted into today's sidecar immediately.
	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.today", time.Now().UnixMilli())}); err != nil {
		t.Fatalf("write today: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count after a new key = %d, err = %v, want 2 (ghost + m.today)", count, err)
	}
	requireEngineMetricNames(t, requireDatabaseMetricsRecord(t, dataDir, "db"), "ghost.metric", "m.today")

	// A forced range rebuild ignores the tampered sidecar and repairs both files.
	rangeResult, err := engine.RebuildMetricMetadata(ctx, "db", rtdbcoreRebuildOptions(dayANumber, dayANumber))
	if err != nil {
		t.Fatalf("range rebuild: %v", err)
	}
	if rangeResult.Database != "db" || rangeResult.StartDay == nil || *rangeResult.StartDay != dayANumber ||
		rangeResult.EndDay == nil || *rangeResult.EndDay != dayANumber {
		t.Fatalf("range result = %+v", rangeResult)
	}
	foundDayAInRange := false
	for _, day := range rangeResult.RebuiltDays {
		if day == dayANumber {
			foundDayAInRange = true
		}
	}
	if !foundDayAInRange || rangeResult.MetricCount != 3 {
		t.Fatalf("range result = %+v, want day A rebuilt and count 3", rangeResult)
	}
	if rebuilt := requireSidecarNames(t, dataDir, "db", dayANumber, "m.a", "m.b"); rebuilt {
		t.Fatal("repaired day sidecar still needs a rebuild")
	}
	requireEngineMetricNames(t, requireDatabaseMetricsRecord(t, dataDir, "db"), "m.a", "m.b", "m.today")

	fullResult, err := engine.RebuildMetricMetadata(ctx, "db", MetricMetadataRebuildOptions{})
	if err != nil {
		t.Fatalf("full rebuild: %v", err)
	}
	if fullResult.StartDay != nil || fullResult.EndDay != nil {
		t.Fatalf("full rebuild bounds = %v / %v", fullResult.StartDay, fullResult.EndDay)
	}
	foundDayA := false
	for _, day := range fullResult.RebuiltDays {
		if day == dayANumber {
			foundDayA = true
		}
	}
	if !foundDayA || fullResult.MetricCount != 3 {
		t.Fatalf("full rebuild result = %+v", fullResult)
	}
}

func TestMetricCountFallsBackWhenDatabaseMetricsAreStale(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayB := dayA + 24*time.Hour.Milliseconds()
	dayANumber := format.DateNumberFromTimestamp(dayA)
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{
		metricCountPoint("m.a", dayA),
		metricCountPoint("m.b", dayB),
	})

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count = %d, err = %v, want 2", count, err)
	}

	// Removing a day directory makes the persisted day list stale; the next count cascades a refresh.
	if err := os.RemoveAll(filepath.Join(dataDir, "db", fmt.Sprintf("%08d", format.DateNumberFromTimestamp(dayB)))); err != nil {
		t.Fatalf("remove day B: %v", err)
	}
	today := time.Now().UnixMilli()
	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.today", today)}); err != nil {
		t.Fatalf("write today: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count after day removal = %d, err = %v, want 2 (m.a + m.today)", count, err)
	}
	record := requireDatabaseMetricsRecord(t, dataDir, "db")
	requireDatabaseMetricsDays(t, record, dayANumber, format.DateNumberFromTimestamp(today))
	requireEngineMetricNames(t, record, "m.a", "m.today")
}

func TestRebuildMetricMetadataRangeFallbackAndIdempotency(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayB := dayA + 24*time.Hour.Milliseconds()
	dayC := dayA + 48*time.Hour.Milliseconds()
	dayANumber := format.DateNumberFromTimestamp(dayA)
	dayBNumber := format.DateNumberFromTimestamp(dayB)
	dayCNumber := format.DateNumberFromTimestamp(dayC)
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{
		metricCountPoint("mex.a", dayA),
		metricCountPoint("mex.b", dayB),
		metricCountPoint("mex.c", dayC),
	})

	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 3 {
		t.Fatalf("metric count = %d, err = %v, want 3", count, err)
	}
	fingerprintA := daySidecarFingerprint(t, dataDir, "db", dayANumber)
	fingerprintB := daySidecarFingerprint(t, dataDir, "db", dayBNumber)
	fingerprintC := daySidecarFingerprint(t, dataDir, "db", dayCNumber)

	// Manual inconsistency: a valid-looking database record built from a tampered day B sidecar.
	tamperEngineDaySidecar(t, dataDir, "db", dayBNumber, []string{"bogus.metric"}, fingerprintB)
	tampered := store.BuildDatabaseMetricsRecord("db", []store.DatabaseMetricsDaySnapshot{
		{Day: dayANumber, Fingerprint: fingerprintA, Metrics: []string{"mex.a"}},
		{Day: dayBNumber, Fingerprint: fingerprintB, Metrics: []string{"bogus.metric"}},
		{Day: dayCNumber, Fingerprint: fingerprintC, Metrics: []string{"mex.c"}},
	}, nil, nil)
	if err := os.WriteFile(filepath.Join(dataDir, "db", format.DatabaseMetricsFileName),
		store.EncodeDatabaseMetricsFile(tampered), 0o644); err != nil {
		t.Fatalf("write tampered metrics.json: %v", err)
	}

	rangeB, err := engine.RebuildMetricMetadata(ctx, "db", rtdbcoreRebuildOptions(dayBNumber, dayBNumber))
	if err != nil {
		t.Fatalf("range rebuild B: %v", err)
	}
	if len(rangeB.RebuiltDays) != 1 || rangeB.RebuiltDays[0] != dayBNumber || rangeB.MetricCount != 3 {
		t.Fatalf("range B result = %+v, want rebuilt [day B] and count 3", rangeB)
	}
	if rebuilt := requireSidecarNames(t, dataDir, "db", dayBNumber, "mex.b"); rebuilt {
		t.Fatal("day B sidecar still needs a rebuild after the forced pass")
	}
	requireEngineMetricNames(t, requireDatabaseMetricsRecord(t, dataDir, "db"), "mex.a", "mex.b", "mex.c")

	// An out-of-range invalid sidecar is rebuilt as a fallback and reported in rebuiltDays.
	corruptSidecarPath := filepath.Join(dataDir, "db", fmt.Sprintf("%08d", dayCNumber), format.FormatDayMetricsFileName(dayCNumber))
	if err := os.WriteFile(corruptSidecarPath, []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("corrupt day C sidecar: %v", err)
	}
	rangeA, err := engine.RebuildMetricMetadata(ctx, "db", rtdbcoreRebuildOptions(dayANumber, dayANumber))
	if err != nil {
		t.Fatalf("range rebuild A: %v", err)
	}
	if len(rangeA.RebuiltDays) != 2 || rangeA.RebuiltDays[0] != dayANumber || rangeA.RebuiltDays[1] != dayCNumber {
		t.Fatalf("range A rebuilt days = %v, want [day A day C]", rangeA.RebuiltDays)
	}
	if rebuilt := requireSidecarNames(t, dataDir, "db", dayCNumber, "mex.c"); rebuilt {
		t.Fatal("out-of-range day C sidecar was not repaired")
	}

	// A range without existing days rebuilds nothing and leaves the record byte-identical.
	before := databaseMetricsBytes(t, dataDir, "db")
	emptyRange, err := engine.RebuildMetricMetadata(ctx, "db", rtdbcoreRebuildOptions(20200101, 20200102))
	if err != nil {
		t.Fatalf("empty range rebuild: %v", err)
	}
	if len(emptyRange.RebuiltDays) != 0 || emptyRange.MetricCount != 3 {
		t.Fatalf("empty range result = %+v", emptyRange)
	}
	if databaseMetricsBytes(t, dataDir, "db") != before {
		t.Fatal("empty range rebuild changed metrics.json")
	}

	// A full rebuild forces all days; repeating it leaves the file byte-identical.
	firstFull, err := engine.RebuildMetricMetadata(ctx, "db", MetricMetadataRebuildOptions{})
	if err != nil {
		t.Fatalf("full rebuild: %v", err)
	}
	if len(firstFull.RebuiltDays) != 3 || firstFull.RebuiltDays[0] != dayANumber ||
		firstFull.RebuiltDays[1] != dayBNumber || firstFull.RebuiltDays[2] != dayCNumber ||
		firstFull.MetricCount != 3 {
		t.Fatalf("full rebuild result = %+v", firstFull)
	}
	afterFull := databaseMetricsBytes(t, dataDir, "db")
	infoBefore, err := os.Stat(filepath.Join(dataDir, "db", format.DatabaseMetricsFileName))
	if err != nil {
		t.Fatalf("stat metrics.json: %v", err)
	}
	secondFull, err := engine.RebuildMetricMetadata(ctx, "db", MetricMetadataRebuildOptions{})
	if err != nil {
		t.Fatalf("second full rebuild: %v", err)
	}
	if secondFull.MetricCount != firstFull.MetricCount || len(secondFull.RebuiltDays) != len(firstFull.RebuiltDays) {
		t.Fatalf("second full rebuild = %+v, first = %+v", secondFull, firstFull)
	}
	if databaseMetricsBytes(t, dataDir, "db") != afterFull {
		t.Fatal("repeating a full rebuild changed metrics.json")
	}
	infoAfter, err := os.Stat(filepath.Join(dataDir, "db", format.DatabaseMetricsFileName))
	if err != nil || !infoBefore.ModTime().Equal(infoAfter.ModTime()) {
		t.Fatalf("idempotent rebuild rewrote metrics.json: %v", err)
	}
}

func TestRebuildMetricMetadataRejectsInvalidDays(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	writeClosedDayMetrics(t, dataDir, "db", []types.WritePoint{metricCountPoint("m.a", dayA)})
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()

	invalidDay := uint32(20260230)
	invalidEnd := uint32(20261301)
	start := uint32(20200112)
	end := uint32(20200110)
	cases := []struct {
		label   string
		options MetricMetadataRebuildOptions
	}{
		{"invalid start", MetricMetadataRebuildOptions{StartDay: &invalidDay}},
		{"invalid end", MetricMetadataRebuildOptions{EndDay: &invalidEnd}},
		{"inverted range", MetricMetadataRebuildOptions{StartDay: &start, EndDay: &end}},
	}
	for _, testCase := range cases {
		_, err := engine.RebuildMetricMetadata(ctx, "db", testCase.options)
		code, ok := rtdberrors.CodeOf(err)
		if !ok || code != rtdberrors.CodeInvalidRange {
			t.Fatalf("%s: error = %v, want %s", testCase.label, err, rtdberrors.CodeInvalidRange)
		}
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 1 {
		t.Fatalf("metric count after rejected rebuilds = %d, err = %v", count, err)
	}
}

func TestDatabaseMetricsRefreshOnRetentionAndRestore(t *testing.T) {
	now := time.Now()
	expired := time.Date(now.Year(), now.Month(), now.Day()-30, 10, 0, 0, 0, time.Local).UnixMilli()
	kept := time.Date(now.Year(), now.Month(), now.Day()-1, 10, 0, 0, 0, time.Local).UnixMilli()
	expiredNumber := format.DateNumberFromTimestamp(expired)
	keptNumber := format.DateNumberFromTimestamp(kept)

	retentionDir := t.TempDir()
	writeClosedDayMetrics(t, retentionDir, "db", []types.WritePoint{
		metricCountPoint("old.only", expired),
		metricCountPoint("recent.metric", kept),
	})
	options := DefaultOptions(retentionDir)
	options.RetentionDays = 7
	retentionEngine := openEngine(t, options)
	func() {
		defer func() { _ = retentionEngine.Close(context.Background()) }()
		ctx := context.Background()
		if count, err := retentionEngine.MetricCount(ctx, "db"); err != nil || count != 2 {
			t.Fatalf("retention metric count before = %d, err = %v", count, err)
		}
		requireDatabaseMetricsDays(t, requireDatabaseMetricsRecord(t, retentionDir, "db"), expiredNumber, keptNumber)
		results, err := retentionEngine.RunRetention(ctx)
		if err != nil {
			t.Fatalf("run retention: %v", err)
		}
		if len(results) != 1 || len(results[0].DeletedDateNumbers) != 1 || results[0].DeletedDateNumbers[0] != expiredNumber {
			t.Fatalf("retention results = %+v", results)
		}
		record := requireDatabaseMetricsRecord(t, retentionDir, "db")
		requireDatabaseMetricsDays(t, record, keptNumber)
		requireEngineMetricNames(t, record, "recent.metric")
	}()

	sourceDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayANumber := format.DateNumberFromTimestamp(dayA)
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
		t.Fatalf("target metric count before restore = %d, err = %v", count, err)
	}
	requireEngineMetricNames(t, requireDatabaseMetricsRecord(t, targetDir, "db"), "before.metric")
	if _, err := target.Restore(ctx, backupRoot, "db"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	record := requireDatabaseMetricsRecord(t, targetDir, "db")
	requireDatabaseMetricsDays(t, record, dayANumber)
	requireEngineMetricNames(t, record, "restored.a", "restored.b")
	if count, err := target.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("target metric count after restore = %d, err = %v", count, err)
	}
}

// rtdbcoreRebuildOptions builds inclusive bounds for the engine API.
func rtdbcoreRebuildOptions(startDay, endDay uint32) MetricMetadataRebuildOptions {
	return MetricMetadataRebuildOptions{StartDay: &startDay, EndDay: &endDay}
}

func TestMetricMetadataBodyChangesOnlyForNewKeys(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	ctx := context.Background()
	timestamp := time.Now().UnixMilli()
	day := format.DateNumberFromTimestamp(timestamp)

	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.one", timestamp)}); err != nil {
		t.Fatalf("write m.one: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 1 {
		t.Fatalf("metric count = %d, err = %v, want 1", count, err)
	}
	sidecar := filepath.Join(dataDir, "db", fmt.Sprintf("%08d", day), format.FormatDayMetricsFileName(day))
	before, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("read today's sidecar: %v", err)
	}

	// More values / timestamps of a known key must not change the metadata body.
	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{
		metricCountPoint("m.one", timestamp+1), metricCountPoint("m.one", timestamp+2),
	}); err != nil {
		t.Fatalf("write known key: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 1 {
		t.Fatalf("metric count after known-key writes = %d, err = %v, want 1", count, err)
	}
	after, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("read sidecar again: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("sidecar changed without a new key: %q -> %q", before, after)
	}

	// The first write of a new key persists it into the same sidecar immediately.
	if _, err := engine.WriteBatch(ctx, "db", []types.WritePoint{metricCountPoint("m.two", timestamp+3)}); err != nil {
		t.Fatalf("write m.two: %v", err)
	}
	if count, err := engine.MetricCount(ctx, "db"); err != nil || count != 2 {
		t.Fatalf("metric count after a new key = %d, err = %v, want 2", count, err)
	}
	requireSidecarNames(t, dataDir, "db", day, "m.one", "m.two")
}

func TestListAndUpdateMetricMetadata(t *testing.T) {
	dataDir := t.TempDir()
	ctx := context.Background()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(ctx) }()

	timestamp := time.Date(2026, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	if _, err := engine.WriteBatch(ctx, "alpha", []types.WritePoint{
		metricCountPoint("m.a", timestamp), metricCountPoint("m.a", timestamp+1000),
	}); err != nil {
		t.Fatalf("write batch: %v", err)
	}

	initial, err := engine.ListMetricMetadata(ctx, "alpha")
	if err != nil {
		t.Fatalf("list metadata: %v", err)
	}
	if len(initial) != 1 || initial[0].Name != "m.a" || initial[0].ValueType != int(types.TypeFloat64) ||
		initial[0].Label != "" || initial[0].Unit != "" || len(initial[0].Tags) != 0 {
		t.Fatalf("initial metadata = %+v", initial)
	}
	if _, err := engine.UpdateMetricMetadata(ctx, "alpha", []store.DatabaseMetricInfo{
		{Name: "missing", Label: "x"},
	}); err == nil {
		t.Fatal("updating an unknown metric must fail")
	}
	updated, err := engine.UpdateMetricMetadata(ctx, "alpha", []store.DatabaseMetricInfo{
		{Name: "m.a", Label: "Active power", Unit: "kW", Tags: map[string]string{"zone": "A", "site": "plant"}},
	})
	if err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	if len(updated) != 1 || updated[0].ValueType != int(types.TypeFloat64) ||
		updated[0].Label != "Active power" || updated[0].Unit != "kW" ||
		updated[0].Tags["site"] != "plant" || updated[0].Tags["zone"] != "A" {
		t.Fatalf("updated metadata = %+v", updated)
	}

	// Reopen to prove metrics.json, not process memory, is the source of display data.
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close engine: %v", err)
	}
	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(ctx) }()
	restored, err := reopened.ListMetricMetadata(ctx, "alpha")
	if err != nil {
		t.Fatalf("list metadata after reopen: %v", err)
	}
	if len(restored) != 1 || restored[0].Label != "Active power" || restored[0].Unit != "kW" ||
		restored[0].Tags["site"] != "plant" {
		t.Fatalf("restored metadata = %+v", restored)
	}
}

func TestWritePointNameFillsLabel(t *testing.T) {
	dataDir := t.TempDir()
	ctx := context.Background()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(ctx) }()

	timestamp := time.Date(2026, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	first := metricCountPoint("dev.tag", timestamp)
	first.Name = "Device A.Power"
	second := metricCountPoint("dev.tag", timestamp+1)
	second.Name = "Ignored second name"
	op := metricCountPoint("dev.op", timestamp)
	op.Name = "Operator Label"
	if _, err := engine.WriteBatch(ctx, "alpha", []types.WritePoint{first, second, op}); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if _, err := engine.UpdateMetricMetadata(ctx, "alpha", []store.DatabaseMetricInfo{
		{Name: "dev.op", Label: "Manual Name"},
	}); err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	renamed := metricCountPoint("dev.tag", timestamp+2)
	renamed.Name = "Renamed Device.Power"
	if _, err := engine.WriteBatch(ctx, "alpha", []types.WritePoint{renamed}); err != nil {
		t.Fatalf("second write batch: %v", err)
	}

	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close engine: %v", err)
	}
	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(ctx) }()
	metadata, err := reopened.ListMetricMetadata(ctx, "alpha")
	if err != nil {
		t.Fatalf("list metadata: %v", err)
	}
	byName := make(map[string]string, len(metadata))
	for _, entry := range metadata {
		byName[entry.Name] = entry.Label
	}
	if byName["dev.tag"] != "Device A.Power" {
		t.Fatalf("dev.tag label = %q, want %q", byName["dev.tag"], "Device A.Power")
	}
	if byName["dev.op"] != "Manual Name" {
		t.Fatalf("dev.op label = %q, want %q", byName["dev.op"], "Manual Name")
	}
}
