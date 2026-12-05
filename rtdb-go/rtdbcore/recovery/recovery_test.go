// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package recovery

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/codec"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/format"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/store"
)

const baseTimestamp int64 = 1796428800000

type segmentFixture struct {
	directory   string
	segmentPath string
	indexPath   string
	fileBytes   []byte
	indexBytes  []byte
	dateNumber  uint32
}

func writeSegmentFixture(t *testing.T) segmentFixture {
	t.Helper()
	dataDir := t.TempDir()
	database := "recovery_db"
	dateNumber := format.DateNumberFromTimestamp(baseTimestamp)
	blocks := []store.Block{
		{
			MetricName: "recovery.a",
			ValueType:  codec.TypeFloat64,
			Timestamps: []int64{baseTimestamp, baseTimestamp + 1000},
			Values:     codec.Values{Type: codec.TypeFloat64, F64: []float64{1.5, 2.5}},
		},
		{
			MetricName: "recovery.b",
			ValueType:  codec.TypeBool,
			Timestamps: []int64{baseTimestamp + 2000},
			Values:     codec.Values{Type: codec.TypeBool, Bool: []bool{true}},
		},
	}
	fileBytes, indexBytes, err := store.BuildSegmentBytes(blocks, dateNumber, baseTimestamp)
	if err != nil {
		t.Fatalf("build segment: %v", err)
	}
	directory := filepath.Join(dataDir, database, fmt.Sprintf("%08d", dateNumber))
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	segmentPath := filepath.Join(directory, fmt.Sprintf("%08d-001.seg", dateNumber))
	indexPath := filepath.Join(directory, fmt.Sprintf("%08d-001.idx", dateNumber))
	if err := os.WriteFile(segmentPath, fileBytes, 0o644); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	if err := os.WriteFile(indexPath, indexBytes, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	return segmentFixture{
		directory:   dataDir,
		segmentPath: segmentPath,
		indexPath:   indexPath,
		fileBytes:   fileBytes,
		indexBytes:  indexBytes,
		dateNumber:  dateNumber,
	}
}

func TestHealthyDataRootIsUnchanged(t *testing.T) {
	fixture := writeSegmentFixture(t)
	report, err := Recover(Options{DataDir: fixture.directory})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.SegmentCount != 1 || report.TruncatedSegmentCount != 0 || report.RebuiltIndexCount != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Databases) != 1 || len(report.Databases[0].Segments) != 1 {
		t.Fatalf("databases = %+v", report.Databases)
	}
	segment := report.Databases[0].Segments[0]
	if !segment.Sealed || segment.ScannedBlockCount != 2 || segment.TruncatedBytes != 0 {
		t.Fatalf("segment report = %+v", segment)
	}
	after, err := os.ReadFile(fixture.segmentPath)
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	if len(after) != len(fixture.fileBytes) {
		t.Errorf("segment size changed: %d -> %d", len(fixture.fileBytes), len(after))
	}
}

func TestMissingIndexMirrorIsRebuilt(t *testing.T) {
	fixture := writeSegmentFixture(t)
	if err := os.Remove(fixture.indexPath); err != nil {
		t.Fatalf("remove index: %v", err)
	}
	report, err := Recover(Options{DataDir: fixture.directory})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.RebuiltIndexCount != 1 {
		t.Fatalf("rebuilt = %d, want 1", report.RebuiltIndexCount)
	}
	rebuilt, err := os.ReadFile(fixture.indexPath)
	if err != nil {
		t.Fatalf("read rebuilt index: %v", err)
	}
	if len(rebuilt) != len(fixture.indexBytes) {
		t.Fatalf("rebuilt index = %d bytes, want %d", len(rebuilt), len(fixture.indexBytes))
	}
	if _, err := format.ParseSegment(fixture.fileBytes, rebuilt); err != nil {
		t.Fatalf("rebuilt mirror does not parse: %v", err)
	}
}

