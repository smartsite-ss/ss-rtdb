// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package recovery performs startup recovery: per-segment inspection (half-block truncation and `.idx`
// mirror rebuild) followed by WAL reading and half-line truncation (Detailed Design §5.5). It is
// idempotent and never deletes complete WAL lines; releasing those is the safe-point job of the write
// path. The caller must hold the data root lock first.
package recovery

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"smartsite.top/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/wal"
)

// Options configures one recovery pass.
type Options struct {
	// DataDir is the data root.
	DataDir string
	// Databases limits recovery to the listed databases; empty scans every valid database directory.
	Databases []string
	// SkipIndexMirror disables `.idx` verification/rebuild.
	SkipIndexMirror bool
	// RecoverWal enables explicit WAL salvage: malformed lines are scanned for embedded complete records
	// instead of aborting startup. Default false keeps the strict E_CORRUPT_SEGMENT rule.
	RecoverWal bool
}

// SegmentReport describes one inspected segment.
type SegmentReport struct {
	Database          string
	DateNumber        uint32
	Sequence          int
	SegmentPath       string
	Sealed            bool
	ScannedBlockCount int
	TruncatedBytes    int64
	IndexRebuilt      bool
}

// WalReport describes one recovered day file.
type WalReport struct {
	Database              string
	DateNumber            uint32
	Path                  string
	EntryCount            int
	RecoveredEntryCount   int
	DiscardedCorruptBytes int64
	DiscardedTailBytes    int64
	FileBytes             int64
}

// DatabaseReport groups one database's recovery outcome.
type DatabaseReport struct {
	Database string
	Segments []SegmentReport
	WalFiles []WalReport
	// ReplayedEntries are the WAL entries the caller feeds back into the write path.
	ReplayedEntries []wal.Entry
}

// Report is the result of one recovery pass.
type Report struct {
	Databases                []DatabaseReport
	SegmentCount             int
	TruncatedSegmentCount    int
	TruncatedBytes           int64
	RebuiltIndexCount        int
	ReplayedEntryCount       int
	RecoveredWalEntryCount   int
	DiscardedWalTailBytes    int64
	DiscardedCorruptWalBytes int64
}

var (
	databaseNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)
	segmentNamePattern  = regexp.MustCompile(`^([0-9]{8})-([0-9]{3})\.seg$`)
)

type inspection struct {
	sealed         bool
	blockRegionEnd int64
	entries        []format.IndexEntry
	truncatedBytes int64
	mirrorRebuild  bool
	fileBytes      int64
}

// Recover walks the data root and repairs every segment/WAL file it finds. A missing data root yields an
// empty report.
func Recover(options Options) (Report, error) {
	report := Report{Databases: []DatabaseReport{}}
	if options.DataDir == "" {
		return report, rtdberrors.New(rtdberrors.CodeIO, "recovery: data directory must not be empty")
	}
	databases, err := resolveDatabases(options.DataDir, options.Databases)
	if err != nil {
		return report, err
	}
	for _, database := range databases {
		databaseReport := DatabaseReport{Database: database, Segments: []SegmentReport{}, WalFiles: []WalReport{}, ReplayedEntries: []wal.Entry{}}
		days, err := listDayDirectories(filepath.Join(options.DataDir, database))
		if err != nil {
			return report, err
		}
		for _, dateNumber := range days {
			dayDirectory := filepath.Join(options.DataDir, database, fmt.Sprintf("%08d", dateNumber))
			segments, err := listSegmentSequences(dayDirectory, dateNumber)
			if err != nil {
				return report, err
			}
			for _, sequence := range segments {
				segmentPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-%03d.seg", dateNumber, sequence))
				indexPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d-%03d.idx", dateNumber, sequence))
				inspected, err := inspectSegment(segmentPath, indexPath, options.SkipIndexMirror)
				if err != nil {
					return report, err
				}
				if inspected == nil {
					continue
				}
				if inspected.truncatedBytes > 0 {
					if err := os.Truncate(segmentPath, inspected.blockRegionEnd); err != nil {
						return report, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: truncate %s", segmentPath)
					}
					report.TruncatedSegmentCount++
					report.TruncatedBytes += inspected.truncatedBytes
				}
				databaseReport.Segments = append(databaseReport.Segments, SegmentReport{
					Database:          database,
					DateNumber:        dateNumber,
					Sequence:          sequence,
					SegmentPath:       segmentPath,
					Sealed:            inspected.sealed,
					ScannedBlockCount: len(inspected.entries),
					TruncatedBytes:    inspected.truncatedBytes,
					IndexRebuilt:      inspected.mirrorRebuild,
				})
				report.SegmentCount++
				if inspected.mirrorRebuild {
					report.RebuiltIndexCount++
				}
			}

			walPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d.wal", dateNumber))
			var walRead wal.Report
			if options.RecoverWal {
				walRead, err = wal.RecoverFile(walPath, dateNumber)
			} else {
				walRead, err = wal.ReadFile(walPath, dateNumber)
			}
			if err != nil {
				return report, err
			}
			if walRead.FileBytes == 0 {
				continue
			}
			if _, err := wal.RepairTail(walPath, walRead.ValidBytes); err != nil {
				return report, err
			}
			// RecoverFile may have rewritten the file (already dropping the tail); the report always
			// carries the original trailing-half-line byte count so both paths agree.
			discarded := walRead.DiscardedTailBytes
			databaseReport.WalFiles = append(databaseReport.WalFiles, WalReport{
				Database:              database,
				DateNumber:            dateNumber,
				Path:                  walPath,
				EntryCount:            len(walRead.Entries),
				RecoveredEntryCount:   walRead.RecoveredEntries,
				DiscardedCorruptBytes: walRead.DiscardedCorruptBytes,
				DiscardedTailBytes:    discarded,
				FileBytes:             walRead.FileBytes,
			})
			for _, entry := range walRead.Entries {
				databaseReport.ReplayedEntries = append(databaseReport.ReplayedEntries, entry)
			}
			report.ReplayedEntryCount += len(walRead.Entries)
			report.RecoveredWalEntryCount += walRead.RecoveredEntries
			report.DiscardedCorruptWalBytes += walRead.DiscardedCorruptBytes
			report.DiscardedWalTailBytes += discarded
		}
		report.Databases = append(report.Databases, databaseReport)
	}
	return report, nil
}

