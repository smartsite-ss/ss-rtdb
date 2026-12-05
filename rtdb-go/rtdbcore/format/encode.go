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

// EncodeHeader serializes a 32-byte segment header.
func EncodeHeader(header Header) []byte {
	out := make([]byte, SegmentHeaderSize)
	copy(out, SegmentMagic)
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
	binary.LittleEndian.PutUint16(out[fields+33:], 0)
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

// EncodeIndexRegion serializes index entries (the same layout as the `.idx` mirror).
func EncodeIndexRegion(entries []IndexEntry) ([]byte, error) {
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
