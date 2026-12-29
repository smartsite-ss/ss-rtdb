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
	"sync"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// sealedCacheEntry caches the v2 seal detection of one segment file for a given file size.
type sealedCacheEntry struct {
	size   int64
	sealed bool
}

// sealedSegmentCache caches format v2 seal detection (a sealed v2 segment is immutable; an active one
// is re-checked only when its size grows).
var sealedSegmentCache sync.Map

// SegmentDescriptor identifies one segment file of a database. It is the handle query and
// retention code use to reach a segment without rescanning the directory tree.
type SegmentDescriptor struct {
	Database    string
	DateNumber  uint32
	Sequence    int
	Sealed      bool
	SegmentPath string
	IndexPath   string
	Size        int64
}

// ListDayDirectories returns the sorted day directory numbers of one database. A database
// directory that does not exist yet yields an empty list, not an error.
func ListDayDirectories(dataDir string, database string) ([]uint32, error) {
	if !ValidateDatabaseName(database) {
		return nil, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", database)
	}
	return listDayDirectories(filepath.Join(dataDir, database))
}

// ListSegments returns every segment of one database in (day, sequence) order. A segment is sealed
// when its `.idx` mirror exists (format v1) or, for format v2 (which seals without a mirror), when a
// valid Footer follows the last complete block. The pair of paths lets callers read the block region
// and the index without rebuilding the layout.
func ListSegments(dataDir string, database string) ([]SegmentDescriptor, error) {
	if !ValidateDatabaseName(database) {
		return nil, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", database)
	}
	databaseDirectory := filepath.Join(dataDir, database)
	days, err := listDayDirectories(databaseDirectory)
	if err != nil {
		return nil, err
	}
	descriptors := make([]SegmentDescriptor, 0, 16)
	for _, day := range days {
		dayDirectory := filepath.Join(databaseDirectory, fmt.Sprintf("%08d", day))
		sequences, err := listSegmentSequences(dayDirectory, day)
		if err != nil {
			return nil, err
		}
		for _, sequence := range sequences {
			segmentPath, indexPath := segmentPaths(databaseDirectory, day, sequence)
			info, err := os.Stat(segmentPath)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: stat segment %s", segmentPath)
			}
			sealed, err := segmentSealed(segmentPath, indexPath, info.Size())
			if err != nil {
				return nil, err
			}
			descriptors = append(descriptors, SegmentDescriptor{
				Database:    database,
				DateNumber:  day,
				Sequence:    sequence,
				Sealed:      sealed,
				SegmentPath: segmentPath,
				IndexPath:   indexPath,
				Size:        info.Size(),
			})
		}
	}
	return descriptors, nil
}

// segmentSealed reports whether the segment is sealed. Format v1 seals with a `.idx` mirror, so file
// existence is enough; format v2 carries no mirror, so a valid Footer at a block boundary is the
// seal marker (scanned once per (path, size) and cached: a sealed segment is immutable).
func segmentSealed(segmentPath string, indexPath string, size int64) (bool, error) {
	if fileExists(indexPath) {
		return true, nil
	}
	cacheKey := segmentPath
	if cached, ok := sealedSegmentCache.Load(cacheKey); ok {
		entry := cached.(sealedCacheEntry)
		if entry.sealed || entry.size == size {
			return entry.sealed, nil
		}
	}
	if size < int64(format.SegmentHeaderSize+format.SegmentFooterSize) {
		sealedSegmentCache.Store(cacheKey, sealedCacheEntry{size: size, sealed: false})
		return false, nil
	}
	file, err := os.Open(segmentPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: open segment %s", segmentPath)
	}
	defer func() { _ = file.Close() }()
	headerBytes := make([]byte, format.SegmentHeaderSize)
	if _, err := file.ReadAt(headerBytes, 0); err != nil {
		return false, nil
	}
	header, err := format.ParseHeader(headerBytes)
	if err != nil {
		return false, nil
	}
	sealed := false
	if header.Version == format.FormatVersionV2 {
		cursor := int64(format.SegmentHeaderSize)
		buffer := make([]byte, format.BlockHeaderFixedSize+512)
		for cursor < size {
			if footerMatchesAt(file, headerBytes, size, cursor) {
				sealed = true
				break
			}
			window := int64(len(buffer))
			if remaining := size - cursor; remaining < window {
				window = remaining
			}
			if _, err := file.ReadAt(buffer[:window], cursor); err != nil && err != io.EOF {
				break
			}
			prefix, ok := format.ParseBlockHeaderPrefix(buffer[:window], 0, int(window))
			if !ok || cursor+prefix.TotalLength > size {
				break
			}
			cursor += prefix.TotalLength
		}
	}
	sealedSegmentCache.Store(cacheKey, sealedCacheEntry{size: size, sealed: sealed})
	return sealed, nil
}

// ReadBlockBytes reads one block from a segment file. The offset and length come from an index
// entry or from a BlockRef, so the read is bounded by the block itself.
func ReadBlockBytes(descriptor SegmentDescriptor, offset uint64, length uint64) ([]byte, error) {
	file, err := os.Open(descriptor.SegmentPath)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: open segment %s", descriptor.SegmentPath)
	}
	defer func() { _ = file.Close() }()
	buffer := make([]byte, int(length))
	if _, err := file.ReadAt(buffer, int64(offset)); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"store: read block %s@%d+%d", descriptor.SegmentPath, offset, length)
	}
	return buffer, nil
}

// ReadSegmentBytes reads a whole segment file and its optional `.idx` mirror. Query paths use
// ReadBlockBytes instead; this is for inspection and recovery-style tooling. Format v2 segments
// carry no mirror, so the second return value is nil for them.
func ReadSegmentBytes(descriptor SegmentDescriptor) ([]byte, []byte, error) {
	segmentBytes, err := os.ReadFile(descriptor.SegmentPath)
	if err != nil {
		return nil, nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read segment %s", descriptor.SegmentPath)
	}
	if !descriptor.Sealed {
		return segmentBytes, nil, nil
	}
	indexBytes, err := os.ReadFile(descriptor.IndexPath)
	if err != nil {
		if os.IsNotExist(err) {
			return segmentBytes, nil, nil
		}
		return nil, nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read index %s", descriptor.IndexPath)
	}
	return segmentBytes, indexBytes, nil
}
