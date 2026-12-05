// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

const baseTimestamp int64 = 1796428800000

func TestEncodeLineMatchesReferenceFormat(t *testing.T) {
	cases := []struct {
		name  string
		point Point
		want  string
	}{
		{name: "f64", point: Point{MetricName: "station01.powerMeter.kwh", Timestamp: baseTimestamp, Value: 1.5},
			want: "{\"m\":\"station01.powerMeter.kwh\",\"t\":1796428800000,\"v\":1.5}\n"},
		{name: "bool", point: Point{MetricName: "station01.switch.on", Timestamp: baseTimestamp, Value: true},
			want: "{\"m\":\"station01.switch.on\",\"t\":1796428800000,\"v\":true}\n"},
		{name: "string", point: Point{MetricName: "station01.meter.sn", Timestamp: baseTimestamp, Value: "A-001"},
			want: "{\"m\":\"station01.meter.sn\",\"t\":1796428800000,\"v\":\"A-001\"}\n"},
		{name: "i64", point: Point{MetricName: "station01.counter", Timestamp: baseTimestamp, Value: int64(12345678901)},
			want: "{\"m\":\"station01.counter\",\"t\":1796428800000,\"v\":\"12345678901\",\"vt\":2}\n"},
		{name: "quality", point: Point{MetricName: "station01.temperature", Timestamp: baseTimestamp, Value: 23.5, Quality: 64},
			want: "{\"m\":\"station01.temperature\",\"t\":1796428800000,\"v\":23.5,\"q\":64}\n"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := encodeLine(testCase.point)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if string(encoded) != testCase.want {
				t.Fatalf("line = %q, want %q", string(encoded), testCase.want)
			}
		})
	}
}

func TestAppendReadAndSafePoint(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	points := []Point{
		{MetricName: "wal.f64", Timestamp: baseTimestamp, Value: 1.5},
		{MetricName: "wal.bool", Timestamp: baseTimestamp + 1000, Value: true},
		{MetricName: "wal.i64", Timestamp: baseTimestamp + 2000, Value: int64(-9007199254740991)},
	}
	receipt, err := log.Append(points)
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if receipt.BatchID != 1 || receipt.PointCount != 3 || !receipt.Synced {
		t.Fatalf("receipt = %+v", receipt)
	}
	if len(receipt.FileRanges) != 1 {
		t.Fatalf("file ranges = %d, want 1", len(receipt.FileRanges))
	}

	path := log.files[receipt.FileRanges[0].DateNumber].path
	report, err := ReadFile(path, receipt.FileRanges[0].DateNumber)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(report.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(report.Entries))
	}
	expected := []Entry{
		{MetricName: "wal.f64", Timestamp: baseTimestamp, Value: 1.5},
		{MetricName: "wal.bool", Timestamp: baseTimestamp + 1000, Value: true},
		{MetricName: "wal.i64", Timestamp: baseTimestamp + 2000, Value: int64(-9007199254740991)},
	}
	if !reflect.DeepEqual(report.Entries, expected) {
		t.Fatalf("entries = %+v", report.Entries)
	}
	if report.DiscardedTailBytes != 0 {
		t.Errorf("discarded tail = %d, want 0", report.DiscardedTailBytes)
	}

	if marked := log.CompleteBatch(receipt.BatchID); marked != 1 {
		t.Errorf("complete marked = %d, want 1", marked)
	}
	truncation, err := log.CommitSafePoint()
	if err != nil {
		t.Fatalf("commit safe point: %v", err)
	}
	if truncation.ReleasedBytes != report.FileBytes || truncation.RemainingBytes != 0 || truncation.FilesTruncated != 1 {
		t.Fatalf("truncation = %+v (file bytes %d)", truncation, report.FileBytes)
	}
	if log.PendingBytes() != 0 {
		t.Errorf("pending bytes = %d, want 0", log.PendingBytes())
	}
}

func TestSafePointKeepsIncompleteBatch(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	first, err := log.Append([]Point{{MetricName: "wal.first", Timestamp: baseTimestamp, Value: 1.0}})
	if err != nil {
		t.Fatalf("append first: %v", err)
	}
	second, err := log.Append([]Point{{MetricName: "wal.second", Timestamp: baseTimestamp + 1000, Value: 2.0}})
	if err != nil {
		t.Fatalf("append second: %v", err)
	}
	firstBytes := first.FileRanges[0].EndOffset - first.FileRanges[0].StartOffset
	if marked := log.CompleteBatch(first.BatchID); marked != 1 {
		t.Fatalf("complete marked = %d, want 1", marked)
	}
	truncation, err := log.CommitSafePoint()
	if err != nil {
		t.Fatalf("commit safe point: %v", err)
	}
	if truncation.ReleasedBytes != firstBytes {
		t.Errorf("released = %d, want %d", truncation.ReleasedBytes, firstBytes)
	}
	if truncation.RemainingBytes != second.FileRanges[0].EndOffset-second.FileRanges[0].StartOffset {
		t.Errorf("remaining = %d", truncation.RemainingBytes)
	}
	report, err := ReadFile(log.files[second.FileRanges[0].DateNumber].path, second.FileRanges[0].DateNumber)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(report.Entries) != 1 || report.Entries[0].MetricName != "wal.second" {
		t.Fatalf("retained entries = %+v", report.Entries)
	}
	if ids := log.OutstandingBatchIDs(); len(ids) != 1 || ids[0] != second.BatchID {
		t.Errorf("outstanding = %v, want [%d]", ids, second.BatchID)
	}
}

