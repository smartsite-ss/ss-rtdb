// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/codec"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/format"
)

func testDayTimestamp() int64 {
	return time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local).UnixMilli()
}

func floatBlock(metric string, timestamps ...int64) Block {
	values := make([]float64, len(timestamps))
	for index := range values {
		values[index] = float64(index) + 0.5
	}
	return Block{
		MetricName: metric,
		ValueType:  codec.TypeFloat64,
		Timestamps: timestamps,
		Values:     codec.Values{Type: codec.TypeFloat64, F64: values},
	}
}

func mustAppender(t *testing.T, dataDir string, maxBytes int64) *Appender {
	t.Helper()
	appender, err := OpenAppender(AppenderOptions{DataDir: dataDir, Database: "plant", MaxBytes: maxBytes})
	if err != nil {
		t.Fatalf("open appender: %v", err)
	}
	return appender
}

func mustBlock(t *testing.T, block Block) EncodedBlock {
	t.Helper()
	encoded, err := EncodeBlock(block)
	if err != nil {
		t.Fatalf("encode block: %v", err)
	}
	return encoded
}

// TestAppenderRollsAndSeals verifies one segment per block when the threshold is tiny: every sealed
// segment must carry a Footer, an index region and the `.idx` mirror.
func TestAppenderRollsAndSeals(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	appender := mustAppender(t, dataDir, 1)
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock("m", base, base+1))); err != nil {
		t.Fatalf("append block 1: %v", err)
	}
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock("m", base+2, base+3))); err != nil {
		t.Fatalf("append block 2: %v", err)
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	day := format.DateNumberFromTimestamp(base)
	dayDirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", day))
	for sequence := 1; sequence <= 2; sequence++ {
		segmentPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-%03d.seg", day, sequence))
		indexPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-%03d.idx", day, sequence))
		if _, err := os.Stat(indexPath); err != nil {
			t.Fatalf("missing index mirror %s: %v", indexPath, err)
		}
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
		if len(segment.Blocks) != 1 {
			t.Fatalf("segment %s has %d blocks, want 1", segmentPath, len(segment.Blocks))
		}
		if len(segment.Entries) != 1 {
			t.Fatalf("segment %s index has %d entries, want 1", segmentPath, len(segment.Entries))
		}
	}
}

// TestAppenderResumesUnsealedSegment verifies the crash path: a segment without a Footer is picked
// up again, and sealing later covers both the old and the new block.
func TestAppenderResumesUnsealedSegment(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	day := format.DateNumberFromTimestamp(base)
	dayDirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", day))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	first := mustBlock(t, floatBlock("m", base, base+1))
	segmentBytes := append(format.EncodeHeader(format.Header{Version: format.FormatVersion, Date: day, CreatedAt: base}), first.Bytes...)
	segmentPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-001.seg", day))
	if err := os.WriteFile(segmentPath, segmentBytes, 0o644); err != nil {
		t.Fatalf("write unsealed segment: %v", err)
	}

	appender := mustAppender(t, dataDir, 0)
	if appender.BlockCount() != 1 {
		t.Fatalf("resumed block count = %d, want 1", appender.BlockCount())
	}
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock("m", base+2, base+3))); err != nil {
		t.Fatalf("append after resume: %v", err)
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close after resume: %v", err)
	}

	indexPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-001.idx", day))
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
		t.Fatalf("parse resumed segment: %v", err)
	}
	if len(segment.Blocks) != 2 {
		t.Fatalf("resumed segment has %d blocks, want 2", len(segment.Blocks))
	}
	if len(segment.Entries) != 2 {
		t.Fatalf("resumed segment index has %d entries, want 2", len(segment.Entries))
	}
}

