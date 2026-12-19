// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package format implements the byte-level readers of format version 1: segment header, block
// header, footer, intra-segment index region and block payloads. The authoritative description is
// spec/format/segment-v1.md; this package is validated against spec/fixtures/segment/basic.json.
package format

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/codec"
)

// ErrNotASegment reports a file whose magic does not match.
var ErrNotASegment = errors.New("format: segment magic mismatch")

// Header is the decoded 32-byte segment header.
type Header struct {
	Version   uint16
	Flags     uint16
	Date      uint32
	CreatedAt int64
}

// BlockHeader is the decoded block header plus the derived layout fields.
type BlockHeader struct {
	Offset             int64
	MetricName         string
	MetricLength       int
	PointCount         uint32
	ValueType          codec.ValueType
	TimestampCodecID   uint8
	ValueCodecID       uint8
	TimestampRawLength uint32
	ValueRawLength     uint32
	TimestampMin       int64
	TimestampMax       int64
	Flags              uint16
	CRC32              uint32
	TotalLength        int64
	ReceivedMin        *int64
	ReceivedMax        *int64
}

// DataOffset returns the absolute offset of BlockData inside the segment buffer.
func (h *BlockHeader) DataOffset() int {
	return int(h.Offset) + BlockHeaderFixedSize + h.MetricLength
}

// DataLength returns the byte count covered by the block CRC.
func (h *BlockHeader) DataLength() int {
	total := int(h.TimestampRawLength) + int(h.ValueRawLength)
	if h.Flags&BlockFlagQualityPresent != 0 {
		total += int(h.PointCount)
	}
	if h.Flags&BlockFlagReceivedTime != 0 {
		total += BlockReceivedWindowSize
	}
	return total
}

// Footer is the decoded 16-byte segment footer.
type Footer struct {
	IndexOffset int64
	CRC32       uint32
}

// IndexEntry is one intra-segment index record (also the layout of the `.idx` mirror).
type IndexEntry struct {
	MetricName   string
	Offset       uint64
	Length       uint64
	PointCount   uint32
	TimestampMin int64
	TimestampMax int64
}

// ParseHeader decodes and validates the segment header.
func ParseHeader(buf []byte) (Header, error) {
	if len(buf) < SegmentHeaderSize {
		return Header{}, fmt.Errorf("format: segment header is truncated (%d < %d bytes)", len(buf), SegmentHeaderSize)
	}
	if string(buf[:len(SegmentMagic)]) != SegmentMagic {
		return Header{}, ErrNotASegment
	}
	version := binary.LittleEndian.Uint16(buf[0x08:])
	if version != FormatVersion {
		return Header{}, fmt.Errorf("format: unsupported segment format version %d (this implementation supports %d)", version, FormatVersion)
	}
	return Header{
		Version:   version,
		Flags:     binary.LittleEndian.Uint16(buf[0x0a:]),
		Date:      binary.LittleEndian.Uint32(buf[0x0c:]),
		CreatedAt: int64(binary.LittleEndian.Uint64(buf[0x10:])),
	}, nil
}

