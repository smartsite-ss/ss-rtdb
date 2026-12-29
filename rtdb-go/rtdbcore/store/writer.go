// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package store writes format-version-1 segments. It is the counterpart of the read path in
// package format: the same blocks must be readable by both runtimes, which is verified by the
// shared fixture rtdb-go/rtdbcore/store/testdata/go-written.json.
package store

import (
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/codec"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// DefaultSegmentMaxBytes is the soft segment roll threshold (config storage.segment.maxBytes).
const DefaultSegmentMaxBytes int64 = 209_715_200

// MetricNameMaxBytes is the write-path metric name limit (UTF-8 bytes).
const MetricNameMaxBytes = 512

var databaseNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)

// Block is one block to persist: all points share the metric, the value type and the local day.
type Block struct {
	MetricName string
	ValueType  codec.ValueType
	Timestamps []int64
	Values     codec.Values
	// Quality is optional; when it holds at least one non-zero value the block carries a quality array.
	Quality []uint8
	// Backfill marks a block that contains at least one out-of-order point (timestamp earlier than the
	// metric's high-water mark when accepted); sets BlockFlagBackfill and the segment header bit.
	Backfill bool
	// ReceivedMin/ReceivedMax are optional; both must be set to write the receive-time window.
	ReceivedMin *int64
	ReceivedMax *int64
}

// Options configures one multi-segment write.
type Options struct {
	DataDir       string
	Database      string
	Date          uint32
	CreatedAt     int64
	StartSequence int
	// MaxBytes is the segment roll threshold; <= 0 falls back to DefaultSegmentMaxBytes.
	MaxBytes int64
	// FormatVersion selects the written segment format (0 or 1 = v1 default, 2 = v2 opt-in).
	FormatVersion uint16
}

// SegmentInfo describes one written segment.
type SegmentInfo struct {
	Date        uint32
	Sequence    int
	SegmentPath string
	IndexPath   string
	Bytes       int
	IndexBytes  int
	BlockCount  int
}

// Result is the outcome of a multi-segment write.
type Result struct {
	Segments []SegmentInfo
}

type encodedBlock struct {
	bytes []byte
	entry format.IndexEntry
	// segmentFlags are the header flag bits this block contributes (bit0 = whole-block zlib).
	segmentFlags uint16
}

// WriteSegments encodes the blocks, packs them into as many sealed segments as MaxBytes requires and
// writes each segment together with its `.idx` mirror. Every segment is written with tmp + rename.
func WriteSegments(options Options, blocks []Block) (Result, error) {
	if !databaseNamePattern.MatchString(options.Database) {
		return Result{}, fmt.Errorf("store: invalid database name %q", options.Database)
	}
	if options.DataDir == "" {
		return Result{}, fmt.Errorf("store: data directory must not be empty")
	}
	if options.Date == 0 {
		return Result{}, fmt.Errorf("store: date must be a yyyyMMdd number")
	}
	if options.StartSequence < 1 || options.StartSequence > format.MaxSegmentSequence {
		return Result{}, fmt.Errorf("store: start sequence out of range (1..%d): %d", format.MaxSegmentSequence, options.StartSequence)
	}
	if len(blocks) == 0 {
		return Result{}, fmt.Errorf("store: at least one block is required")
	}
	maxBytes := options.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultSegmentMaxBytes
	}
	createdAt := options.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().UnixMilli()
	}
	formatVersion := options.FormatVersion
	if formatVersion == 0 {
		formatVersion = format.FormatVersion
	}
	if formatVersion != format.FormatVersion && formatVersion != format.FormatVersionV2 {
		return Result{}, fmt.Errorf("store: unsupported format version %d", formatVersion)
	}

	encoded := make([]encodedBlock, len(blocks))
	for index, block := range blocks {
		value, err := encodeBlock(block, formatVersion)
		if err != nil {
			return Result{}, fmt.Errorf("store: block %d (%q): %w", index, block.MetricName, err)
		}
		encoded[index] = value
	}

	dayDirectory := filepath.Join(options.DataDir, options.Database, fmt.Sprintf("%08d", options.Date))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		return Result{}, fmt.Errorf("store: create day directory %s: %w", dayDirectory, err)
	}

	result := Result{Segments: make([]SegmentInfo, 0, 1)}
	sequence := options.StartSequence
	cursor := 0
	for cursor < len(encoded) {
		end := cursor
		// The roll threshold mirrors the reference writer: it compares the segment header plus the block
		// bytes only (Footer and index entries are not counted), and it stops rolling once the day reaches
		// the 999-sequence format limit instead of failing, so an oversized tail segment is preferred over
		// losing data.
		blockBytes := int64(format.SegmentHeaderSize)
		for end < len(encoded) {
			blockLength := int64(len(encoded[end].bytes))
			if end > cursor && sequence < format.MaxSegmentSequence && blockBytes+blockLength > maxBytes {
				break
			}
			blockBytes += blockLength
			end++
		}
		if end == cursor {
			return Result{}, fmt.Errorf("store: block %d exceeds the segment size limit", cursor)
		}

		fileBytes, indexBytes := assembleSegment(encoded[cursor:end], options.Date, createdAt, formatVersion)
		segmentPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-%03d.seg", options.Date, sequence))
		indexPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-%03d.idx", options.Date, sequence))
		if _, err := os.Stat(segmentPath); err == nil {
			return Result{}, fmt.Errorf("store: segment already exists: %s", segmentPath)
		}
		if formatVersion == format.FormatVersion {
			if err := writeFileAtomic(indexPath, indexBytes); err != nil {
				return Result{}, err
			}
		}
		if err := writeFileAtomic(segmentPath, fileBytes); err != nil {
			return Result{}, err
		}
		result.Segments = append(result.Segments, SegmentInfo{
			Date:        options.Date,
			Sequence:    sequence,
			SegmentPath: segmentPath,
			IndexPath:   indexPath,
			Bytes:       len(fileBytes),
			IndexBytes:  len(indexBytes),
			BlockCount:  end - cursor,
		})
		sequence++
		cursor = end
	}
	return result, nil
}

