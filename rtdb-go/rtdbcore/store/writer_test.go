// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/codec"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

const fixtureDirectory = "../../../spec/fixtures"

type fixturePoint struct {
	Timestamp int64           `json:"t"`
	Value     json.RawMessage `json:"v"`
	Quality   *uint8          `json:"q"`
}

type segmentFixture struct {
	Date     uint32 `json:"date"`
	FileHex  string `json:"fileHex"`
	IndexHex string `json:"indexHex"`
	Header   struct {
		Version   uint16 `json:"version"`
		Flags     uint16 `json:"flags"`
		Date      uint32 `json:"date"`
		CreatedAt int64  `json:"createdAt"`
	} `json:"header"`
	Blocks []struct {
		Offset         int64  `json:"offset"`
		Length         int64  `json:"length"`
		MetricName     string `json:"metricName"`
		ValueType      uint8  `json:"valueType"`
		ValueCodecID   uint8  `json:"valueCodecId"`
		PointCount     int    `json:"pointCount"`
		Quality        []byte `json:"quality"`
		ReceivedWindow *struct {
			Min int64 `json:"min"`
			Max int64 `json:"max"`
		} `json:"receivedWindow"`
	} `json:"blocks"`
	ExpectedPoints []struct {
		MetricName string         `json:"metricName"`
		ValueType  uint8          `json:"valueType"`
		Points     []fixturePoint `json:"points"`
	} `json:"expectedPoints"`
}

func loadFixture(t *testing.T, relativePath string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtureDirectory, relativePath))
	if err != nil {
		t.Fatalf("read fixture %s: %v", relativePath, err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("parse fixture %s: %v", relativePath, err)
	}
}

func decodeHex(t *testing.T, value string) []byte {
	t.Helper()
	payload, err := hex.DecodeString(value)
	if err != nil {
		t.Fatalf("decode hex payload: %v", err)
	}
	return payload
}

func fixtureValues(t *testing.T, valueType codec.ValueType, points []fixturePoint) codec.Values {
	t.Helper()
	values := codec.Values{Type: valueType}
	for index, point := range points {
		switch valueType {
		case codec.TypeFloat64:
			var number float64
			if err := json.Unmarshal(point.Value, &number); err != nil {
				t.Fatalf("point %d: f64 value: %v", index, err)
			}
			values.F64 = append(values.F64, number)
		case codec.TypeInt64:
			var text string
			if err := json.Unmarshal(point.Value, &text); err != nil {
				t.Fatalf("point %d: i64 value: %v", index, err)
			}
			number, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				t.Fatalf("point %d: i64 literal %q: %v", index, text, err)
			}
			values.I64 = append(values.I64, number)
		case codec.TypeBool:
			var flag bool
			if err := json.Unmarshal(point.Value, &flag); err != nil {
				t.Fatalf("point %d: bool value: %v", index, err)
			}
			values.Bool = append(values.Bool, flag)
		case codec.TypeString:
			var text string
			if err := json.Unmarshal(point.Value, &text); err != nil {
				t.Fatalf("point %d: string value: %v", index, err)
			}
			values.Str = append(values.Str, text)
		default:
			t.Fatalf("point %d: unknown value type %d", index, valueType)
		}
	}
	return values
}

func fixtureBlocks(t *testing.T, fixture *segmentFixture) []Block {
	t.Helper()
	if len(fixture.Blocks) != len(fixture.ExpectedPoints) {
		t.Fatalf("fixture blocks=%d points=%d", len(fixture.Blocks), len(fixture.ExpectedPoints))
	}
	blocks := make([]Block, len(fixture.Blocks))
	for index, meta := range fixture.Blocks {
		points := fixture.ExpectedPoints[index]
		timestamps := make([]int64, len(points.Points))
		for pointIndex, point := range points.Points {
			timestamps[pointIndex] = point.Timestamp
		}
		block := Block{
			MetricName: meta.MetricName,
			ValueType:  codec.ValueType(meta.ValueType),
			Timestamps: timestamps,
			Values:     fixtureValues(t, codec.ValueType(meta.ValueType), points.Points),
			Quality:    meta.Quality,
		}
		if meta.ReceivedWindow != nil {
			min := meta.ReceivedWindow.Min
			max := meta.ReceivedWindow.Max
			block.ReceivedMin = &min
			block.ReceivedMax = &max
		}
		blocks[index] = block
	}
	return blocks
}

