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
	"strings"
	"testing"
	"time"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/wal"
)

func dayTimestamp(hour int) int64 {
	return time.Date(2026, 12, 5, hour, 0, 0, 0, time.Local).UnixMilli()
}

func openEngine(t *testing.T, options Options) *Engine {
	t.Helper()
	engine, err := Open(context.Background(), options)
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	return engine
}

// readDatabasePoints decodes every sealed segment of a database in write order.
func readDatabasePoints(t *testing.T, dataDir string, database string) []types.Point {
	t.Helper()
	databaseDirectory := filepath.Join(dataDir, database)
	dayEntries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		t.Fatalf("read database directory: %v", err)
	}
	points := make([]types.Point, 0, 16)
	for _, dayEntry := range dayEntries {
		if !dayEntry.IsDir() {
			continue
		}
		dayDirectory := filepath.Join(databaseDirectory, dayEntry.Name())
		segmentEntries, err := os.ReadDir(dayDirectory)
		if err != nil {
			t.Fatalf("read day directory: %v", err)
		}
		for _, segmentEntry := range segmentEntries {
			if filepath.Ext(segmentEntry.Name()) != ".seg" {
				continue
			}
			segmentPath := filepath.Join(dayDirectory, segmentEntry.Name())
			indexPath := segmentPath[:len(segmentPath)-len(".seg")] + ".idx"
			segmentBytes, err := os.ReadFile(segmentPath)
			if err != nil {
				t.Fatalf("read segment: %v", err)
			}
			indexBytes, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatalf("read index: %v", err)
			}
			segment, err := format.ParseSegment(segmentBytes, indexBytes)
			if err != nil {
				t.Fatalf("parse segment %s: %v", segmentPath, err)
			}
			for _, header := range segment.Blocks {
				timestamps, values, qualities, err := format.DecodeBlock(segmentBytes, &header)
				if err != nil {
					t.Fatalf("decode block: %v", err)
				}
				for index := range timestamps {
					point := types.Point{Timestamp: timestamps[index]}
					switch values.Type {
					case 1:
						point.Value = types.Float64(values.F64[index])
					case 2:
						point.Value = types.Int64(values.I64[index])
					case 3:
						point.Value = types.Bool(values.Bool[index])
					default:
						point.Value = types.Text(values.Str[index])
					}
					if qualities != nil {
						point.Quality = qualities[index]
					}
					points = append(points, point)
				}
			}
		}
	}
	return points
}

// readDatabaseIndexEntries returns the index entries of every sealed segment of a database.
func readDatabaseIndexEntries(t *testing.T, dataDir string, database string) []format.IndexEntry {
	t.Helper()
	databaseDirectory := filepath.Join(dataDir, database)
	dayEntries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		t.Fatalf("read database directory: %v", err)
	}
	entries := make([]format.IndexEntry, 0, 16)
	for _, dayEntry := range dayEntries {
		if !dayEntry.IsDir() {
			continue
		}
		dayDirectory := filepath.Join(databaseDirectory, dayEntry.Name())
		segmentEntries, err := os.ReadDir(dayDirectory)
		if err != nil {
			t.Fatalf("read day directory: %v", err)
		}
		for _, segmentEntry := range segmentEntries {
			if filepath.Ext(segmentEntry.Name()) != ".seg" {
				continue
			}
			segmentPath := filepath.Join(dayDirectory, segmentEntry.Name())
			indexPath := segmentPath[:len(segmentPath)-len(".seg")] + ".idx"
			segmentBytes, err := os.ReadFile(segmentPath)
			if err != nil {
				t.Fatalf("read segment: %v", err)
			}
			indexBytes, err := os.ReadFile(indexPath)
			if err != nil {
				t.Fatalf("read index: %v", err)
			}
			segment, err := format.ParseSegment(segmentBytes, indexBytes)
			if err != nil {
				t.Fatalf("parse segment %s: %v", segmentPath, err)
			}
			entries = append(entries, segment.Entries...)
		}
	}
	return entries
}