// ParseBlockHeaderPrefix decodes the fixed block header fields at offset without reading the block
// data tail. It validates the layout fields and derives TotalLength from the encoded lengths and
// flags, so index scans can read a bounded prefix (metrics, value type, time range) instead of the
// whole block. The quality array and receive window are not validated here; see TryParseBlockHeader.
func ParseBlockHeaderPrefix(buf []byte, offset int, limit int) (*BlockHeader, bool) {
	if offset < 0 || limit > len(buf) || offset+BlockHeaderFixedSize > limit {
		return nil, false
	}
	metricLength := int(binary.LittleEndian.Uint16(buf[offset:]))
	if metricLength < 1 || offset+2+metricLength+BlockHeaderFixedSize-2 > limit {
		return nil, false
	}
	fields := offset + 2 + metricLength
	pointCount := binary.LittleEndian.Uint32(buf[fields:])
	if pointCount < 1 {
		return nil, false
	}
	valueType := codec.ValueType(buf[fields+4])
	if valueType < codec.TypeFloat64 || valueType > codec.TypeString {
		return nil, false
	}
	if buf[fields+5] != codec.TimestampCodecID {
		return nil, false
	}
	valueCodecID := buf[fields+6]
	switch valueCodecID {
	case codec.RawCodecID, codec.Float64CodecID, codec.ZlibWrapCodecID, codec.Int64CodecID, codec.BoolCodecID, codec.StringCodecID:
	default:
		return nil, false
	}
	timestampRawLength := binary.LittleEndian.Uint32(buf[fields+7:])
	valueRawLength := binary.LittleEndian.Uint32(buf[fields+11:])
	timestampMin := int64(binary.LittleEndian.Uint64(buf[fields+15:]))
	timestampMax := int64(binary.LittleEndian.Uint64(buf[fields+23:]))
	if timestampMax < timestampMin {
		return nil, false
	}
	flags := binary.LittleEndian.Uint16(buf[fields+31:])
	if flags&^blockFlagMask != 0 {
		return nil, false
	}

	dataLength := int(timestampRawLength) + int(valueRawLength)
	totalLength := int64(BlockHeaderFixedSize + metricLength + dataLength)
	if flags&BlockFlagQualityPresent != 0 {
		totalLength += int64(pointCount)
	}
	if flags&BlockFlagReceivedTime != 0 {
		totalLength += BlockReceivedWindowSize
	}

	return &BlockHeader{
		Offset:             int64(offset),
		MetricName:         string(buf[offset+2 : offset+2+metricLength]),
		MetricLength:       metricLength,
		PointCount:         pointCount,
		ValueType:          valueType,
		TimestampCodecID:   buf[fields+5],
		ValueCodecID:       valueCodecID,
		TimestampRawLength: timestampRawLength,
		ValueRawLength:     valueRawLength,
		TimestampMin:       timestampMin,
		TimestampMax:       timestampMax,
		Flags:              flags,
		CRC32:              binary.LittleEndian.Uint32(buf[fields+35:]),
		TotalLength:        totalLength,
	}, true
}

// TryParseBlockHeader decodes the block header at offset, returning ok=false when the bytes at that
// position do not form a valid header (the end of the block region of an unsealed segment). Unlike
// ParseBlockHeaderPrefix it also validates the block data, quality array and receive window, so the
// caller must pass the whole block, not just its header.
func TryParseBlockHeader(buf []byte, offset int, limit int) (*BlockHeader, bool) {
	header, ok := ParseBlockHeaderPrefix(buf, offset, limit)
	if !ok {
		return nil, false
	}
	dataOffset := header.DataOffset()
	dataLength := int(header.TimestampRawLength) + int(header.ValueRawLength)
	if dataOffset+dataLength > limit {
		return nil, false
	}
	tail := dataOffset + dataLength
	if header.Flags&BlockFlagQualityPresent != 0 {
		if tail+int(header.PointCount) > limit {
			return nil, false
		}
		tail += int(header.PointCount)
	}
	if header.Flags&BlockFlagReceivedTime != 0 {
		if tail+BlockReceivedWindowSize > limit {
			return nil, false
		}
		min := int64(binary.LittleEndian.Uint64(buf[tail:]))
		max := int64(binary.LittleEndian.Uint64(buf[tail+8:]))
		if min <= 0 || min > max {
			return nil, false
		}
		header.ReceivedMin = &min
		header.ReceivedMax = &max
	}
	return header, true
}

// BlockCRC computes the CRC-32 of the block data region (the header's crc32 covers exactly that).
func BlockCRC(buf []byte, header *BlockHeader) uint32 {
	start := header.DataOffset()
	return crc32.ChecksumIEEE(buf[start : start+header.DataLength()])
}