func TestBuildSegmentBytesMatchesSpecFixture(t *testing.T) {
	var fixture segmentFixture
	loadFixture(t, "segment/basic.json", &fixture)
	referenceFile := decodeHex(t, fixture.FileHex)
	referenceIndex := decodeHex(t, fixture.IndexHex)

	fileBytes, indexBytes, err := BuildSegmentBytes(fixtureBlocks(t, &fixture), fixture.Date, fixture.Header.CreatedAt)
	if err != nil {
		t.Fatalf("build segment: %v", err)
	}

	header, err := format.ParseHeader(fileBytes)
	if err != nil {
		t.Fatalf("parse written header: %v", err)
	}
	if header.Version != fixture.Header.Version || header.Date != fixture.Date || header.CreatedAt != fixture.Header.CreatedAt {
		t.Errorf("header = %+v, want version=%d date=%d createdAt=%d",
			header, fixture.Header.Version, fixture.Date, fixture.Header.CreatedAt)
	}

	// Block bytes must be identical whenever the reference block used a codec with a deterministic
	// output. Whole-block zlib (codec 4) is exempt: the deflate implementation may emit a different
	// stream for the same input, so that block is only required to decode to the same points.
	cursor := int64(format.SegmentHeaderSize)
	for index, meta := range fixture.Blocks {
		parsed, ok := format.TryParseBlockHeader(fileBytes, int(cursor), len(fileBytes))
		if !ok {
			t.Fatalf("block %d: written block header is not parseable at offset %d", index, cursor)
		}
		written := fileBytes[parsed.Offset : parsed.Offset+parsed.TotalLength]
		if meta.ValueCodecID != codec.ZlibWrapCodecID {
			referenceBlock := referenceFile[meta.Offset : meta.Offset+meta.Length]
			if !bytes.Equal(written, referenceBlock) {
				t.Errorf("block %d (%s): %d written bytes differ from the %d reference bytes",
					index, meta.MetricName, len(written), len(referenceBlock))
			}
		}
		if parsed.MetricName != meta.MetricName {
			t.Errorf("block %d: metric = %q, want %q", index, parsed.MetricName, meta.MetricName)
		}
		cursor += parsed.TotalLength
	}

	// The index region is derived from the entries, so it must match once the block lengths match.
	if len(indexBytes) != len(referenceIndex) {
		t.Fatalf("index region = %d bytes, want %d", len(indexBytes), len(referenceIndex))
	}

	segment, err := format.ParseSegment(fileBytes, indexBytes)
	if err != nil {
		t.Fatalf("parse written segment: %v", err)
	}
	if len(segment.Blocks) != len(fixture.Blocks) {
		t.Fatalf("block count = %d, want %d", len(segment.Blocks), len(fixture.Blocks))
	}
	// Bit0 must be set exactly when a block is zlib wrapped; the reference fixture sets it because its
	// int64 block compressed smaller than the direct encoding there.
	expectedFlags := uint16(0)
	for _, block := range segment.Blocks {
		if block.ValueCodecID == codec.ZlibWrapCodecID {
			expectedFlags |= format.SegmentFlagZlibBlock
		}
	}
	if header.Flags != expectedFlags {
		t.Errorf("header flags = %#x, want %#x", header.Flags, expectedFlags)
	}
	assertPoints(t, segment, fileBytes, &fixture)
}

