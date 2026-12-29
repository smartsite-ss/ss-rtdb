// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// EncodedBlock is one encoded block ready to append: the bytes written to the segment, its index
// entry and the segment header flag bits it contributes (bit0 = whole-block zlib).
type EncodedBlock struct {
	Bytes        []byte
	Entry        format.IndexEntry
	SegmentFlags uint16
}

// EncodeBlock encodes one v1 block exactly like WriteSegments does. The write path uses it to append
// blocks one by one through Appender while keeping the byte layout identical.
func EncodeBlock(block Block) (EncodedBlock, error) {
	return EncodeBlockVersion(block, format.FormatVersion)
}

// EncodeBlockVersion encodes one block for the given segment format version.
func EncodeBlockVersion(block Block, formatVersion uint16) (EncodedBlock, error) {
	encoded, err := encodeBlock(block, formatVersion)
	if err != nil {
		return EncodedBlock{}, err
	}
	return EncodedBlock{Bytes: encoded.bytes, Entry: encoded.entry, SegmentFlags: encoded.segmentFlags}, nil
}

// ValidateDatabaseName reports whether name matches the database naming rule of files-v1 §2.
func ValidateDatabaseName(name string) bool {
	return databaseNamePattern.MatchString(name)
}
