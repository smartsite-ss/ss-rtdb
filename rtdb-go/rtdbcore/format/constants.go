// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

// SegmentMagic is the 8-byte ASCII magic at the start of every segment file.
const SegmentMagic = "SSRTDB01"

// FormatVersion is the only segment format version this implementation accepts.
const FormatVersion uint16 = 1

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
	BlockFlagReceivedTime   uint16 = 8
	// blockFlagMask is the union of the defined block flag bits.
	blockFlagMask uint16 = BlockFlagBackfill | BlockFlagQualityPresent | BlockFlagReceivedTime
)
