// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

// SegmentMagicV1 is the 8-byte ASCII magic of format version 1 segment files.
const SegmentMagicV1 = "SSRTDB01"

// SegmentMagicV2 is the 8-byte ASCII magic of format version 2 segment files.
const SegmentMagicV2 = "SSRTDB02"

// SegmentMagic is the format version 1 magic (kept as the default reference).
const SegmentMagic = SegmentMagicV1

// FormatVersion is the default write format version.
const FormatVersion uint16 = 1

// FormatVersionV2 is the opt-in format version 2 (see spec/format/segment-v2.md).
const FormatVersionV2 uint16 = 2

// BackfillMarker is the reserved backfill segment marker (`yyyyMMdd.bfill.seg`).
const BackfillMarker = "bfill"

// DayMetricsExtension is the derived day metric inventory sidecar extension (`yyyyMMdd.metrics`).
const DayMetricsExtension = ".metrics"

// DatabaseMetricsFileName is the derived database-level metric metadata file name (`metrics.json`).
const DatabaseMetricsFileName = "metrics.json"

// Fixed structure sizes in bytes (format version 1).
const (
	SegmentHeaderSize       = 32
	SegmentFooterSize       = 16
	BlockHeaderFixedSize    = 41
	IndexEntryFixedSize     = 38
	BlockReceivedWindowSize = 16
	SegmentSequenceDigits   = 3
	MaxSegmentSequence      = 999
)

// Segment header flag bits.
const (
	SegmentFlagZlibBlock        uint16 = 1
	SegmentFlagHasBackfillBlock uint16 = 2
)

// Block flag bits.
const (
	BlockFlagBackfill       uint16 = 1
	BlockFlagQualityPresent uint16 = 4
	BlockFlagReceivedTime uint16 = 8
	// BlockFlagQualitySparse marks a v2 sparse quality section; the header Reserved field then
	// carries the quality section byte length.
	BlockFlagQualitySparse uint16 = 16
	// blockFlagMask is the union of the defined block flag bits.
	blockFlagMask uint16 = BlockFlagBackfill | BlockFlagQualityPresent | BlockFlagReceivedTime | BlockFlagQualitySparse
)