// FooterCRC computes the CRC-32 stored in a segment footer for the given 32-byte segment header and
// absolute index offset.
func FooterCRC(headerBytes []byte, indexOffset int64) (uint32, error) {
	if len(headerBytes) != SegmentHeaderSize {
		return 0, fmt.Errorf("format: footer CRC needs a %d-byte header, got %d", SegmentHeaderSize, len(headerBytes))
	}
	var offsetBytes [8]byte
	binary.LittleEndian.PutUint64(offsetBytes[:], uint64(indexOffset))
	return crc32.Update(crc32.ChecksumIEEE(headerBytes), crc32.IEEETable, offsetBytes[:]), nil
}

// ParseFooter decodes the footer at offset and verifies its CRC over the header bytes.
func ParseFooter(buf []byte, offset int, headerBytes []byte) (Footer, error) {
	if offset < 0 || offset+SegmentFooterSize > len(buf) {
		return Footer{}, fmt.Errorf("format: footer is out of range (offset=%d, length=%d)", offset, len(buf))
	}
	indexOffset := int64(binary.LittleEndian.Uint64(buf[offset:]))
	actual := binary.LittleEndian.Uint32(buf[offset+8:])

	expected, err := FooterCRC(headerBytes, indexOffset)
	if err != nil {
		return Footer{}, err
	}
	if expected != actual {
		return Footer{}, fmt.Errorf("format: footer CRC mismatch (expected %d, actual %d)", expected, actual)
	}
	if indexOffset != int64(offset+SegmentFooterSize) {
		return Footer{}, fmt.Errorf("format: footer indexOffset does not match the layout (expected %d, actual %d)", offset+SegmentFooterSize, indexOffset)
	}
	return Footer{IndexOffset: indexOffset, CRC32: actual}, nil
}

// ParseIndexMetricNames decodes only the metric names of an index region (in index order) without
// materializing block entries. Validation mirrors ParseIndexRegion.
func ParseIndexMetricNames(buf []byte, indexOffset int, endOffset int) ([]string, error) {
	if indexOffset < 0 || endOffset > len(buf) || indexOffset > endOffset {
		return nil, fmt.Errorf("format: index region is out of range (start=%d, end=%d, length=%d)", indexOffset, endOffset, len(buf))
	}
	names := make([]string, 0, 16)
	cursor := indexOffset
	for cursor < endOffset {
		if cursor+2 > endOffset {
			return nil, fmt.Errorf("format: trailing partial index entry at offset %d", cursor)
		}
		metricLength := int(binary.LittleEndian.Uint16(buf[cursor:]))
		entryLength := IndexEntryFixedSize + metricLength
		if metricLength < 1 || cursor+entryLength > endOffset {
			return nil, fmt.Errorf("format: index entry is out of range (offset=%d, metricLength=%d)", cursor, metricLength)
		}
		names = append(names, string(buf[cursor+2:cursor+2+metricLength]))
		cursor += entryLength
	}
	return names, nil
}

// ParseIndexRegion decodes entries in [indexOffset, endOffset).
func ParseIndexRegion(buf []byte, indexOffset int, endOffset int) ([]IndexEntry, error) {
	if indexOffset < 0 || endOffset > len(buf) || indexOffset > endOffset {
		return nil, fmt.Errorf("format: index region is out of range (start=%d, end=%d, length=%d)", indexOffset, endOffset, len(buf))
	}
	entries := make([]IndexEntry, 0, 16)
	cursor := indexOffset
	for cursor < endOffset {
		if cursor+2 > endOffset {
			return nil, fmt.Errorf("format: trailing partial index entry at offset %d", cursor)
		}
		metricLength := int(binary.LittleEndian.Uint16(buf[cursor:]))
		entryLength := IndexEntryFixedSize + metricLength
		if metricLength < 1 || cursor+entryLength > endOffset {
			return nil, fmt.Errorf("format: index entry is out of range (offset=%d, metricLength=%d)", cursor, metricLength)
		}
		fields := cursor + 2 + metricLength
		entries = append(entries, IndexEntry{
			MetricName:   string(buf[cursor+2 : cursor+2+metricLength]),
			Offset:       binary.LittleEndian.Uint64(buf[fields:]),
			Length:       binary.LittleEndian.Uint64(buf[fields+8:]),
			PointCount:   binary.LittleEndian.Uint32(buf[fields+16:]),
			TimestampMin: int64(binary.LittleEndian.Uint64(buf[fields+20:])),
			TimestampMax: int64(binary.LittleEndian.Uint64(buf[fields+28:])),
		})
		cursor += entryLength
	}
	return entries, nil
}

