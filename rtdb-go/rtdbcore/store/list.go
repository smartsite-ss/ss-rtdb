// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"fmt"
	"os"
	"path/filepath"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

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

// ListSegments returns every segment of one database in (day, sequence) order. A segment whose
// `.idx` mirror exists is reported as sealed; the pair of paths lets callers read the block region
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
			descriptors = append(descriptors, SegmentDescriptor{
				Database:    database,
				DateNumber:  day,
				Sequence:    sequence,
				Sealed:      fileExists(indexPath),
				SegmentPath: segmentPath,
				IndexPath:   indexPath,
				Size:        info.Size(),
			})
		}
	}
	return descriptors, nil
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
// ReadBlockBytes instead; this is for inspection and recovery-style tooling.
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
		return nil, nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read index %s", descriptor.IndexPath)
	}
	return segmentBytes, indexBytes, nil
}
