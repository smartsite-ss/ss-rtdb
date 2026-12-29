// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
)

// EncodeHeader serializes a 32-byte segment header (magic selected by header.Version).
func EncodeHeader(header Header) []byte {
	out := make([]byte, SegmentHeaderSize)
	if header.Version == FormatVersionV2 {
		copy(out, SegmentMagicV2)
	} else {
		copy(out, SegmentMagicV1)
	}
	binary.LittleEndian.PutUint16(out[0x08:], header.Version)
	binary.LittleEndian.PutUint16(out[0x0a:], header.Flags)
	binary.LittleEndian.PutUint32(out[0x0c:], header.Date)
	binary.LittleEndian.PutUint64(out[0x10:], uint64(header.CreatedAt))
	return out
}

// EncodeBlockHeader serializes the block header (41 bytes plus the UTF-8 metric name).
func EncodeBlockHeader(header BlockHeader) ([]byte, error) {
	metric := []byte(header.MetricName)
	if len(metric) < 1 || len(metric) > 0xffff {
		return nil, fmt.Errorf("format: metric name byte length out of range (1..65535): %d", len(metric))
	}
	out := make([]byte, BlockHeaderFixedSize+len(metric))
	binary.LittleEndian.PutUint16(out[0:], uint16(len(metric)))
	copy(out[2:], metric)
	fields := 2 + len(metric)
	binary.LittleEndian.PutUint32(out[fields:], header.PointCount)
	out[fields+4] = byte(header.ValueType)
	out[fields+5] = header.TimestampCodecID
	out[fields+6] = header.ValueCodecID
	binary.LittleEndian.PutUint32(out[fields+7:], header.TimestampRawLength)
	binary.LittleEndian.PutUint32(out[fields+11:], header.ValueRawLength)
	binary.LittleEndian.PutUint64(out[fields+15:], uint64(header.TimestampMin))
	binary.LittleEndian.PutUint64(out[fields+23:], uint64(header.TimestampMax))
	binary.LittleEndian.PutUint16(out[fields+31:], header.Flags)
	binary.LittleEndian.PutUint16(out[fields+33:], header.Reserved)
	binary.LittleEndian.PutUint32(out[fields+35:], header.CRC32)
	return out, nil
}

// EncodeFooter serializes the 16-byte footer; the CRC covers the 32-byte header and indexOffset.
func EncodeFooter(headerBytes []byte, indexOffset int64) ([]byte, error) {
	if len(headerBytes) != SegmentHeaderSize {
		return nil, fmt.Errorf("format: footer CRC needs a %d-byte header, got %d", SegmentHeaderSize, len(headerBytes))
	}
	out := make([]byte, SegmentFooterSize)
	binary.LittleEndian.PutUint64(out[0:], uint64(indexOffset))
	var offsetBytes [8]byte
	binary.LittleEndian.PutUint64(offsetBytes[:], uint64(indexOffset))
	checksum := crc32.Update(crc32.ChecksumIEEE(headerBytes), crc32.IEEETable, offsetBytes[:])
	binary.LittleEndian.PutUint32(out[8:], checksum)
	return out, nil
}

// EncodeIndexRegion serializes format v1 index entries (the same layout as the `.idx` mirror).
func EncodeIndexRegion(entries []IndexEntry) ([]byte, error) {
	return EncodeIndexRegionVersion(entries, FormatVersion)
}

// EncodeIndexRegionVersion serializes index entries for the given segment format version. Version 2
// writes a metric dictionary (IDs in first-appearance order) followed by fixed 38-byte entries.
func EncodeIndexRegionVersion(entries []IndexEntry, version uint16) ([]byte, error) {
	if version != FormatVersionV2 {
		return encodeIndexRegionV1(entries)
	}
	return encodeIndexRegionV2(entries)
}

func encodeIndexRegionV1(entries []IndexEntry) ([]byte, error) {
	total := 0
	for _, entry := range entries {
		if len(entry.MetricName) < 1 || len(entry.MetricName) > 0xffff {
			return nil, fmt.Errorf("format: index entry metric name byte length out of range: %d", len(entry.MetricName))
		}
		total += IndexEntryFixedSize + len(entry.MetricName)
	}
	out := make([]byte, 0, total)
	for _, entry := range entries {
		metric := []byte(entry.MetricName)
		start := len(out)
		out = append(out, make([]byte, IndexEntryFixedSize+len(metric))...)
		binary.LittleEndian.PutUint16(out[start:], uint16(len(metric)))
		copy(out[start+2:], metric)
		fields := start + 2 + len(metric)
		binary.LittleEndian.PutUint64(out[fields:], entry.Offset)
		binary.LittleEndian.PutUint64(out[fields+8:], entry.Length)
		binary.LittleEndian.PutUint32(out[fields+16:], entry.PointCount)
		binary.LittleEndian.PutUint64(out[fields+20:], uint64(entry.TimestampMin))
		binary.LittleEndian.PutUint64(out[fields+28:], uint64(entry.TimestampMax))
	}
	return out, nil
}

