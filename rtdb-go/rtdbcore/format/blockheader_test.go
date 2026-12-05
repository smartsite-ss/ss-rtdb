// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

import "testing"

// TestParseBlockHeaderPrefixMatchesFullParse checks that the bounded prefix parse (used by index
// scans) reports the same layout fields as the full block parse.
func TestParseBlockHeaderPrefixMatchesFullParse(t *testing.T) {
	var fixture segmentFixture
	loadFixture(t, "segment/basic.json", &fixture)
	fileBytes := decodeHex(t, fixture.FileHex)

	for _, block := range fixture.Blocks {
		offset := int(block.Offset)
		full, ok := TryParseBlockHeader(fileBytes, offset, len(fileBytes))
		if !ok {
			t.Fatalf("full parse failed at block offset %d", block.Offset)
		}
		prefix, ok := ParseBlockHeaderPrefix(fileBytes, offset, len(fileBytes))
		if !ok {
			t.Fatalf("prefix parse failed at block offset %d", block.Offset)
		}
		if prefix.MetricName != full.MetricName || prefix.ValueType != full.ValueType ||
			prefix.PointCount != full.PointCount || prefix.TimestampMin != full.TimestampMin ||
			prefix.TimestampMax != full.TimestampMax || prefix.TotalLength != full.TotalLength ||
			prefix.Flags != full.Flags || prefix.Offset != full.Offset {
			t.Fatalf("prefix %+v differs from full %+v", prefix, full)
		}
		if prefix.ReceivedMin != nil || prefix.ReceivedMax != nil {
			t.Fatalf("prefix parse must not read the receive window: %+v", prefix)
		}
		if prefix.TotalLength != block.Length {
			t.Fatalf("prefix total length = %d, fixture says %d", prefix.TotalLength, block.Length)
		}
	}
}

// TestParseBlockHeaderPrefixNeedsOnlyTheHeader shows why scans read a bounded prefix: the full
// parse requires the whole block (quality array and receive window), the prefix does not.
func TestParseBlockHeaderPrefixNeedsOnlyTheHeader(t *testing.T) {
	var fixture segmentFixture
	loadFixture(t, "segment/basic.json", &fixture)
	fileBytes := decodeHex(t, fixture.FileHex)
	block := fixture.Blocks[0]
	offset := int(block.Offset)
	headerLength := BlockHeaderFixedSize + len(block.MetricName)

	prefix, ok := ParseBlockHeaderPrefix(fileBytes[:offset+headerLength], offset, offset+headerLength)
	if !ok {
		t.Fatal("prefix parse failed with only the header available")
	}
	if prefix.MetricName != block.MetricName {
		t.Fatalf("metric = %q, want %q", prefix.MetricName, block.MetricName)
	}
	if _, ok := TryParseBlockHeader(fileBytes[:offset+headerLength], offset, offset+headerLength); ok {
		t.Fatal("full parse must fail when the block body is missing")
	}
}

func TestParseBlockHeaderPrefixRejectsGarbage(t *testing.T) {
	garbage := make([]byte, 64)
	if _, ok := ParseBlockHeaderPrefix(garbage, 0, len(garbage)); ok {
		t.Fatal("zeroed bytes must not parse as a block header")
	}
	if _, ok := ParseBlockHeaderPrefix(garbage, -1, len(garbage)); ok {
		t.Fatal("negative offset must not parse")
	}
	if _, ok := ParseBlockHeaderPrefix(garbage, 0, 8); ok {
		t.Fatal("a shorter limit than the fixed header must not parse")
	}
}