// inspectSegment scans one segment with the same tolerance rules as the reference reader: block headers
// define the block region, the last block CRC is re-checked, a non-sealed tail is truncated, and a
// sealed segment's `.idx` mirror is verified (and rebuilt when inconsistent).
func inspectSegment(segmentPath string, indexPath string, skipIndexMirror bool) (*inspection, error) {
	file, err := os.Open(segmentPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: open %s", segmentPath)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: stat %s", segmentPath)
	}
	size := info.Size()
	result := &inspection{fileBytes: size, blockRegionEnd: size}
	if size < format.SegmentHeaderSize {
		// An interrupted creation: listed but skipped, never an error.
		return result, nil
	}

	headerBytes, err := readAt(file, 0, format.SegmentHeaderSize)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, err, "recovery: read the segment header of %s", segmentPath)
	}
	header, err := format.ParseHeader(headerBytes)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, err, "recovery: %s", segmentPath)
	}
	formatVersion := header.Version

	entries := make([]format.IndexEntry, 0, 8)
	offset := int64(format.SegmentHeaderSize)
	sealed := false
	for offset+2 <= size {
		if footerMatches(file, headerBytes, offset, size) {
			sealed = true
			break
		}
		prefix, err := readAt(file, offset, 2)
		if err != nil {
			break
		}
		metricLength := int(binary.LittleEndian.Uint16(prefix))
		if metricLength < 1 {
			break
		}
		headerLength := int64(format.BlockHeaderFixedSize + metricLength)
		if offset+headerLength > size {
			break
		}
		headerSlice, err := readAt(file, offset, int(headerLength))
		if err != nil {
			break
		}
		// The total length must be derived from the header fields before the full block can be read;
		// TryParseBlockHeader itself needs the complete block buffer because it validates the optional
		// quality array and receive window in place.
		fieldsOffset := 2 + metricLength
		pointCount := int64(binary.LittleEndian.Uint32(headerSlice[fieldsOffset:]))
		timestampRawLength := int64(binary.LittleEndian.Uint32(headerSlice[fieldsOffset+7:]))
		valueRawLength := int64(binary.LittleEndian.Uint32(headerSlice[fieldsOffset+11:]))
		flags := binary.LittleEndian.Uint16(headerSlice[fieldsOffset+31:])
		reserved := binary.LittleEndian.Uint16(headerSlice[fieldsOffset+33:])
		totalLength := headerLength + timestampRawLength + valueRawLength
		if flags&format.BlockFlagQualityPresent != 0 {
			if flags&format.BlockFlagQualitySparse != 0 {
				totalLength += int64(reserved)
			} else {
				totalLength += pointCount
			}
		}
		if flags&format.BlockFlagReceivedTime != 0 {
			totalLength += format.BlockReceivedWindowSize
		}
		if totalLength <= headerLength || offset+totalLength > size {
			break
		}
		block, err := readAt(file, offset, int(totalLength))
		if err != nil {
			break
		}
		parsed, ok := format.TryParseBlockHeader(block, 0, len(block))
		if !ok {
			break
		}
		entries = append(entries, format.IndexEntry{
			MetricName:   parsed.MetricName,
			Offset:       uint64(offset),
			Length:       uint64(parsed.TotalLength),
			PointCount:   parsed.PointCount,
			TimestampMin: parsed.TimestampMin,
			TimestampMax: parsed.TimestampMax,
		})
		offset += parsed.TotalLength
	}
	blockRegionEnd := offset

	// The scan accepts any header whose lengths fit; only the last block gets a full payload CRC check,
	// because a power loss can leave a partial block that passes the length test.
	if len(entries) > 0 {
		last := entries[len(entries)-1]
		if !lastBlockCRCValid(file, last) {
			entries = entries[:len(entries)-1]
			if len(entries) == 0 {
				blockRegionEnd = int64(format.SegmentHeaderSize)
			} else {
				previous := entries[len(entries)-1]
				blockRegionEnd = int64(previous.Offset) + int64(previous.Length)
			}
		}
	}
	result.entries = entries
	result.blockRegionEnd = blockRegionEnd
	result.sealed = sealed && blockRegionEnd == offset
	if !result.sealed {
		result.truncatedBytes = size - blockRegionEnd
		return result, nil
	}

	// Format v2 seals without a `.idx` mirror, so there is no mirror to verify or rebuild.
	if !skipIndexMirror && formatVersion == format.FormatVersion {
		needsRebuild, err := indexMirrorNeedsRebuild(indexPath, entries, blockRegionEnd, size)
		if err != nil {
			return nil, err
		}
		if needsRebuild {
			encoded, err := format.EncodeIndexRegion(entries)
			if err != nil {
				return nil, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "recovery: encode the index mirror of %s", indexPath)
			}
			if err := atomicfile.Write(indexPath, encoded, 0o644); err != nil {
				return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: rebuild %s", indexPath)
			}
			result.mirrorRebuild = true
		}
	}
	return result, nil
}

