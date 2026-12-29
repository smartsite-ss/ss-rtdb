// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

import (
	"testing"
)

func TestFormatV2HeaderMagic(t *testing.T) {
	headerBytes := EncodeHeader(Header{Version: FormatVersionV2, Flags: 0, Date: 20261220, CreatedAt: 1796428800000})
	if string(headerBytes[:8]) != SegmentMagicV2 {
		t.Fatalf("v2 magic = %q, want %q", string(headerBytes[:8]), SegmentMagicV2)
	}
	parsed, err := ParseHeader(headerBytes)
	if err != nil {
		t.Fatalf("parse v2 header: %v", err)
	}
	if parsed.Version != FormatVersionV2 {
		t.Fatalf("parsed version = %d, want %d", parsed.Version, FormatVersionV2)
	}
	mismatched := make([]byte, len(headerBytes))
	copy(mismatched, headerBytes)
	copy(mismatched[:8], SegmentMagicV1)
	if _, err := ParseHeader(mismatched); err == nil {
		t.Fatal("a v1 magic with version 2 must be rejected")
	}
}

func TestFormatV2SparseQualitySection(t *testing.T) {
	qualities := make([]uint8, 100)
	qualities[10] = 0x40
	qualities[99] = 0x51

	dense, sparse := EncodeQualitySection(qualities, FormatVersion)
	if sparse || len(dense) != 100 {
		t.Fatalf("v1 quality section = (%d bytes, sparse=%t), want (100, false)", len(dense), sparse)
	}
	decoded, err := DecodeQualitySection(dense, 100, false)
	if err != nil || !equalBytes(decoded, qualities) {
		t.Fatalf("dense round trip failed: %v", err)
	}

	section, sparse := EncodeQualitySection(qualities, FormatVersionV2)
	if !sparse || len(section) != 4+2*5 {
		t.Fatalf("v2 quality section = (%d bytes, sparse=%t), want (%d, true)", len(section), sparse, 4+2*5)
	}
	decoded, err = DecodeQualitySection(section, 100, true)
	if err != nil || !equalBytes(decoded, qualities) {
		t.Fatalf("sparse round trip failed: %v", err)
	}

	allGood := make([]uint8, 100)
	if bytes, _ := EncodeQualitySection(allGood, FormatVersionV2); bytes != nil {
		t.Fatalf("all-good section must be omitted, got %d bytes", len(bytes))
	}

	small := []uint8{0, 0x40, 0, 0x51, 0}
	if section, sparse := EncodeQualitySection(small, FormatVersionV2); sparse || len(section) != 5 {
		t.Fatalf("small quality section = (%d bytes, sparse=%t), want dense 5 bytes", len(section), sparse)
	}

	if _, err := DecodeQualitySection(section[:len(section)-1], 100, true); err == nil {
		t.Fatal("truncated sparse section must be rejected")
	}
}

func TestFormatV2DictionaryIndexRegion(t *testing.T) {
	names := []string{"plant.a", "plant.b", "plant.a", "plant.c", "plant.b"}
	entries := make([]IndexEntry, len(names))
	for index, name := range names {
		entries[index] = IndexEntry{
			MetricName:   name,
			Offset:       uint64(32 + index*128),
			Length:       96,
			PointCount:   uint32(10 + index),
			TimestampMin: 1796428800000 + int64(index)*1000,
			TimestampMax: 1796428809000 + int64(index)*1000,
		}
	}
	region, err := EncodeIndexRegionVersion(entries, FormatVersionV2)
	if err != nil {
		t.Fatalf("encode v2 index: %v", err)
	}
	v1Region, err := EncodeIndexRegionVersion(entries, FormatVersion)
	if err != nil {
		t.Fatalf("encode v1 index: %v", err)
	}
	if len(region) >= len(v1Region) {
		t.Fatalf("v2 index (%d bytes) must be smaller than v1 (%d bytes)", len(region), len(v1Region))
	}
	parsed, err := ParseIndexRegionVersion(region, 0, len(region), FormatVersionV2)
	if err != nil {
		t.Fatalf("parse v2 index: %v", err)
	}
	if len(parsed) != len(entries) {
		t.Fatalf("entry count = %d, want %d", len(parsed), len(entries))
	}
	for index := range entries {
		if parsed[index] != entries[index] {
			t.Fatalf("entry %d = %+v, want %+v", index, parsed[index], entries[index])
		}
	}
	metricNames, err := ParseIndexMetricNamesVersion(region, 0, len(region), FormatVersionV2)
	if err != nil {
		t.Fatalf("parse v2 metric names: %v", err)
	}
	for index, name := range names {
		if metricNames[index] != name {
			t.Fatalf("metric name %d = %q, want %q", index, metricNames[index], name)
		}
	}
	if _, err := ParseIndexRegionVersion(region, 0, len(region)-1, FormatVersionV2); err == nil {
		t.Fatal("truncated v2 index region must be rejected")
	}
}

func equalBytes(left []uint8, right []uint8) bool {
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