// BuildSegmentBytes encodes one sealed v1 segment in memory (header, blocks, footer, index region)
// and returns the file bytes together with the `.idx` mirror bytes.
func BuildSegmentBytes(blocks []Block, date uint32, createdAt int64) ([]byte, []byte, error) {
	return BuildSegmentBytesVersion(blocks, date, createdAt, format.FormatVersion)
}

// BuildSegmentBytesVersion encodes one sealed segment of the given format version in memory. For
// v2 the second return value is empty (no `.idx` mirror is written).
func BuildSegmentBytesVersion(blocks []Block, date uint32, createdAt int64, formatVersion uint16) ([]byte, []byte, error) {
	if date == 0 {
		return nil, nil, fmt.Errorf("store: date must be a yyyyMMdd number")
	}
	if len(blocks) == 0 {
		return nil, nil, fmt.Errorf("store: at least one block is required")
	}
	if formatVersion == 0 {
		formatVersion = format.FormatVersion
	}
	if formatVersion != format.FormatVersion && formatVersion != format.FormatVersionV2 {
		return nil, nil, fmt.Errorf("store: unsupported format version %d", formatVersion)
	}
	encoded := make([]encodedBlock, len(blocks))
	for index, block := range blocks {
		value, err := encodeBlock(block, formatVersion)
		if err != nil {
			return nil, nil, fmt.Errorf("store: block %d (%q): %w", index, block.MetricName, err)
		}
		encoded[index] = value
	}
	fileBytes, indexBytes := assembleSegment(encoded, date, createdAt, formatVersion)
	return fileBytes, indexBytes, nil
}

func assembleSegment(blocks []encodedBlock, date uint32, createdAt int64, formatVersion uint16) ([]byte, []byte) {
	headerFlags := uint16(0)
	for _, block := range blocks {
		headerFlags |= block.segmentFlags
		if block.segmentFlags&format.SegmentFlagHasBackfillBlock != 0 {
			headerFlags |= format.SegmentFlagHasBackfillBlock
		}
	}
	entries := make([]format.IndexEntry, len(blocks))
	offset := int64(format.SegmentHeaderSize)
	total := int64(format.SegmentHeaderSize)
	for index, block := range blocks {
		entry := block.entry
		entry.Offset = uint64(offset)
		entry.Length = uint64(len(block.bytes))
		entries[index] = entry
		offset += int64(len(block.bytes))
		total += int64(len(block.bytes))
	}
	headerBytes := format.EncodeHeader(format.Header{
		Version:   formatVersion,
		Flags:     headerFlags,
		Date:      date,
		CreatedAt: createdAt,
	})
	indexBytes, err := format.EncodeIndexRegionVersion(entries, formatVersion)
	if err != nil {
		// Metric lengths are validated in encodeBlock, so this cannot fail for assembled segments.
		panic(fmt.Sprintf("store: encode index region: %v", err))
	}
	footerBytes, err := format.EncodeFooter(headerBytes, total+format.SegmentFooterSize)
	if err != nil {
		panic(fmt.Sprintf("store: encode footer: %v", err))
	}

	out := make([]byte, 0, int(total)+format.SegmentFooterSize+len(indexBytes))
	out = append(out, headerBytes...)
	for _, block := range blocks {
		out = append(out, block.bytes...)
	}
	out = append(out, footerBytes...)
	out = append(out, indexBytes...)
	if formatVersion == format.FormatVersionV2 {
		return out, nil
	}
	return out, indexBytes
}