func TestEngineWriteListAndClose(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()

	base := dayTimestamp(10)
	result, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "station01.kwh", Point: types.Point{Timestamp: base, Value: types.Float64(1.5)}},
		{Metric: "station01.kwh", Point: types.Point{Timestamp: base + 1000, Value: types.Float64(2.5)}},
		{Metric: "station01.status", Point: types.Point{Timestamp: base, Value: types.Text("on")}},
	})
	if err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if result.Accepted != 3 {
		t.Fatalf("accepted = %d, want 3", result.Accepted)
	}

	databases, err := engine.ListDatabases(context.Background())
	if err != nil || len(databases) != 1 || databases[0] != "plant" {
		t.Fatalf("list databases = %v, %v", databases, err)
	}
	metrics, err := engine.ListMetrics(context.Background(), "plant")
	if err != nil {
		t.Fatalf("list metrics: %v", err)
	}
	if len(metrics) != 2 {
		t.Fatalf("metrics = %+v, want 2", metrics)
	}
	if metrics[0].Metric != "station01.kwh" || metrics[0].ValueType != types.TypeFloat64 ||
		metrics[0].FirstTs != base || metrics[0].LastTs != base+1000 {
		t.Fatalf("metric summary = %+v", metrics[0])
	}
	if ok, err := engine.HasMetric(context.Background(), "plant", "station01.kwh"); err != nil || !ok {
		t.Fatalf("has metric = %v, %v", ok, err)
	}
	if ok, _ := engine.HasMetric(context.Background(), "plant", "missing"); ok {
		t.Fatal("has metric reported a metric that was never written")
	}

	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close engine: %v", err)
	}
	points := readDatabasePoints(t, dataDir, "plant")
	if len(points) != 3 {
		t.Fatalf("persisted %d points, want 3", len(points))
	}
	walPath := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", format.DateNumberFromTimestamp(base)), fmt.Sprintf("%08d.wal", format.DateNumberFromTimestamp(base)))
	if info, err := os.Stat(walPath); err == nil && info.Size() != 0 {
		t.Fatalf("WAL not truncated after close: %d bytes", info.Size())
	}
}

func TestEngineSecondOpenIsRejected(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()

	_, err := Open(context.Background(), DefaultOptions(dataDir))
	if !rtdberrors.IsCode(err, rtdberrors.CodeDatabaseLocked) {
		t.Fatalf("second open error = %v, want E_DB_LOCKED", err)
	}
}

func TestEngineRejectsInvalidBatches(t *testing.T) {
	engine := openEngine(t, DefaultOptions(t.TempDir()))
	defer func() { _ = engine.Close(context.Background()) }()
	base := dayTimestamp(9)

	cases := []struct {
		name   string
		points []types.WritePoint
		code   rtdberrors.Code
	}{
		{
			name:   "empty metric name",
			points: []types.WritePoint{{Metric: "", Point: types.Point{Timestamp: base, Value: types.Float64(1)}}},
			code:   rtdberrors.CodeBadMetricName,
		},
		{
			name:   "newline in metric name",
			points: []types.WritePoint{{Metric: "a\nb", Point: types.Point{Timestamp: base, Value: types.Float64(1)}}},
			code:   rtdberrors.CodeBadMetricName,
		},
		{
			name:   "metric name too long",
			points: []types.WritePoint{{Metric: strings.Repeat("a", types.MetricNameMaxBytes+1), Point: types.Point{Timestamp: base, Value: types.Float64(1)}}},
			code:   rtdberrors.CodeBadMetricName,
		},
		{
			name:   "i64 out of the safe range",
			points: []types.WritePoint{{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Int64(types.Int64MaxSafeInteger + 1)}}},
			code:   rtdberrors.CodeInvalidPoint,
		},
		{
			name:   "string value too long",
			points: []types.WritePoint{{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Text(strings.Repeat("a", types.StringValueMaxBytes+1))}}},
			code:   rtdberrors.CodeInvalidPoint,
		},
		{
			name:   "invalid value",
			points: []types.WritePoint{{Metric: "m", Point: types.Point{Timestamp: base}}},
			code:   rtdberrors.CodeInvalidPoint,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := engine.WriteBatch(context.Background(), "plant", testCase.points)
			if !rtdberrors.IsCode(err, testCase.code) {
				t.Fatalf("error = %v, want %s", err, testCase.code)
			}
		})
	}
}