func TestTrailingGarbageIsTruncated(t *testing.T) {
	fixture := writeSegmentFixture(t)
	// Simulate an active segment: keep the header + blocks and drop the footer and index region, then
	// append the bytes a power loss would leave behind.
	unsealedBytes := int64(len(fixture.fileBytes) - len(fixture.indexBytes) - format.SegmentFooterSize)
	unsealed := append([]byte(nil), fixture.fileBytes[:unsealedBytes]...)
	unsealed = append(unsealed, make([]byte, 24)...)
	if err := os.WriteFile(fixture.segmentPath, unsealed, 0o644); err != nil {
		t.Fatalf("write unsealed segment: %v", err)
	}
	if err := os.Remove(fixture.indexPath); err != nil {
		t.Fatalf("remove index: %v", err)
	}

	report, err := Recover(Options{DataDir: fixture.directory})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.TruncatedSegmentCount != 1 || report.TruncatedBytes != 24 {
		t.Fatalf("report = %+v", report)
	}
	segment := report.Databases[0].Segments[0]
	if segment.Sealed || segment.ScannedBlockCount != 2 {
		t.Errorf("segment report = %+v", segment)
	}
	info, err := os.Stat(fixture.segmentPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() != unsealedBytes {
		t.Errorf("segment size = %d, want %d", info.Size(), unsealedBytes)
	}
}

func TestCorruptLastBlockIsDropped(t *testing.T) {
	fixture := writeSegmentFixture(t)
	parsed, err := format.ParseSegment(fixture.fileBytes, fixture.indexBytes)
	if err != nil {
		t.Fatalf("parse segment: %v", err)
	}
	if len(parsed.Blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(parsed.Blocks))
	}
	last := parsed.Blocks[1]
	corrupted := append([]byte(nil), fixture.fileBytes...)
	corrupted[last.DataOffset()+1] ^= 0xff
	if err := os.WriteFile(fixture.segmentPath, corrupted, 0o644); err != nil {
		t.Fatalf("write corrupted segment: %v", err)
	}

	report, err := Recover(Options{DataDir: fixture.directory})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	segment := report.Databases[0].Segments[0]
	if segment.ScannedBlockCount != 1 {
		t.Errorf("scanned blocks = %d, want 1", segment.ScannedBlockCount)
	}
	if segment.TruncatedBytes <= 0 || segment.Sealed {
		t.Errorf("segment report = %+v", segment)
	}
	info, err := os.Stat(fixture.segmentPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	expectedEnd := int64(parsed.Blocks[0].Offset) + parsed.Blocks[0].TotalLength
	if info.Size() != expectedEnd {
		t.Errorf("segment size = %d, want %d (after the first block)", info.Size(), expectedEnd)
	}
}

func TestShortSegmentIsListedButSkipped(t *testing.T) {
	dataDir := t.TempDir()
	dateNumber := uint32(20261205)
	directory := filepath.Join(dataDir, "recovery_db", "20261205")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	shortPath := filepath.Join(directory, "20261205-001.seg")
	if err := os.WriteFile(shortPath, []byte("SSRT"), 0o644); err != nil {
		t.Fatalf("write short segment: %v", err)
	}
	report, err := Recover(Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.SegmentCount != 1 {
		t.Fatalf("segment count = %d, want 1", report.SegmentCount)
	}
	segment := report.Databases[0].Segments[0]
	if segment.Sequence != 1 || segment.Sealed || segment.TruncatedBytes != 0 || segment.ScannedBlockCount != 0 {
		t.Errorf("segment report = %+v (date %d)", segment, dateNumber)
	}
	after, err := os.ReadFile(shortPath)
	if err != nil || len(after) != 4 {
		t.Errorf("a short segment must not be truncated (size %d, err %v)", len(after), err)
	}
}

func TestWALReplayAndHalfLineRepair(t *testing.T) {
	fixture := writeSegmentFixture(t)
	walPath := filepath.Join(filepath.Dir(fixture.segmentPath), fmt.Sprintf("%08d.wal", fixture.dateNumber))
	content := "{\"m\":\"wal.one\",\"t\":1796428800000,\"v\":1.5}\n" +
		"{\"m\":\"wal.two\",\"t\":1796428801000,\"v\":2}\n" +
		"{\"m\":\"wal.half\",\"t\":"
	if err := os.WriteFile(walPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}

	report, err := Recover(Options{DataDir: fixture.directory})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.ReplayedEntryCount != 2 || len(report.Databases[0].ReplayedEntries) != 2 {
		t.Fatalf("replayed = %d", report.ReplayedEntryCount)
	}
	if report.DiscardedWalTailBytes <= 0 {
		t.Errorf("discarded wal tail = %d, want > 0", report.DiscardedWalTailBytes)
	}
	info, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat wal: %v", err)
	}
	validBytes := int64(len("{\"m\":\"wal.one\",\"t\":1796428800000,\"v\":1.5}\n" + "{\"m\":\"wal.two\",\"t\":1796428801000,\"v\":2}\n"))
	if info.Size() != validBytes {
		t.Errorf("wal size = %d, want %d", info.Size(), validBytes)
	}
	entry := report.Databases[0].ReplayedEntries[1]
	if entry.MetricName != "wal.two" || entry.Timestamp != 1796428801000 || entry.Value != 2.0 {
		t.Errorf("second entry = %+v", entry)
	}
}

func TestRecoveryIsIdempotent(t *testing.T) {
	fixture := writeSegmentFixture(t)
	if err := os.Remove(fixture.indexPath); err != nil {
		t.Fatalf("remove index: %v", err)
	}
	if _, err := Recover(Options{DataDir: fixture.directory}); err != nil {
		t.Fatalf("first recovery: %v", err)
	}
	second, err := Recover(Options{DataDir: fixture.directory})
	if err != nil {
		t.Fatalf("second recovery: %v", err)
	}
	if second.TruncatedBytes != 0 || second.RebuiltIndexCount != 0 {
		t.Fatalf("second recovery did work: %+v", second)
	}
}

func TestRecoveryAcceptsReferenceSegment(t *testing.T) {
	var fixture struct {
		Database string `json:"database"`
		Date     uint32 `json:"date"`
		FileName string `json:"fileName"`
		FileHex  string `json:"fileHex"`
		IndexHex string `json:"indexHex"`
		Blocks   []struct {
			MetricName string `json:"metricName"`
		} `json:"blocks"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "segment", "basic.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	fileBytes, err := hex.DecodeString(fixture.FileHex)
	if err != nil {
		t.Fatalf("decode fileHex: %v", err)
	}
	indexBytes, err := hex.DecodeString(fixture.IndexHex)
	if err != nil {
		t.Fatalf("decode indexHex: %v", err)
	}
	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, fixture.Database, fmt.Sprintf("%08d", fixture.Date))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dayDirectory, fixture.FileName), fileBytes, 0o644); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	indexName := fixture.FileName[:len(fixture.FileName)-len(".seg")] + ".idx"
	if err := os.WriteFile(filepath.Join(dayDirectory, indexName), indexBytes, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	report, err := Recover(Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.SegmentCount != 1 || report.TruncatedSegmentCount != 0 || report.RebuiltIndexCount != 0 {
		t.Fatalf("report = %+v", report)
	}
	segment := report.Databases[0].Segments[0]
	if !segment.Sealed || segment.ScannedBlockCount != len(fixture.Blocks) {
		t.Fatalf("segment report = %+v (want %d blocks)", segment, len(fixture.Blocks))
	}
}

func TestMissingDataRootIsEmpty(t *testing.T) {
	report, err := Recover(Options{DataDir: filepath.Join(t.TempDir(), "absent")})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if len(report.Databases) != 0 || report.SegmentCount != 0 {
		t.Fatalf("report = %+v", report)
	}
}

func TestDatabaseFilter(t *testing.T) {
	fixture := writeSegmentFixture(t)
	report, err := Recover(Options{DataDir: fixture.directory, Databases: []string{"other_db"}})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if len(report.Databases) != 1 || report.Databases[0].Database != "other_db" || report.SegmentCount != 0 {
		t.Fatalf("report = %+v", report)
	}
}