func assertPoints(t *testing.T, segment *format.Segment, fileBytes []byte, fixture *segmentFixture) {
	t.Helper()
	for index, expected := range fixture.ExpectedPoints {
		header := segment.Blocks[index]
		timestamps, values, quality, err := format.DecodeBlock(fileBytes, &header)
		if err != nil {
			t.Fatalf("block %d (%s): decode: %v", index, expected.MetricName, err)
		}
		if header.MetricName != expected.MetricName {
			t.Errorf("block %d: metric = %q, want %q", index, header.MetricName, expected.MetricName)
		}
		if len(timestamps) != len(expected.Points) {
			t.Fatalf("block %d (%s): %d points, want %d", index, expected.MetricName, len(timestamps), len(expected.Points))
		}
		for pointIndex, point := range expected.Points {
			if timestamps[pointIndex] != point.Timestamp {
				t.Errorf("block %d point %d: timestamp = %d, want %d", index, pointIndex, timestamps[pointIndex], point.Timestamp)
			}
			if point.Quality != nil && quality[pointIndex] != *point.Quality {
				t.Errorf("block %d point %d: quality = %d, want %d", index, pointIndex, quality[pointIndex], *point.Quality)
			}
		}
		expectedValues := fixtureValues(t, codec.ValueType(expected.ValueType), expected.Points)
		if !reflect.DeepEqual(values, expectedValues) {
			t.Errorf("block %d (%s): decoded values differ from the fixture", index, expected.MetricName)
		}
	}
}

func TestWriteSegmentsRollsAtMaxBytes(t *testing.T) {
	dataDir := t.TempDir()
	blocks := make([]Block, 0, 3)
	for index := 0; index < 3; index++ {
		blocks = append(blocks, Block{
			MetricName: fmt.Sprintf("roll.metric.%d", index),
			ValueType:  codec.TypeInt64,
			Timestamps: []int64{1796428800000 + int64(index)*1000},
			Values:     codec.Values{Type: codec.TypeInt64, I64: []int64{int64(index)}},
		})
	}
	result, err := WriteSegments(Options{
		DataDir:       dataDir,
		Database:      "roll_db",
		Date:          20261205,
		CreatedAt:     1796428800000,
		StartSequence: 7,
		MaxBytes:      int64(format.SegmentHeaderSize + format.SegmentFooterSize + 60),
	}, blocks)
	if err != nil {
		t.Fatalf("write segments: %v", err)
	}
	if len(result.Segments) != 3 {
		t.Fatalf("segments = %d, want 3", len(result.Segments))
	}
	for index, segment := range result.Segments {
		if segment.Sequence != 7+index {
			t.Errorf("segment %d: sequence = %d, want %d", index, segment.Sequence, 7+index)
		}
		written, err := os.ReadFile(segment.SegmentPath)
		if err != nil {
			t.Fatalf("read %s: %v", segment.SegmentPath, err)
		}
		indexBytes, err := os.ReadFile(segment.IndexPath)
		if err != nil {
			t.Fatalf("read %s: %v", segment.IndexPath, err)
		}
		parsed, err := format.ParseSegment(written, indexBytes)
		if err != nil {
			t.Fatalf("segment %d: parse: %v", index, err)
		}
		if len(parsed.Blocks) != 1 {
			t.Errorf("segment %d: blocks = %d, want 1", index, len(parsed.Blocks))
		}
	}
}

func TestWriteSegmentsStopsRollingAtSequenceLimit(t *testing.T) {
	dataDir := t.TempDir()
	blocks := make([]Block, 0, 2)
	for index := 0; index < 2; index++ {
		blocks = append(blocks, Block{
			MetricName: fmt.Sprintf("limit.metric.%d", index),
			ValueType:  codec.TypeBool,
			Timestamps: []int64{1796428800000 + int64(index)*1000},
			Values:     codec.Values{Type: codec.TypeBool, Bool: []bool{true}},
		})
	}
	// A tiny threshold would normally roll, but sequence 999 is the format limit: keep appending.
	result, err := WriteSegments(Options{
		DataDir:       dataDir,
		Database:      "limit_db",
		Date:          20261205,
		CreatedAt:     1796428800000,
		StartSequence: format.MaxSegmentSequence,
		MaxBytes:      1,
	}, blocks)
	if err != nil {
		t.Fatalf("write segments: %v", err)
	}
	if len(result.Segments) != 1 {
		t.Fatalf("segments = %d, want 1 (rolling must stop at sequence %d)", len(result.Segments), format.MaxSegmentSequence)
	}
	if result.Segments[0].BlockCount != 2 {
		t.Errorf("blocks = %d, want 2", result.Segments[0].BlockCount)
	}
}