func TestEngineTypeLockAndInBatchConsistency(t *testing.T) {
	engine := openEngine(t, DefaultOptions(t.TempDir()))
	defer func() { _ = engine.Close(context.Background()) }()
	base := dayTimestamp(8)

	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
	}); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base + 1, Value: types.Text("x")}},
	}); !rtdberrors.IsCode(err, rtdberrors.CodeTypeMismatch) {
		t.Fatalf("mismatched type error = %v, want E_TYPE_MISMATCH", err)
	}
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "mixed", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
		{Metric: "mixed", Point: types.Point{Timestamp: base + 1, Value: types.Bool(true)}},
	}); !rtdberrors.IsCode(err, rtdberrors.CodeTypeMismatch) {
		t.Fatalf("in-batch mismatch error = %v, want E_TYPE_MISMATCH", err)
	}
}

func TestEngineDeduplicatesIdenticalPoints(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	base := dayTimestamp(7)
	result, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(2)}},
		{Metric: "m", Point: types.Point{Timestamp: base + 1, Value: types.Float64(3)}},
	})
	if err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if result.Accepted != 2 {
		t.Fatalf("accepted = %d, want 2", result.Accepted)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	points := readDatabasePoints(t, dataDir, "plant")
	if len(points) != 2 {
		t.Fatalf("persisted %d points, want 2 (duplicates dropped)", len(points))
	}
	if value, _ := points[0].Value.AsFloat64(); value != 1 {
		t.Fatalf("first occurrence not kept: %+v", points[0])
	}
}

func TestEngineQualityPolicyRejectsAndDrops(t *testing.T) {
	base := dayTimestamp(6)
	const badQuality = 0x82 // Bad · CommFailure

	rejectOptions := DefaultOptions(t.TempDir())
	rejectOptions.QualityStore = QualityStoreGood
	rejectEngine := openEngine(t, rejectOptions)
	if _, err := rejectEngine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1), Quality: badQuality}},
	}); !rtdberrors.IsCode(err, rtdberrors.CodeQualityRejected) {
		t.Fatalf("quality reject error = %v, want E_QUALITY_REJECTED", err)
	}
	if err := rejectEngine.Close(context.Background()); err != nil {
		t.Fatalf("close reject engine: %v", err)
	}

	dataDir := t.TempDir()
	dropOptions := DefaultOptions(dataDir)
	dropOptions.QualityStore = QualityStoreGood
	dropOptions.QualityOnReject = QualityDrop
	dropEngine := openEngine(t, dropOptions)
	result, err := dropEngine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: base, Value: types.Float64(1), Quality: badQuality}},
		{Metric: "m", Point: types.Point{Timestamp: base + 1, Value: types.Float64(2)}},
	})
	if err != nil {
		t.Fatalf("drop write: %v", err)
	}
	if result.Accepted != 1 {
		t.Fatalf("accepted = %d, want 1 (bad quality dropped)", result.Accepted)
	}
	if err := dropEngine.Close(context.Background()); err != nil {
		t.Fatalf("close drop engine: %v", err)
	}
	if points := readDatabasePoints(t, dataDir, "plant"); len(points) != 1 {
		t.Fatalf("persisted %d points, want 1", len(points))
	}
}

func TestEngineBackpressure(t *testing.T) {
	options := DefaultOptions(t.TempDir())
	options.MaxPendingPoints = 100_000 // the clamp floor
	engine := openEngine(t, options)
	defer func() { _ = engine.Close(context.Background()) }()
	base := dayTimestamp(5)
	points := make([]types.WritePoint, 100_001)
	for index := range points {
		points[index] = types.WritePoint{Metric: "m", Point: types.Point{Timestamp: base + int64(index), Value: types.Float64(1)}}
	}
	if _, err := engine.WriteBatch(context.Background(), "plant", points); !rtdberrors.IsCode(err, rtdberrors.CodeRateLimited) {
		t.Fatalf("backpressure error = %v, want E_RATE_LIMITED", err)
	}
}

func TestEngineSplitsBlocksAtTargetPoints(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.BlockTargetPoints = 4096
	engine := openEngine(t, options)
	base := dayTimestamp(4)
	points := make([]types.WritePoint, 5000)
	for index := range points {
		points[index] = types.WritePoint{Metric: "m", Point: types.Point{Timestamp: base + int64(index), Value: types.Float64(float64(index))}}
	}
	if _, err := engine.WriteBatch(context.Background(), "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if persisted := readDatabasePoints(t, dataDir, "plant"); len(persisted) != 5000 {
		t.Fatalf("persisted %d points, want 5000", len(persisted))
	}
}