func encodeIndexRegionV2(entries []IndexEntry) ([]byte, error) {
	if len(entries) == 0 {
		return []byte{}, nil
	}
	names := make([]string, 0, 8)
	nameIDs := make(map[string]int, 8)
	entryIDs := make([]int, len(entries))
	nameBytes := make([][]byte, 0, 8)
	dictionaryBytes := 0
	for index, entry := range entries {
		id, ok := nameIDs[entry.MetricName]
		if !ok {
			metric := []byte(entry.MetricName)
			if len(metric) < 1 || len(metric) > 0xffff {
				return nil, fmt.Errorf("format: index entry metric name byte length out of range: %d", len(metric))
			}
			names = append(names, entry.MetricName)
			nameBytes = append(nameBytes, metric)
			id = len(names)
			nameIDs[entry.MetricName] = id
			dictionaryBytes += 2 + len(metric)
		}
		entryIDs[index] = id
	}
	if len(names) > 0x7fff {
		return nil, fmt.Errorf("format: too many distinct metrics for the v2 index dictionary: %d", len(names))
	}
	out := make([]byte, 0, 2+dictionaryBytes+4+len(entries)*IndexEntryFixedSize)
	var head [2]byte
	binary.LittleEndian.PutUint16(head[:], uint16(len(names)))
	out = append(out, head[:]...)
	for _, metric := range nameBytes {
		var length [2]byte
		binary.LittleEndian.PutUint16(length[:], uint16(len(metric)))
		out = append(out, length[:]...)
		out = append(out, metric...)
	}
	var count [4]byte
	binary.LittleEndian.PutUint32(count[:], uint32(len(entries)))
	out = append(out, count[:]...)
	for index, entry := range entries {
		start := len(out)
		out = append(out, make([]byte, IndexEntryFixedSize)...)
		binary.LittleEndian.PutUint16(out[start:], uint16(entryIDs[index]))
		binary.LittleEndian.PutUint64(out[start+2:], entry.Offset)
		binary.LittleEndian.PutUint64(out[start+10:], entry.Length)
		binary.LittleEndian.PutUint32(out[start+18:], entry.PointCount)
		binary.LittleEndian.PutUint64(out[start+22:], uint64(entry.TimestampMin))
		binary.LittleEndian.PutUint64(out[start+30:], uint64(entry.TimestampMax))
	}
	return out, nil
}

// EncodeQualitySection encodes a block quality section for the given format version. It returns
// (nil, false) when every quality is Good. Format v2 uses the sparse encoding when it is smaller
// and fits the 16-bit header Reserved field; otherwise the dense per-point array is returned.
func EncodeQualitySection(quality []uint8, formatVersion uint16) ([]byte, bool) {
	nonGood := 0
	for _, value := range quality {
		if value != 0 {
			nonGood++
		}
	}
	if nonGood == 0 {
		return nil, false
	}
	if formatVersion == FormatVersionV2 {
		sparseLength := 4 + nonGood*5
		if sparseLength <= 0xffff && sparseLength < len(quality) {
			out := make([]byte, sparseLength)
			binary.LittleEndian.PutUint32(out[0:], uint32(nonGood))
			cursor := 4
			for index, value := range quality {
				if value == 0 {
					continue
				}
				binary.LittleEndian.PutUint32(out[cursor:], uint32(index))
				out[cursor+4] = value
				cursor += 5
			}
			return out, true
		}
	}
	dense := make([]byte, len(quality))
	copy(dense, quality)
	return dense, false
}

// DecodeQualitySection expands a dense or sparse quality section into one flag per point.
func DecodeQualitySection(section []byte, pointCount int, sparse bool) ([]uint8, error) {
	if !sparse {
		if len(section) != pointCount {
			return nil, fmt.Errorf("format: dense quality section length mismatch (expected %d, actual %d)", pointCount, len(section))
		}
		out := make([]uint8, pointCount)
		copy(out, section)
		return out, nil
	}
	if len(section) < 9 {
		return nil, fmt.Errorf("format: sparse quality section too short (%d)", len(section))
	}
	nonGood := int(binary.LittleEndian.Uint32(section[0:]))
	if nonGood < 1 || 4+nonGood*5 != len(section) {
		return nil, fmt.Errorf("format: sparse quality section count mismatch (count=%d, length=%d)", nonGood, len(section))
	}
	out := make([]uint8, pointCount)
	previous := -1
	for entry := 0; entry < nonGood; entry++ {
		cursor := 4 + entry*5
		index := int(binary.LittleEndian.Uint32(section[cursor:]))
		value := section[cursor+4]
		if index <= previous || index >= pointCount || value == 0 {
			return nil, fmt.Errorf("format: sparse quality section entry out of order (index=%d, quality=%d)", index, value)
		}
		out[index] = value
		previous = index
	}
	return out, nil
}