// Segment is a fully parsed sealed segment.
type Segment struct {
	Header    Header
	Blocks    []BlockHeader
	Entries   []IndexEntry
	Footer    Footer
	FileBytes int
}

// ParseSegment parses a sealed segment given its file bytes and the matching `.idx` mirror bytes.
// The footer position is derived from the mirror length, exactly like the reference reader.
func ParseSegment(buf []byte, indexBytes []byte) (*Segment, error) {
	header, err := ParseHeader(buf)
	if err != nil {
		return nil, err
	}
	if len(indexBytes) == 0 {
		return nil, fmt.Errorf("format: parse requires a non-empty .idx mirror")
	}
	if len(buf) < SegmentHeaderSize+SegmentFooterSize+len(indexBytes) {
		return nil, fmt.Errorf("format: segment is shorter than header + index + footer")
	}
	footerStart := len(buf) - len(indexBytes) - SegmentFooterSize
	footer, err := ParseFooter(buf, footerStart, buf[:SegmentHeaderSize])
	if err != nil {
		return nil, err
	}
	indexRegion := buf[footer.IndexOffset:]
	if len(indexRegion) != len(indexBytes) {
		return nil, fmt.Errorf("format: index region length %d does not match the mirror length %d", len(indexRegion), len(indexBytes))
	}
	entries, err := ParseIndexRegion(buf, int(footer.IndexOffset), len(buf))
	if err != nil {
		return nil, err
	}

	blocks := make([]BlockHeader, 0, len(entries))
	cursor := SegmentHeaderSize
	for cursor < footerStart {
		block, ok := TryParseBlockHeader(buf, cursor, footerStart)
		if !ok {
			return nil, fmt.Errorf("format: invalid block header at offset %d", cursor)
		}
		if BlockCRC(buf, block) != block.CRC32 {
			return nil, fmt.Errorf("format: block CRC mismatch at offset %d", cursor)
		}
		blocks = append(blocks, *block)
		cursor += int(block.TotalLength)
	}
	if cursor != footerStart {
		return nil, fmt.Errorf("format: block region ends at %d but the footer starts at %d", cursor, footerStart)
	}
	return &Segment{
		Header:    header,
		Blocks:    blocks,
		Entries:   entries,
		Footer:    footer,
		FileBytes: len(buf),
	}, nil
}

// DecodeBlock decodes one block: timestamps, values and the optional quality array.
func DecodeBlock(buf []byte, header *BlockHeader) ([]int64, codec.Values, []uint8, error) {
	start := header.DataOffset()
	timestamps, err := codec.DecodeTimestamps(buf[start:start+int(header.TimestampRawLength)], int(header.PointCount))
	if err != nil {
		return nil, codec.Values{}, nil, err
	}
	valueStart := start + int(header.TimestampRawLength)
	values, err := codec.DecodeValues(header.ValueType, header.ValueCodecID, buf[valueStart:valueStart+int(header.ValueRawLength)], int(header.PointCount))
	if err != nil {
		return nil, codec.Values{}, nil, err
	}
	if header.Flags&BlockFlagQualityPresent == 0 {
		return timestamps, values, nil, nil
	}
	qualityStart := valueStart + int(header.ValueRawLength)
	quality := make([]uint8, header.PointCount)
	copy(quality, buf[qualityStart:qualityStart+int(header.PointCount)])
	return timestamps, values, quality, nil
}