// TestScanBlockRefs probes metric names, value types and time ranges of sealed and unsealed blocks.
func TestScanBlockRefs(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	appender := mustAppender(t, dataDir, 0)
	intBlock := Block{
		MetricName: "counter",
		ValueType:  codec.TypeInt64,
		Timestamps: []int64{base + 10, base + 11, base + 12},
		Values:     codec.Values{Type: codec.TypeInt64, I64: []int64{1, 2, 3}},
	}
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock("gauge", base, base+1))); err != nil {
		t.Fatalf("append gauge: %v", err)
	}
	if _, err := appender.AppendBlock(mustBlock(t, intBlock)); err != nil {
		t.Fatalf("append counter: %v", err)
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	refs, err := ScanBlockRefs(dataDir, "plant")
	if err != nil {
		t.Fatalf("scan block refs: %v", err)
	}
	if len(refs) != 2 {
		t.Fatalf("scan returned %d refs, want 2", len(refs))
	}
	byMetric := make(map[string]BlockRef, len(refs))
	for _, ref := range refs {
		byMetric[ref.MetricName] = ref
	}
	gauge, ok := byMetric["gauge"]
	if !ok || gauge.ValueType != uint8(codec.TypeFloat64) || !gauge.Sealed {
		t.Fatalf("gauge ref = %+v", gauge)
	}
	counter, ok := byMetric["counter"]
	if !ok || counter.ValueType != uint8(codec.TypeInt64) || counter.PointCount != 3 || counter.TimestampMin != base+10 {
		t.Fatalf("counter ref = %+v", counter)
	}
}

// TestAppenderDayChangeCreatesNewSegment checks that a block of another data day lands in that
// day's directory with sequence 1 and seals the previous day's segment.
func TestAppenderDayChangeCreatesNewSegment(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	next := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local).UnixMilli()
	appender := mustAppender(t, dataDir, 0)
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock("m", base, base+1))); err != nil {
		t.Fatalf("append day 1: %v", err)
	}
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock("m", next, next+1))); err != nil {
		t.Fatalf("append day 2: %v", err)
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	firstDay := format.DateNumberFromTimestamp(base)
	secondDay := format.DateNumberFromTimestamp(next)
	for _, day := range []uint32{firstDay, secondDay} {
		indexPath := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", day), fmt.Sprintf("%08d-001.idx", day))
		if _, err := os.Stat(indexPath); err != nil {
			t.Fatalf("day %08d segment not sealed: %v", day, err)
		}
	}
}

// TestAppenderMatchesWriteSegmentsBytes seals the same block through the appender and through the
// whole-segment writer; both files must be byte-identical, which keeps the engine's incremental path
// equivalent to the reference writer that the cross-runtime gate already decodes.
func TestAppenderMatchesWriteSegmentsBytes(t *testing.T) {
	referenceDir := t.TempDir()
	incrementalDir := t.TempDir()
	base := testDayTimestamp()
	day := format.DateNumberFromTimestamp(base)
	receivedMin, receivedMax := base, base+1000
	block := floatBlock("m", base, base+500, base+1000)
	block.ReceivedMin = &receivedMin
	block.ReceivedMax = &receivedMax

	result, err := WriteSegments(Options{DataDir: referenceDir, Database: "plant", Date: day, CreatedAt: base, StartSequence: 1}, []Block{block})
	if err != nil {
		t.Fatalf("write reference segment: %v", err)
	}
	appender, err := OpenAppender(AppenderOptions{DataDir: incrementalDir, Database: "plant", CreatedAt: base})
	if err != nil {
		t.Fatalf("open appender: %v", err)
	}
	if _, err := appender.AppendBlock(mustBlock(t, block)); err != nil {
		t.Fatalf("append block: %v", err)
	}
	info, err := appender.Seal()
	if err != nil || info == nil {
		t.Fatalf("seal appender: %v", err)
	}
	reference := result.Segments[0]

	for _, suffix := range []string{".seg", ".idx"} {
		referenceBytes, err := os.ReadFile(reference.SegmentPath[:len(reference.SegmentPath)-4] + suffix)
		if err != nil {
			t.Fatalf("read reference %s: %v", suffix, err)
		}
		incrementalBytes, err := os.ReadFile(info.SegmentPath[:len(info.SegmentPath)-4] + suffix)
		if err != nil {
			t.Fatalf("read incremental %s: %v", suffix, err)
		}
		if len(referenceBytes) != len(incrementalBytes) {
			t.Fatalf("%s length differs: reference %d, incremental %d", suffix, len(referenceBytes), len(incrementalBytes))
		}
		if !bytesEqual(referenceBytes, incrementalBytes) {
			t.Fatalf("%s bytes differ", suffix)
		}
	}
}

func bytesEqual(left []byte, right []byte) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