func TestAppendAcrossMidnightUsesTwoDayFiles(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	lateToday := time.Date(2026, 12, 5, 23, 59, 0, 0, time.Local).UnixMilli()
	earlyTomorrow := lateToday + 2*60*1000
	receipt, err := log.Append([]Point{
		{MetricName: "wal.today", Timestamp: lateToday, Value: 1.0},
		{MetricName: "wal.tomorrow", Timestamp: earlyTomorrow, Value: 2.0},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if len(receipt.FileRanges) != 2 {
		t.Fatalf("file ranges = %d, want 2", len(receipt.FileRanges))
	}
	if receipt.FileRanges[0].DateNumber == receipt.FileRanges[1].DateNumber {
		t.Fatalf("both ranges landed in the same day file (%d)", receipt.FileRanges[0].DateNumber)
	}
	if log.OpenFileCount() != 2 {
		t.Errorf("open files = %d, want 2", log.OpenFileCount())
	}
}

func TestReopenAdoptsExistingContent(t *testing.T) {
	dataDir := t.TempDir()
	first, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	receipt, err := first.Append([]Point{{MetricName: "wal.adopted", Timestamp: baseTimestamp, Value: 3.0}})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	second, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = second.Close() }()
	ids := second.OutstandingBatchIDs()
	if len(ids) != 1 || ids[0] != AdoptedBatchID {
		t.Fatalf("outstanding = %v, want [0]", ids)
	}
	if second.PendingBytes() != receipt.FileRanges[0].EndOffset-receipt.FileRanges[0].StartOffset {
		t.Errorf("pending bytes = %d", second.PendingBytes())
	}
	if marked := second.CompleteBatch(AdoptedBatchID); marked != 1 {
		t.Errorf("complete marked = %d, want 1", marked)
	}
	truncation, err := second.CommitSafePoint()
	if err != nil {
		t.Fatalf("commit safe point: %v", err)
	}
	if truncation.ReleasedBytes == 0 || second.PendingBytes() != 0 {
		t.Errorf("truncation = %+v, pending = %d", truncation, second.PendingBytes())
	}
}

func TestHalfLineIsReportedAndRepaired(t *testing.T) {
	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, "wal_db", "20261205")
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dayDirectory, "20261205.wal")
	content := []byte("{\"m\":\"wal.complete\",\"t\":1796428800000,\"v\":1.5}\n{\"m\":\"wal.half\",\"t\":")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	report, err := ReadFile(path, 20261205)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(report.Entries) != 1 || report.Entries[0].MetricName != "wal.complete" {
		t.Fatalf("entries = %+v", report.Entries)
	}
	if report.DiscardedTailBytes != int64(len("{\"m\":\"wal.half\",\"t\":")) {
		t.Errorf("discarded tail = %d", report.DiscardedTailBytes)
	}
	discarded, err := RepairTail(path, report.ValidBytes)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if discarded != report.DiscardedTailBytes {
		t.Errorf("repaired = %d, want %d", discarded, report.DiscardedTailBytes)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() != report.ValidBytes {
		t.Errorf("size = %d, want %d", info.Size(), report.ValidBytes)
	}
}

func TestDisabledWALWritesNothing(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db", Disabled: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()
	receipt, err := log.Append([]Point{{MetricName: "wal.none", Timestamp: baseTimestamp, Value: 1.0}})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if receipt.Synced || len(receipt.FileRanges) != 0 || log.PendingBytes() != 0 {
		t.Fatalf("receipt = %+v, pending = %d", receipt, log.PendingBytes())
	}
	if log.IssuedBatchCount() != 2 {
		t.Errorf("issued batches = %d, want 2", log.IssuedBatchCount())
	}
}