func TestEngineSplitsBlocksByDataDay(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	first := time.Date(2026, 12, 5, 23, 0, 0, 0, time.Local).UnixMilli()
	second := time.Date(2026, 12, 6, 1, 0, 0, 0, time.Local).UnixMilli()
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: first, Value: types.Float64(1)}},
		{Metric: "m", Point: types.Point{Timestamp: second, Value: types.Float64(2)}},
	}); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	for _, timestamp := range []int64{first, second} {
		day := format.DateNumberFromTimestamp(timestamp)
		indexPath := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", day), fmt.Sprintf("%08d-001.idx", day))
		if _, err := os.Stat(indexPath); err != nil {
			t.Fatalf("day %08d has no sealed segment: %v", day, err)
		}
	}
	if points := readDatabasePoints(t, dataDir, "plant"); len(points) != 2 {
		t.Fatalf("persisted %d points, want 2", len(points))
	}
}

// TestEngineReplaysWalAfterRestart writes a WAL without touching segments, then opens an engine and
// expects the entries to be buffered, visible in the metric summaries and persisted on close.
func TestEngineReplaysWalAfterRestart(t *testing.T) {
	dataDir := t.TempDir()
	base := dayTimestamp(3)
	log, err := wal.Open(wal.Options{DataDir: dataDir, Database: "plant"})
	if err != nil {
		t.Fatalf("open wal: %v", err)
	}
	if _, err := log.Append([]wal.Point{
		{MetricName: "replayed", Timestamp: base, Value: float64(1.5)},
		{MetricName: "replayed", Timestamp: base + 1, Value: float64(2.5)},
		{MetricName: "replayed_count", Timestamp: base + 2, Value: int64(7)},
	}); err != nil {
		t.Fatalf("append wal: %v", err)
	}
	if err := log.Close(); err != nil {
		t.Fatalf("close wal: %v", err)
	}

	engine := openEngine(t, DefaultOptions(dataDir))
	metrics, err := engine.ListMetrics(context.Background(), "plant")
	if err != nil {
		t.Fatalf("list metrics: %v", err)
	}
	if len(metrics) != 2 || metrics[0].Metric != "replayed" || metrics[0].FirstTs != base {
		t.Fatalf("replayed summaries = %+v", metrics)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close engine: %v", err)
	}
	points := readDatabasePoints(t, dataDir, "plant")
	if len(points) != 3 {
		t.Fatalf("persisted %d replayed points, want 3", len(points))
	}
	foundInt64 := false
	for _, point := range points {
		if value, ok := point.Value.AsInt64(); ok && value == 7 {
			foundInt64 = true
		}
	}
	if !foundInt64 {
		t.Fatalf("replayed i64 value missing from %+v", points)
	}
}

// TestEngineReplaysWalInBoundedChunks writes more entries than one replay chunk and verifies that
// the chunked path persists every point before Open returns.
func TestEngineReplaysWalInBoundedChunks(t *testing.T) {
	dataDir := t.TempDir()
	base := dayTimestamp(4)
	total := replayChunkPoints + 1
	log, err := wal.Open(wal.Options{DataDir: dataDir, Database: "plant"})
	if err != nil {
		t.Fatalf("open wal: %v", err)
	}
	points := make([]wal.Point, 0, total)
	for index := 0; index < total; index++ {
		points = append(points, wal.Point{
			MetricName: "chunked.replay",
			Timestamp:  base + int64(index),
			Value:      float64(index),
		})
	}
	if _, err := log.Append(points); err != nil {
		t.Fatalf("append wal: %v", err)
	}
	if err := log.Close(); err != nil {
		t.Fatalf("close wal: %v", err)
	}

	engine := openEngine(t, DefaultOptions(dataDir))
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close engine: %v", err)
	}
	persisted := readDatabasePoints(t, dataDir, "plant")
	if len(persisted) != total {
		t.Fatalf("persisted %d chunked replay points, want %d", len(persisted), total)
	}
}