func TestWriteSegmentsRefusesExistingSegment(t *testing.T) {
	dataDir := t.TempDir()
	options := Options{
		DataDir:       dataDir,
		Database:      "dup_db",
		Date:          20261205,
		CreatedAt:     1796428800000,
		StartSequence: 1,
	}
	blocks := []Block{{
		MetricName: "dup.metric",
		ValueType:  codec.TypeFloat64,
		Timestamps: []int64{1796428800000},
		Values:     codec.Values{Type: codec.TypeFloat64, F64: []float64{1.5}},
	}}
	if _, err := WriteSegments(options, blocks); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if _, err := WriteSegments(options, blocks); err == nil {
		t.Fatal("expected the second write to refuse the existing segment")
	}
}

func TestEncodeBlockValidatesInput(t *testing.T) {
	cases := []struct {
		name  string
		block Block
	}{
		{name: "empty metric", block: Block{ValueType: codec.TypeFloat64, Timestamps: []int64{1}, Values: codec.Values{Type: codec.TypeFloat64, F64: []float64{1}}}},
		{name: "no points", block: Block{MetricName: "m", ValueType: codec.TypeFloat64}},
		{name: "count mismatch", block: Block{MetricName: "m", ValueType: codec.TypeFloat64, Timestamps: []int64{1, 2}, Values: codec.Values{Type: codec.TypeFloat64, F64: []float64{1}}}},
		{name: "decreasing timestamps", block: Block{MetricName: "m", ValueType: codec.TypeFloat64, Timestamps: []int64{2, 1}, Values: codec.Values{Type: codec.TypeFloat64, F64: []float64{1, 2}}}},
		{name: "quality length", block: Block{MetricName: "m", ValueType: codec.TypeFloat64, Timestamps: []int64{1}, Values: codec.Values{Type: codec.TypeFloat64, F64: []float64{1}}, Quality: []uint8{0, 0}}},
		{name: "half receive window", block: Block{MetricName: "m", ValueType: codec.TypeFloat64, Timestamps: []int64{1}, Values: codec.Values{Type: codec.TypeFloat64, F64: []float64{1}}, ReceivedMin: pointerTo(int64(1))}},
	}
	for _, testCase := range cases {
		if _, err := encodeBlock(testCase.block, format.FormatVersion); err == nil {
			t.Errorf("%s: expected an error", testCase.name)
		}
	}
}

func pointerTo[T any](value T) *T {
	return &value
}

func TestWriteSegmentsValidatesOptions(t *testing.T) {
	base := Options{DataDir: t.TempDir(), Database: "valid_db", Date: 20261205, StartSequence: 1}
	validBlock := []Block{{
		MetricName: "m",
		ValueType:  codec.TypeBool,
		Timestamps: []int64{1796428800000},
		Values:     codec.Values{Type: codec.TypeBool, Bool: []bool{true}},
	}}
	cases := map[string]func(*Options) []Block{
		"empty data dir": func(options *Options) []Block { options.DataDir = ""; return validBlock },
		"bad database":   func(options *Options) []Block { options.Database = "1bad"; return validBlock },
		"missing date":   func(options *Options) []Block { options.Date = 0; return validBlock },
		"bad sequence":   func(options *Options) []Block { options.StartSequence = 0; return validBlock },
		"no blocks":      func(options *Options) []Block { return nil },
	}
	for name, mutate := range cases {
		options := base
		options.DataDir = t.TempDir()
		blocks := mutate(&options)
		if _, err := WriteSegments(options, blocks); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