func encodeBlock(block Block, formatVersion uint16) (encodedBlock, error) {
	if len(block.MetricName) < 1 || len(block.MetricName) > MetricNameMaxBytes {
		return encodedBlock{}, fmt.Errorf("metric name must be 1..%d UTF-8 bytes (got %d)", MetricNameMaxBytes, len(block.MetricName))
	}
	count := len(block.Timestamps)
	if count == 0 {
		return encodedBlock{}, fmt.Errorf("a block needs at least one point")
	}
	if valueCount(block.Values) != count {
		return encodedBlock{}, fmt.Errorf("timestamp count %d does not match the %d values", count, valueCount(block.Values))
	}
	for index := 1; index < count; index++ {
		if block.Timestamps[index] < block.Timestamps[index-1] {
			return encodedBlock{}, fmt.Errorf("timestamps must be non-decreasing (index=%d)", index)
		}
	}
	if block.Quality != nil && len(block.Quality) != count {
		return encodedBlock{}, fmt.Errorf("quality length %d does not match %d points", len(block.Quality), count)
	}
	if (block.ReceivedMin == nil) != (block.ReceivedMax == nil) {
		return encodedBlock{}, fmt.Errorf("ReceivedMin and ReceivedMax must be set together")
	}
	if block.ReceivedMin != nil && (*block.ReceivedMin <= 0 || *block.ReceivedMin > *block.ReceivedMax) {
		return encodedBlock{}, fmt.Errorf("receive window is invalid (%d..%d)", *block.ReceivedMin, *block.ReceivedMax)
	}

	timestampPayload, err := codec.EncodeTimestamps(block.Timestamps)
	if err != nil {
		return encodedBlock{}, err
	}
	values, err := codec.EncodeValuesAuto(block.Values)
	if err != nil {
		return encodedBlock{}, err
	}

	data := make([]byte, 0, len(timestampPayload)+len(values.Payload)+count+format.BlockReceivedWindowSize)
	data = append(data, timestampPayload...)
	data = append(data, values.Payload...)

	flags := uint16(0)
	if block.Backfill {
		flags |= format.BlockFlagBackfill
	}
	reserved := uint16(0)
	if block.Quality != nil {
		qualitySection, sparse := format.EncodeQualitySection(block.Quality, formatVersion)
		if qualitySection != nil {
			flags |= format.BlockFlagQualityPresent
			if sparse {
				flags |= format.BlockFlagQualitySparse
				reserved = uint16(len(qualitySection))
			}
			data = append(data, qualitySection...)
		}
	}
	if block.ReceivedMin != nil {
		flags |= format.BlockFlagReceivedTime
		var window [16]byte
		putInt64LittleEndian(window[0:], *block.ReceivedMin)
		putInt64LittleEndian(window[8:], *block.ReceivedMax)
		data = append(data, window[:]...)
	}

	headerBytes, err := format.EncodeBlockHeader(format.BlockHeader{
		MetricName:         block.MetricName,
		PointCount:         uint32(count),
		ValueType:          block.ValueType,
		TimestampCodecID:   codec.TimestampCodecID,
		ValueCodecID:       values.CodecID,
		TimestampRawLength: uint32(len(timestampPayload)),
		ValueRawLength:     uint32(len(values.Payload)),
		TimestampMin:       block.Timestamps[0],
		TimestampMax:       block.Timestamps[count-1],
		Flags:              flags,
		Reserved:           reserved,
		CRC32:              crc32.ChecksumIEEE(data),
	})
	if err != nil {
		return encodedBlock{}, err
	}

	return encodedBlock{
		bytes: append(headerBytes, data...),
		entry: format.IndexEntry{
			MetricName:   block.MetricName,
			PointCount:   uint32(count),
			TimestampMin: block.Timestamps[0],
			TimestampMax: block.Timestamps[count-1],
		},
		segmentFlags: func() uint16 {
			segmentFlags := uint16(0)
			if values.CodecID == codec.ZlibWrapCodecID {
				segmentFlags |= format.SegmentFlagZlibBlock
			}
			if block.Backfill {
				segmentFlags |= format.SegmentFlagHasBackfillBlock
			}
			return segmentFlags
		}(),
	}, nil
}

func valueCount(values codec.Values) int {
	switch values.Type {
	case codec.TypeFloat64:
		return len(values.F64)
	case codec.TypeInt64:
		return len(values.I64)
	case codec.TypeBool:
		return len(values.Bool)
	case codec.TypeString:
		return len(values.Str)
	default:
		return -1
	}
}

func putInt64LittleEndian(target []byte, value int64) {
	unsigned := uint64(value)
	for shift := 0; shift < 64; shift += 8 {
		target[shift/8] = byte(unsigned >> uint(shift))
	}
}

func writeFileAtomic(path string, data []byte) error {
	temporaryPath := path + ".tmp"
	file, err := os.OpenFile(temporaryPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("store: create %s: %w", temporaryPath, err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("store: write %s: %w", temporaryPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("store: fsync %s: %w", temporaryPath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("store: close %s: %w", temporaryPath, err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("store: rename %s: %w", path, err)
	}
	return nil
}