func TestEngineSetRetentionPersists(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	if err := engine.SetRetention(context.Background(), "plant", 30); err != nil {
		t.Fatalf("set retention: %v", err)
	}
	if err := engine.SetRetention(context.Background(), "plant", 99_999); err != nil {
		t.Fatalf("set retention clamp: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(dataDir, "plant", "retention.json"))
	if err != nil {
		t.Fatalf("read retention file: %v", err)
	}
	if string(content) != "{\"retentionDays\":3650}\n" {
		t.Fatalf("retention file = %q", string(content))
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	if _, err := reopened.ListMetrics(context.Background(), "plant"); err != nil {
		t.Fatalf("list metrics after reopen: %v", err)
	}
}

func TestEngineListDatabasesSkipsInvalidNames(t *testing.T) {
	dataDir := t.TempDir()
	for _, name := range []string{"plant_a", "1bad", "with space"} {
		if err := os.MkdirAll(filepath.Join(dataDir, name), 0o755); err != nil {
			t.Fatalf("create directory: %v", err)
		}
	}
	engine := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = engine.Close(context.Background()) }()
	databases, err := engine.ListDatabases(context.Background())
	if err != nil {
		t.Fatalf("list databases: %v", err)
	}
	if len(databases) != 1 || databases[0] != "plant_a" {
		t.Fatalf("databases = %v, want [plant_a]", databases)
	}
}

func TestEngineRejectsRequestsAfterClose(t *testing.T) {
	engine := openEngine(t, DefaultOptions(t.TempDir()))
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("second close must be idempotent: %v", err)
	}
	_, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "m", Point: types.Point{Timestamp: dayTimestamp(1), Value: types.Float64(1)}},
	})
	if !rtdberrors.IsCode(err, rtdberrors.CodeInternal) {
		t.Fatalf("write after close error = %v, want E_INTERNAL", err)
	}
	if _, err := engine.ListDatabases(context.Background()); !rtdberrors.IsCode(err, rtdberrors.CodeInternal) {
		t.Fatalf("list after close error = %v, want E_INTERNAL", err)
	}
}

// TestEngineAppendsDayBoundaryBlocksInDayOrder writes one batch whose metrics each span two data days
// and closes the engine. Blocks are staged per flush and appended day-ascending, so the day boundary
// rolls the active segment twice instead of once per block (which used to leave one tiny single-block
// segment per metric in each day directory).
func TestEngineAppendsDayBoundaryBlocksInDayOrder(t *testing.T) {
	dataDir := t.TempDir()
	engine := openEngine(t, DefaultOptions(dataDir))
	first := time.Date(2026, 12, 5, 23, 0, 0, 0, time.Local).UnixMilli()
	second := time.Date(2026, 12, 6, 1, 0, 0, 0, time.Local).UnixMilli()
	metrics := []string{"m1", "m2", "m3", "m4"}
	points := make([]types.WritePoint, 0, len(metrics)*2)
	for _, metric := range metrics {
		points = append(points,
			types.WritePoint{Metric: metric, Point: types.Point{Timestamp: first, Value: types.Float64(1)}},
			types.WritePoint{Metric: metric, Point: types.Point{Timestamp: second, Value: types.Float64(2)}},
		)
	}
	if _, err := engine.WriteBatch(context.Background(), "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	for _, timestamp := range []int64{first, second} {
		day := format.DateNumberFromTimestamp(timestamp)
		dayDirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", day))
		entries, err := os.ReadDir(dayDirectory)
		if err != nil {
			t.Fatalf("read day directory %s: %v", dayDirectory, err)
		}
		segments := 0
		indexes := 0
		for _, entry := range entries {
			switch filepath.Ext(entry.Name()) {
			case ".seg":
				segments++
			case ".idx":
				indexes++
			}
		}
		if segments != 1 || indexes != 1 {
			t.Fatalf("day %08d has %d segments and %d indexes, want 1 and 1 (one roll per day boundary)", day, segments, indexes)
		}
		indexBytes, err := os.ReadFile(filepath.Join(dayDirectory, fmt.Sprintf("%08d-001.idx", day)))
		if err != nil {
			t.Fatalf("read index: %v", err)
		}
		if entries, err := format.ParseIndexRegion(indexBytes, 0, len(indexBytes)); err != nil {
			t.Fatalf("parse index: %v", err)
		} else if len(entries) != len(metrics) {
			t.Fatalf("day %08d holds %d blocks, want %d", day, len(entries), len(metrics))
		}
	}
	if persisted := readDatabasePoints(t, dataDir, "plant"); len(persisted) != len(points) {
		t.Fatalf("persisted %d points, want %d", len(persisted), len(points))
	}
}

