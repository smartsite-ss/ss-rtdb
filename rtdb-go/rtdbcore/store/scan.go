// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// BlockRef is one block discovered by an index scan: enough to build metric summaries and, later,
// to locate block payloads without decoding them.
type BlockRef struct {
	Database     string
	DateNumber   uint32
	Sequence     int
	MetricName   string
	ValueType    uint8
	PointCount   uint32
	TimestampMin int64
	TimestampMax int64
	Offset       uint64
	Length       uint64
	Sealed       bool
}

// ScanBlockRefs walks every segment of a database and returns one reference per block. Sealed
// segments use their `.idx` mirror; unsealed segments are scanned through block headers. The value
// type is probed from the block header (the `.idx` mirror does not carry it).
func ScanBlockRefs(dataDir string, database string) ([]BlockRef, error) {
	if !databaseNamePattern.MatchString(database) {
		return nil, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", database)
	}
	databaseDirectory := filepath.Join(dataDir, database)
	days, err := listDayDirectories(databaseDirectory)
	if err != nil {
		return nil, err
	}
	refs := make([]BlockRef, 0, 64)
	for _, day := range days {
		sequences, err := listSegmentSequences(filepath.Join(databaseDirectory, fmt.Sprintf("%08d", day)), day)
		if err != nil {
			return nil, err
		}
		for _, sequence := range sequences {
			segmentPath, indexPath := segmentPaths(databaseDirectory, day, sequence)
			info, statErr := os.Stat(segmentPath)
			if statErr != nil {
				if os.IsNotExist(statErr) {
					continue
				}
				return nil, rtdberrors.Wrap(rtdberrors.CodeIO, statErr, "store: stat segment %s", segmentPath)
			}
			sealed, sealErr := segmentSealed(segmentPath, indexPath, info.Size())
			if sealErr != nil {
				return nil, sealErr
			}
			blockRefs, err := scanSegment(segmentPath, indexPath, database, day, sequence, sealed)
			if err != nil {
				return nil, err
			}
			refs = append(refs, blockRefs...)
		}
	}
	return refs, nil
}

func scanSegment(segmentPath string, indexPath string, database string, day uint32, sequence int, sealed bool) ([]BlockRef, error) {
	file, err := os.Open(segmentPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: open segment %s", segmentPath)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: stat segment %s", segmentPath)
	}
	size := info.Size()
	if size <= int64(format.SegmentHeaderSize) {
		return nil, nil
	}

	refs := make([]BlockRef, 0, 16)
	headerBytes := make([]byte, format.SegmentHeaderSize)
	if _, err := file.ReadAt(headerBytes, 0); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read segment header %s", segmentPath)
	}
	segmentHeader, err := format.ParseHeader(headerBytes)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, err, "store: %s", segmentPath)
	}
	if sealed && segmentHeader.Version == format.FormatVersion {
		indexBytes, err := os.ReadFile(indexPath)
		if err != nil {
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read index %s", indexPath)
		}
		entries, err := format.ParseIndexRegion(indexBytes, 0, len(indexBytes))
		if err != nil {
			return nil, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, err, "store: parse index %s", indexPath)
		}
		for _, entry := range entries {
			valueType, err := probeValueType(file, entry.Offset, size)
			if err != nil {
				return nil, err
			}
			refs = append(refs, BlockRef{
				Database:     database,
				DateNumber:   day,
				Sequence:     sequence,
				MetricName:   entry.MetricName,
				ValueType:    valueType,
				PointCount:   entry.PointCount,
				TimestampMin: entry.TimestampMin,
				TimestampMax: entry.TimestampMax,
				Offset:       entry.Offset,
				Length:       entry.Length,
				Sealed:       true,
			})
		}
		return refs, nil
	}

	cursor := int64(format.SegmentHeaderSize)
	buffer := make([]byte, format.BlockHeaderFixedSize+512)
	for cursor+int64(format.BlockHeaderFixedSize) <= size {
		// Format v2 seals without a `.idx` mirror: its Footer ends the block region.
		if segmentHeader.Version == format.FormatVersionV2 && footerMatchesAt(file, headerBytes, size, cursor) {
			break
		}
		window := int64(len(buffer))
		if remaining := size - cursor; remaining < window {
			window = remaining
		}
		if _, err := file.ReadAt(buffer[:window], cursor); err != nil && err != io.EOF {
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read block header %s@%d", segmentPath, cursor)
		}
		header, ok := format.ParseBlockHeaderPrefix(buffer[:window], 0, int(window))
		if !ok || cursor+header.TotalLength > size {
			break
		}
		refs = append(refs, BlockRef{
			Database:     database,
			DateNumber:   day,
			Sequence:     sequence,
			MetricName:   header.MetricName,
			ValueType:    uint8(header.ValueType),
			PointCount:   header.PointCount,
			TimestampMin: header.TimestampMin,
			TimestampMax: header.TimestampMax,
			Offset:       uint64(cursor),
			Length:       uint64(header.TotalLength),
			Sealed:       sealed && segmentHeader.Version == format.FormatVersionV2,
		})
		cursor += header.TotalLength
	}
	return refs, nil
}

// probeValueType reads the block header prefix of one sealed-segment block to recover its value type.
func probeValueType(file *os.File, offset uint64, size int64) (uint8, error) {
	if int64(offset) >= size {
		return uint8(0), nil
	}
	window := int64(format.BlockHeaderFixedSize + 512)
	if remaining := size - int64(offset); remaining < window {
		window = remaining
	}
	buffer := make([]byte, window)
	if _, err := file.ReadAt(buffer, int64(offset)); err != nil && err != io.EOF {
		return uint8(0), rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read block header at %d", offset)
	}
	header, ok := format.ParseBlockHeaderPrefix(buffer, 0, len(buffer))
	if !ok {
		return uint8(0), nil
	}
	return uint8(header.ValueType), nil
}