func lastBlockCRCValid(file *os.File, entry format.IndexEntry) bool {
	block, err := readAt(file, int64(entry.Offset), int(entry.Length))
	if err != nil {
		return false
	}
	header, ok := format.TryParseBlockHeader(block, 0, len(block))
	if !ok {
		return false
	}
	return format.BlockCRC(block, header) == header.CRC32
}

// footerMatches reports whether a valid footer starts at footerStart: its index offset must point right
// after the footer and its CRC must cover the 32-byte header plus the index offset.
func footerMatches(file *os.File, headerBytes []byte, footerStart int64, size int64) bool {
	if footerStart+format.SegmentFooterSize > size {
		return false
	}
	footer, err := readAt(file, footerStart, format.SegmentFooterSize)
	if err != nil {
		return false
	}
	indexOffset := int64(binary.LittleEndian.Uint64(footer[0:8]))
	if indexOffset != footerStart+format.SegmentFooterSize {
		return false
	}
	checksum := crc32.Update(crc32.ChecksumIEEE(headerBytes), crc32.IEEETable, footer[0:8])
	return checksum == binary.LittleEndian.Uint32(footer[8:])
}

func indexMirrorNeedsRebuild(indexPath string, entries []format.IndexEntry, blockRegionEnd int64, fileBytes int64) (bool, error) {
	content, err := os.ReadFile(indexPath)
	if err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: read %s", indexPath)
	}
	if fileBytes-blockRegionEnd != int64(format.SegmentFooterSize)+int64(len(content)) {
		return true, nil
	}
	mirrored, err := format.ParseIndexRegion(content, 0, len(content))
	if err != nil {
		return true, nil
	}
	if len(mirrored) != len(entries) {
		return true, nil
	}
	for index := range entries {
		expected := entries[index]
		actual := mirrored[index]
		if actual.MetricName != expected.MetricName ||
			actual.Offset != expected.Offset ||
			actual.Length != expected.Length ||
			actual.PointCount != expected.PointCount ||
			actual.TimestampMin != expected.TimestampMin ||
			actual.TimestampMax != expected.TimestampMax {
			return true, nil
		}
	}
	return false, nil
}

func readAt(file *os.File, offset int64, length int) ([]byte, error) {
	buffer := make([]byte, length)
	if _, err := io.ReadFull(io.NewSectionReader(file, offset, int64(length)), buffer); err != nil {
		return nil, err
	}
	return buffer, nil
}

func resolveDatabases(dataDir string, requested []string) ([]string, error) {
	if len(requested) > 0 {
		return requested, nil
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: list %s", dataDir)
	}
	databases := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !databaseNamePattern.MatchString(entry.Name()) {
			continue
		}
		databases = append(databases, entry.Name())
	}
	return databases, nil
}

func listDayDirectories(databaseDirectory string) ([]uint32, error) {
	entries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: list %s", databaseDirectory)
	}
	days := make([]uint32, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != 8 {
			continue
		}
		dateNumber, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil {
			continue
		}
		days = append(days, uint32(dateNumber))
	}
	return days, nil
}

func listSegmentSequences(dayDirectory string, dateNumber uint32) ([]int, error) {
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "recovery: list %s", dayDirectory)
	}
	sequences := make([]int, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := segmentNamePattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		if match[1] != fmt.Sprintf("%08d", dateNumber) {
			continue
		}
		sequence, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		sequences = append(sequences, sequence)
	}
	return sequences, nil
}