// TestEngineBreaksSafePointStall keeps one metric below blockMinPoints so its batch can never complete
// on its own, then runs the periodic sweep. The safe point (and the retained WAL) must stay pinned for
// safePointStallSweeps-1 sweeps and be released on the next one, without losing the buffered points.
func TestEngineBreaksSafePointStall(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	// Keep the background ticker out of the test: every sweep below is explicit.
	options.FlushIntervalMs = 60_000
	engine := openEngine(t, options)
	if _, err := engine.WriteBatch(context.Background(), "plant", []types.WritePoint{
		{Metric: "idle", Point: types.Point{Timestamp: dayTimestamp(3), Value: types.Float64(1)}},
	}); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	for sweep := 1; sweep < safePointStallSweeps; sweep++ {
		if err := engine.sweep(); err != nil {
			t.Fatalf("sweep %d: %v", sweep, err)
		}
		stats, err := engine.Stats(context.Background())
		if err != nil {
			t.Fatalf("stats: %v", err)
		}
		if stats.WAL.OutstandingBatches != 1 || stats.WAL.PendingBytes == 0 {
			t.Fatalf("sweep %d released the safe point too early: %+v", sweep, stats.WAL)
		}
		if stats.Write.BufferedPoints != 1 {
			t.Fatalf("sweep %d buffered %d points, want 1", sweep, stats.Write.BufferedPoints)
		}
	}
	if err := engine.sweep(); err != nil {
		t.Fatalf("stall-breaking sweep: %v", err)
	}
	stats, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.WAL.OutstandingBatches != 0 || stats.WAL.PendingBytes != 0 {
		t.Fatalf("safe point still pinned after %d sweeps: %+v", safePointStallSweeps, stats.WAL)
	}
	if stats.Write.BufferedPoints != 0 {
		t.Fatalf("buffered %d points after the stall breaker, want 0", stats.Write.BufferedPoints)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if persisted := readDatabasePoints(t, dataDir, "plant"); len(persisted) != 1 {
		t.Fatalf("persisted %d points after the stall breaker, want 1", len(persisted))
	}
}

// TestEngineKeepsGrowingMetricBufferedUntilBlockMinPoints covers the P0 compression fix: a blocked metric
// that keeps receiving points must not be force-flushed at the idle threshold; only the idle metric is
// drained, while the growing metric reaches blockMinPoints and forms one normal block.
func TestEngineKeepsGrowingMetricBufferedUntilBlockMinPoints(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.FlushIntervalMs = 60_000
	options.BlockMinPoints = 64
	engine := openEngine(t, options)
	ctx := context.Background()
	base := dayTimestamp(3)
	if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
		{Metric: "idle", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
		{Metric: "grow", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
	}); err != nil {
		t.Fatalf("write initial batch: %v", err)
	}
	next := base + 1_000
	for sweep := 1; sweep < safePointStallSweeps; sweep++ {
		if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
			{Metric: "grow", Point: types.Point{Timestamp: next, Value: types.Float64(1)}},
		}); err != nil {
			t.Fatalf("write growing point %d: %v", sweep, err)
		}
		next += 1_000
		if err := engine.sweep(); err != nil {
			t.Fatalf("sweep %d: %v", sweep, err)
		}
		stats, err := engine.Stats(ctx)
		if err != nil {
			t.Fatalf("stats after sweep %d: %v", sweep, err)
		}
		if stats.WAL.OutstandingBatches == 0 || stats.WAL.PendingBytes == 0 {
			t.Fatalf("sweep %d released the safe point early: %+v", sweep, stats.WAL)
		}
	}
	if err := engine.sweep(); err != nil {
		t.Fatalf("threshold sweep: %v", err)
	}
	stats, err := engine.Stats(ctx)
	if err != nil {
		t.Fatalf("stats after threshold sweep: %v", err)
	}
	if stats.Write.BufferedPoints != 12 {
		t.Fatalf("growing metric was force-flushed at the threshold: buffered=%d, want 12", stats.Write.BufferedPoints)
	}
	if stats.WAL.OutstandingBatches == 0 || stats.WAL.PendingBytes == 0 {
		t.Fatalf("safe point advanced while the growing metric was still buffered: %+v", stats.WAL)
	}
	for sweep := safePointStallSweeps + 1; sweep <= 64; sweep++ {
		if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
			{Metric: "grow", Point: types.Point{Timestamp: next, Value: types.Float64(1)}},
		}); err != nil {
			t.Fatalf("write growing point %d: %v", sweep, err)
		}
		next += 1_000
		if err := engine.sweep(); err != nil {
			t.Fatalf("sweep %d: %v", sweep, err)
		}
	}
	stats, err = engine.Stats(ctx)
	if err != nil {
		t.Fatalf("stats after blockMinPoints: %v", err)
	}
	if stats.Write.BufferedPoints != 0 || stats.WAL.OutstandingBatches != 0 || stats.WAL.PendingBytes != 0 {
		t.Fatalf("safe point did not advance after the growing metric reached blockMinPoints: write=%+v wal=%+v", stats.Write, stats.WAL)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	counts := make(map[string][]uint32)
	for _, entry := range readDatabaseIndexEntries(t, dataDir, "plant") {
		counts[entry.MetricName] = append(counts[entry.MetricName], entry.PointCount)
	}
	if got := counts["idle"]; len(got) != 1 || got[0] != 1 {
		t.Fatalf("idle metric blocks=%v, want [1]", got)
	}
	if got := counts["grow"]; len(got) != 1 || got[0] != 64 {
		t.Fatalf("growing metric blocks=%v, want [64]", got)
	}
}