func TestFsyncNoneSkipsGroupFsync(t *testing.T) {
	log, err := Open(Options{DataDir: t.TempDir(), Database: "wal_db", FsyncNone: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()
	receipt, err := log.Append([]Point{{MetricName: "wal.nosync", Timestamp: baseTimestamp, Value: 1.0}})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if receipt.Synced {
		t.Error("FsyncNone must report Synced=false")
	}
	if log.LastFsyncMs() != 0 {
		t.Errorf("last fsync = %d, want 0", log.LastFsyncMs())
	}
}

func TestReadFileRejectsMalformedLines(t *testing.T) {
	cases := map[string]string{
		"not json":          "not json\n",
		"not an object":     "42\n",
		"empty metric":      "{\"m\":\"\",\"t\":1,\"v\":1}\n",
		"missing metric":    "{\"t\":1,\"v\":1}\n",
		"fractional ts":     "{\"m\":\"m\",\"t\":1.5,\"v\":1}\n",
		"text ts":           "{\"m\":\"m\",\"t\":\"1\",\"v\":1}\n",
		"quality too large": "{\"m\":\"m\",\"t\":1,\"v\":1,\"q\":256}\n",
		"quality negative":  "{\"m\":\"m\",\"t\":1,\"v\":1,\"q\":-1}\n",
		"i64 wrong type":    "{\"m\":\"m\",\"t\":1,\"v\":\"12\",\"vt\":5}\n",
		"i64 non decimal":   "{\"m\":\"m\",\"t\":1,\"v\":\"12.5\",\"vt\":2}\n",
		"null value":        "{\"m\":\"m\",\"t\":1,\"v\":null}\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "20261205.wal")
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			if _, err := ReadFile(path, 20261205); !rtdberrors.IsCode(err, rtdberrors.CodeCorruptSegment) {
				t.Fatalf("error = %v, want E_CORRUPT_SEGMENT", err)
			}
		})
	}
}

func TestReadReferenceWALFixture(t *testing.T) {
	type referenceEntry struct {
		MetricName string          `json:"m"`
		Timestamp  int64           `json:"t"`
		Value      json.RawMessage `json:"v"`
		ValueType  *int            `json:"vt"`
		Quality    *uint8          `json:"q"`
	}
	var fixture struct {
		Date               uint32           `json:"date"`
		FileHex            string           `json:"fileHex"`
		FileBytes          int64            `json:"fileBytes"`
		DiscardedTailBytes int64            `json:"discardedTailBytes"`
		ExpectedEntries    []referenceEntry `json:"expectedEntries"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "wal", "basic.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	content, err := hex.DecodeString(fixture.FileHex)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	path := filepath.Join(t.TempDir(), "20261205.wal")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	report, err := ReadFile(path, fixture.Date)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if report.FileBytes != fixture.FileBytes {
		t.Errorf("file bytes = %d, want %d", report.FileBytes, fixture.FileBytes)
	}
	if report.DiscardedTailBytes != fixture.DiscardedTailBytes {
		t.Errorf("discarded tail = %d, want %d", report.DiscardedTailBytes, fixture.DiscardedTailBytes)
	}
	if len(report.Entries) != len(fixture.ExpectedEntries) {
		t.Fatalf("entries = %d, want %d", len(report.Entries), len(fixture.ExpectedEntries))
	}
	for index, expected := range fixture.ExpectedEntries {
		var value any
		if expected.ValueType != nil {
			if *expected.ValueType != 2 {
				t.Fatalf("fixture entry %d has an unexpected vt=%d", index, *expected.ValueType)
			}
			var text string
			if err := json.Unmarshal(expected.Value, &text); err != nil {
				t.Fatalf("fixture entry %d: %v", index, err)
			}
			parsed, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				t.Fatalf("fixture entry %d: %v", index, err)
			}
			value = parsed
		} else {
			switch expected.Value[0] {
			case '"':
				var text string
				if err := json.Unmarshal(expected.Value, &text); err != nil {
					t.Fatalf("fixture entry %d: %v", index, err)
				}
				value = text
			case 't', 'f':
				var flag bool
				if err := json.Unmarshal(expected.Value, &flag); err != nil {
					t.Fatalf("fixture entry %d: %v", index, err)
				}
				value = flag
			default:
				var number float64
				if err := json.Unmarshal(expected.Value, &number); err != nil {
					t.Fatalf("fixture entry %d: %v", index, err)
				}
				value = number
			}
		}
		quality := uint8(0)
		if expected.Quality != nil {
			quality = *expected.Quality
		}
		actual := report.Entries[index]
		if actual.MetricName != expected.MetricName || actual.Timestamp != expected.Timestamp ||
			actual.Quality != quality || !reflect.DeepEqual(actual.Value, value) {
			t.Errorf("entry %d = %+v, want metric=%s ts=%d value=%v quality=%d",
				index, actual, expected.MetricName, expected.Timestamp, value, quality)
		}
	}
}

func TestAppendRejectsUnsupportedValue(t *testing.T) {
	log, err := Open(Options{DataDir: t.TempDir(), Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()
	if _, err := log.Append([]Point{{MetricName: "wal.bad", Timestamp: baseTimestamp, Value: struct{}{}}}); !rtdberrors.IsCode(err, rtdberrors.CodeInvalidPoint) {
		t.Fatalf("error = %v, want E_INVALID_POINT", err)
	}
	if log.PendingBytes() != 0 {
		t.Errorf("a rejected batch must not leave bytes behind: %d", log.PendingBytes())
	}
}