// TestEngineForceFlushesSparseMetricAtMaxAge verifies the age cap still bounds WAL retention when a
// blocked metric keeps receiving points too slowly to ever reach blockMinPoints in reasonable time.
func TestEngineForceFlushesSparseMetricAtMaxAge(t *testing.T) {
	dataDir := t.TempDir()
	options := DefaultOptions(dataDir)
	options.FlushIntervalMs = 60_000
	engine := openEngine(t, options)
	ctx := context.Background()
	base := dayTimestamp(3)
	if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
		{Metric: "sparse", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
	}); err != nil {
		t.Fatalf("write initial point: %v", err)
	}
	next := base + 1_000
	for sweep := 1; sweep <= safePointStallMaxAgeSweeps; sweep++ {
		if _, err := engine.WriteBatch(ctx, "plant", []types.WritePoint{
			{Metric: "sparse", Point: types.Point{Timestamp: next, Value: types.Float64(1)}},
		}); err != nil {
			t.Fatalf("write point %d: %v", sweep, err)
		}
		next += 1_000
		if err := engine.sweep(); err != nil {
			t.Fatalf("sweep %d: %v", sweep, err)
		}
		stats, err := engine.Stats(ctx)
		if err != nil {
			t.Fatalf("stats after sweep %d: %v", sweep, err)
		}
		if sweep < safePointStallMaxAgeSweeps {
			if stats.WAL.OutstandingBatches == 0 || stats.WAL.PendingBytes == 0 {
				t.Fatalf("sweep %d released the sparse metric before the age cap: %+v", sweep, stats.WAL)
			}
			if stats.Write.BufferedPoints != int64(sweep+1) {
				t.Fatalf("sweep %d buffered %d points, want %d", sweep, stats.Write.BufferedPoints, sweep+1)
			}
			continue
		}
		if stats.WAL.OutstandingBatches != 0 || stats.WAL.PendingBytes != 0 || stats.Write.BufferedPoints != 0 {
			t.Fatalf("age cap did not release the sparse metric: write=%+v wal=%+v", stats.Write, stats.WAL)
		}
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close: %v", err)
	}
	if persisted := readDatabasePoints(t, dataDir, "plant"); len(persisted) != safePointStallMaxAgeSweeps+1 {
		t.Fatalf("persisted %d points, want %d", len(persisted), safePointStallMaxAgeSweeps+1)
	}
}
