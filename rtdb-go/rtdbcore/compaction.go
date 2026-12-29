// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/lock"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
)

// Offline fine-grained retention compaction (mirrors rtdb-node/packages/core/src/compaction.ts):
// rewrites day segments dropping blocks whose metric retention has expired for that day.
//
// Retention rules (see retention.go): the longest matching retention.json prefix rule wins,
// otherwise the database-level retentionDays override, otherwise the caller-supplied global default.
// A day directory is deleted whole when no segment remains; days whose WAL is non-empty are skipped
// so unflushed accepted points are never dropped. With Expire=false the run only plans the drops
// (dry run: no file is modified). All rewrites go through atomicfile.Write; a rewritten segment
// keeps the remaining blocks byte-for-byte, recomputes header flags / Footer CRC / index region and
// rewrites the `.idx` mirror. Derived metadata is refreshed for the changed days after the rewrite.

// CompactionOptions configures CompactDatabase.
type CompactionOptions struct {
	// Expire false runs a dry run: it reports planned drops without modifying any file.
	Expire bool
	// DateNumber restricts the rewrite to one yyyyMMdd day directory (nil = every day).
	DateNumber *uint32
	// DefaultRetentionDays is the global default used when retention.json has no valid retentionDays.
	DefaultRetentionDays int
	// NowMs is a clock override for tests (ms epoch; 0 = time.Now).
	NowMs int64
}

// CompactionSummary is the compaction result (JSON fields identical to the Node implementation).
type CompactionSummary struct {
	Database          string   `json:"database"`
	Expire            bool     `json:"expire"`
	DryRun            bool     `json:"dryRun"`
	DateNumber        *uint32  `json:"dateNumber"`
	ScannedDays       int      `json:"scannedDays"`
	RewrittenSegments int      `json:"rewrittenSegments"`
	DeletedSegments   int      `json:"deletedSegments"`
	DroppedBlocks     int64    `json:"droppedBlocks"`
	DroppedPoints     int64    `json:"droppedPoints"`
	DeletedDays       []uint32 `json:"deletedDays"`
	SkippedDays       []uint32 `json:"skippedDays"`
	FreedBytes        int64    `json:"freedBytes"`
}

// compactionSegmentEntry is one block discovered by the repair-style sequential block scan.
type compactionSegmentEntry struct {
	metricName   string
	offset       uint64
	length       uint64
	pointCount   uint32
	timestampMin int64
	timestampMax int64
}

// compactionSegmentInspection is the scan result of one segment file.
type compactionSegmentInspection struct {
	segmentFilePath string
	indexFilePath   string
	fileBytes       int64
	sealed          bool
	entries         []compactionSegmentEntry
}

var compactionSegmentFilePattern = regexp.MustCompile(`^([0-9]{8})-([0-9]{3})\.seg$`)

// CompactDatabase compacts one database offline under the data root lock. It returns the summary
// (same JSON fields on Node and Go) and fails with E_DB_LOCKED while a server holds the lock.
func CompactDatabase(dataDir string, database string, options CompactionOptions) (CompactionSummary, error) {
	if !store.ValidateDatabaseName(database) {
		return CompactionSummary{}, rtdberrors.New(rtdberrors.CodeInvalidPoint, "Invalid database name: %s", database)
	}
	databaseDirectory := filepath.Join(dataDir, database)
	if !retention.DirectoryExists(databaseDirectory) {
		return CompactionSummary{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"Database does not exist: %s", databaseDirectory)
	}
	absoluteDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return CompactionSummary{}, err
	}
	dataRootLock, err := lock.New(absoluteDataDir)
	if err != nil {
		return CompactionSummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return CompactionSummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()
	return runCompaction(dataDir, database, options)
}

func runCompaction(dataDir string, database string, options CompactionOptions) (CompactionSummary, error) {
	databaseDirectory := filepath.Join(dataDir, database)
	policy, _, err := retention.ReadRetentionPolicy(databaseDirectory)
	if err != nil {
		return CompactionSummary{}, err
	}
	fallbackDays := options.DefaultRetentionDays
	if fallbackDays < 0 {
		fallbackDays = 0
	}
	databaseDays := fallbackDays
	if policy.RetentionDays != nil {
		databaseDays = *policy.RetentionDays
	}
	effectivePolicy := retention.RetentionPolicy{
		RetentionDays: &databaseDays,
		Prefixes:      policy.Prefixes,
	}
	nowMs := options.NowMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	summary := CompactionSummary{
		Database:    database,
		Expire:      options.Expire,
		DryRun:      !options.Expire,
		DateNumber:  options.DateNumber,
		DeletedDays: []uint32{},
		SkippedDays: []uint32{},
	}

	allDays, err := store.ListDayDirectories(dataDir, database)
	if err != nil {
		return CompactionSummary{}, err
	}
	descriptors, err := store.ListSegments(dataDir, database)
	if err != nil {
		return CompactionSummary{}, err
	}
	segmentsByDay := make(map[uint32][]store.SegmentDescriptor)
	for _, descriptor := range descriptors {
		segmentsByDay[descriptor.DateNumber] = append(segmentsByDay[descriptor.DateNumber], descriptor)
	}
	changedDays := make(map[uint32]struct{})

	for _, day := range allDays {
		if options.DateNumber != nil && day != *options.DateNumber {
			continue
		}
		summary.ScannedDays++
		dayDirectory := filepath.Join(databaseDirectory, fmt.Sprintf("%08d", day))
		walPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d.wal", day))
		if info, statErr := os.Stat(walPath); statErr == nil && info.Size() > 0 {
			summary.SkippedDays = append(summary.SkippedDays, day)
			continue
		}
		daySegments := segmentsByDay[day]
		if len(daySegments) == 0 {
			continue
		}
		dayChanged := false
		for _, descriptor := range daySegments {
			inspection, inspectErr := inspectCompactionSegment(descriptor)
			if inspectErr != nil {
				return CompactionSummary{}, inspectErr
			}
			if inspection == nil {
				continue
			}
			expiredEntries := make([]bool, len(inspection.entries))
			droppedIndexes := make([]int, 0)
			for index, entry := range inspection.entries {
				expiredEntries[index] = retention.IsDayDirectoryExpired(day,
					retention.EffectiveRetentionDays(effectivePolicy, entry.metricName, fallbackDays), nowMs)
				if expiredEntries[index] {
					droppedIndexes = append(droppedIndexes, index)
				}
			}
			if len(droppedIndexes) == 0 {
				continue
			}
			keptEntries := make([]compactionSegmentEntry, 0, len(inspection.entries)-len(droppedIndexes))
			for index, entry := range inspection.entries {
				if !expiredEntries[index] {
					keptEntries = append(keptEntries, entry)
				}
			}
			var droppedPoints int64
			for _, index := range droppedIndexes {
				droppedPoints += int64(inspection.entries[index].pointCount)
			}
			summary.DroppedBlocks += int64(len(droppedIndexes))
			summary.DroppedPoints += droppedPoints
			if len(keptEntries) == 0 {
				summary.DeletedSegments++
			} else {
				summary.RewrittenSegments++
			}
			if !options.Expire {
				continue
			}

			segmentBytes, readErr := os.ReadFile(inspection.segmentFilePath)
			if readErr != nil {
				if os.IsNotExist(readErr) {
					continue
				}
				return CompactionSummary{}, rtdberrors.Wrap(rtdberrors.CodeIO, readErr,
					"Failed to read the segment file %s", inspection.segmentFilePath)
			}
			fileInfo, statErr := os.Stat(inspection.segmentFilePath)
			if statErr != nil {
				return CompactionSummary{}, rtdberrors.Wrap(rtdberrors.CodeIO, statErr,
					"Failed to stat the segment file %s", inspection.segmentFilePath)
			}
			oldTotalBytes := fileInfo.Size() + indexFileBytes(inspection.indexFilePath)

			if len(keptEntries) == 0 {
				if removeErr := removeFileQuietly(inspection.segmentFilePath); removeErr != nil {
					return CompactionSummary{}, removeErr
				}
				if removeErr := removeFileQuietly(inspection.indexFilePath); removeErr != nil {
					return CompactionSummary{}, removeErr
				}
				summary.FreedBytes += oldTotalBytes
				dayChanged = true
				continue
			}

			rebuiltSegmentBytes, indexRegionBytes, rebuildErr := rebuildCompactionSegment(segmentBytes, keptEntries, inspection.sealed)
			if rebuildErr != nil {
				return CompactionSummary{}, rebuildErr
			}
			newTotalBytes := int64(len(rebuiltSegmentBytes))
			if indexRegionBytes != nil {
				newTotalBytes += int64(len(indexRegionBytes))
			}
			if writeErr := writeCompactionFile(inspection.segmentFilePath, rebuiltSegmentBytes); writeErr != nil {
				return CompactionSummary{}, writeErr
			}
			if indexRegionBytes != nil {
				if writeErr := writeCompactionFile(inspection.indexFilePath, indexRegionBytes); writeErr != nil {
					return CompactionSummary{}, writeErr
				}
			} else if removeErr := removeFileQuietly(inspection.indexFilePath); removeErr != nil {
				return CompactionSummary{}, removeErr
			}
			summary.FreedBytes += oldTotalBytes - newTotalBytes
			dayChanged = true
		}

		if !options.Expire || !dayChanged {
			continue
		}
		remaining, listErr := compactionDaySegmentCount(dayDirectory, day)
		if listErr != nil {
			return CompactionSummary{}, listErr
		}
		if remaining == 0 {
			freed, deleteErr := retention.DeleteDayDirectory(dayDirectory)
			if deleteErr != nil {
				return CompactionSummary{}, deleteErr
			}
			summary.FreedBytes += freed
			summary.DeletedDays = append(summary.DeletedDays, day)
		} else {
			changedDays[day] = struct{}{}
		}
	}

	if options.Expire && (len(changedDays) > 0 || len(summary.DeletedDays) > 0) {
		if _, refreshErr := store.RefreshDatabaseMetrics(store.DatabaseMetricsRefreshOptions{
			DataDir:      dataDir,
			Database:     database,
			ExcludedDays: map[uint32]struct{}{},
			ForcedDays:   changedDays,
			Persist:      true,
		}); refreshErr != nil {
			return CompactionSummary{}, refreshErr
		}
	}
	sort.Slice(summary.DeletedDays, func(left, right int) bool { return summary.DeletedDays[left] < summary.DeletedDays[right] })
	sort.Slice(summary.SkippedDays, func(left, right int) bool { return summary.SkippedDays[left] < summary.SkippedDays[right] })
	return summary, nil
}

// inspectCompactionSegment mirrors SegmentReader.inspectSegment: always scans blocks sequentially
// (ignoring `.idx`), re-checks the last block data CRC, and decides `sealed` from a valid Footer at
// the scanned block region end. Returns nil when the segment file does not exist.
func inspectCompactionSegment(descriptor store.SegmentDescriptor) (*compactionSegmentInspection, error) {
	bytes, err := os.ReadFile(descriptor.SegmentPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "Failed to read the segment file %s", descriptor.SegmentPath)
	}
	fileBytes := len(bytes)
	inspection := &compactionSegmentInspection{
		segmentFilePath: descriptor.SegmentPath,
		indexFilePath:   descriptor.IndexPath,
		fileBytes:       int64(fileBytes),
		entries:         []compactionSegmentEntry{},
	}
	if fileBytes < format.SegmentHeaderSize {
		return inspection, nil
	}
	if _, headerErr := format.ParseHeader(bytes[:format.SegmentHeaderSize]); headerErr != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, headerErr,
			"Invalid segment header: %s", descriptor.SegmentPath)
	}

	type scannedBlock struct {
		header   format.BlockHeader
		offset   int
		rawBytes []byte
	}
	blocks := make([]scannedBlock, 0, 16)
	offset := format.SegmentHeaderSize
	regionEnd := format.SegmentHeaderSize
	for offset+2 <= fileBytes {
		if compactionFooterMatches(bytes, offset) {
			regionEnd = offset
			break
		}
		metricLength := int(binary.LittleEndian.Uint16(bytes[offset:]))
		if metricLength < 1 {
			regionEnd = offset
			break
		}
		headerLength := metricLength + format.BlockHeaderFixedSize
		if offset+headerLength > fileBytes {
			regionEnd = offset
			break
		}
		fields := offset + 2 + metricLength
		pointCount := binary.LittleEndian.Uint32(bytes[fields:])
		timestampRawLength := binary.LittleEndian.Uint32(bytes[fields+7:])
		valueRawLength := binary.LittleEndian.Uint32(bytes[fields+11:])
		flags := binary.LittleEndian.Uint16(bytes[fields+31:])
		reserved := binary.LittleEndian.Uint16(bytes[fields+33:])
		totalLength := headerLength + int(timestampRawLength) + int(valueRawLength)
		if flags&format.BlockFlagQualityPresent != 0 {
			if flags&format.BlockFlagQualitySparse != 0 {
				totalLength += int(reserved)
			} else {
				totalLength += int(pointCount)
			}
		}
		if flags&format.BlockFlagReceivedTime != 0 {
			totalLength += format.BlockReceivedWindowSize
		}
		if offset+totalLength > fileBytes {
			regionEnd = offset
			break
		}
		blockBytes := bytes[offset : offset+totalLength]
		header, ok := format.TryParseBlockHeader(blockBytes, 0, totalLength)
		if !ok {
			regionEnd = offset
			break
		}
		blocks = append(blocks, scannedBlock{header: *header, offset: offset, rawBytes: blockBytes})
		offset += totalLength
		regionEnd = offset
	}

	// Last block data CRC re-check (power-loss half-block truncation criterion).
	if len(blocks) > 0 {
		last := blocks[len(blocks)-1]
		if format.BlockCRC(last.rawBytes, &last.header) != last.header.CRC32 {
			blocks = blocks[:len(blocks)-1]
			if len(blocks) == 0 {
				regionEnd = format.SegmentHeaderSize
			} else {
				previous := blocks[len(blocks)-1]
				regionEnd = previous.offset + int(previous.header.TotalLength)
			}
		}
	}

	for _, block := range blocks {
		inspection.entries = append(inspection.entries, compactionSegmentEntry{
			metricName:   block.header.MetricName,
			offset:       uint64(block.offset),
			length:       uint64(block.header.TotalLength),
			pointCount:   block.header.PointCount,
			timestampMin: block.header.TimestampMin,
			timestampMax: block.header.TimestampMax,
		})
	}
	inspection.sealed = compactionFooterMatches(bytes, regionEnd)
	return inspection, nil
}

// compactionFooterMatches verifies a Footer (layout + CRC over the segment header) at footerStart.
func compactionFooterMatches(segmentBytes []byte, footerStart int) bool {
	if footerStart < format.SegmentHeaderSize || footerStart+format.SegmentFooterSize > len(segmentBytes) {
		return false
	}
	indexOffset := int64(binary.LittleEndian.Uint64(segmentBytes[footerStart:]))
	if indexOffset != int64(footerStart+format.SegmentFooterSize) {
		return false
	}
	expected, err := format.FooterCRC(segmentBytes[:format.SegmentHeaderSize], indexOffset)
	if err != nil {
		return false
	}
	actual := binary.LittleEndian.Uint32(segmentBytes[footerStart+8:])
	return expected == actual
}

// rebuildCompactionSegment copies the kept blocks in original order, recomputes the whole-block
// zlib / backfill header flags, offsets, Footer CRC and the index region.
func rebuildCompactionSegment(originalSegmentBytes []byte, keptEntries []compactionSegmentEntry, sealed bool) ([]byte, []byte, error) {
	headerBytes := make([]byte, format.SegmentHeaderSize)
	copy(headerBytes, originalSegmentBytes[:format.SegmentHeaderSize])
	segmentHeader, headerErr := format.ParseHeader(headerBytes)
	if headerErr != nil {
		return nil, nil, rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, headerErr, "Invalid segment header during compaction")
	}
	flags := uint16(0)
	blockParts := make([][]byte, 0, len(keptEntries))
	newEntries := make([]format.IndexEntry, 0, len(keptEntries))
	offset := format.SegmentHeaderSize
	for _, entry := range keptEntries {
		if entry.offset+entry.length > uint64(len(originalSegmentBytes)) {
			return nil, nil, rtdberrors.New(rtdberrors.CodeCorruptBlock,
				"Invalid block header during compaction: block out of range at offset %d", entry.offset)
		}
		blockBytes := originalSegmentBytes[entry.offset : entry.offset+entry.length]
		blockHeader, ok := format.TryParseBlockHeader(blockBytes, 0, len(blockBytes))
		if !ok || blockHeader.TotalLength != int64(len(blockBytes)) {
			return nil, nil, rtdberrors.New(rtdberrors.CodeCorruptBlock,
				"Invalid block header during compaction: block at offset %d", entry.offset)
		}
		if blockHeader.ValueCodecID == 4 {
			flags |= format.SegmentFlagZlibBlock
		}
		if blockHeader.Flags&format.BlockFlagBackfill != 0 {
			flags |= format.SegmentFlagHasBackfillBlock
		}
		blockCopy := make([]byte, len(blockBytes))
		copy(blockCopy, blockBytes)
		blockParts = append(blockParts, blockCopy)
		newEntries = append(newEntries, format.IndexEntry{
			MetricName:   blockHeader.MetricName,
			Offset:       uint64(offset),
			Length:       uint64(len(blockBytes)),
			PointCount:   entry.pointCount,
			TimestampMin: entry.timestampMin,
			TimestampMax: entry.timestampMax,
		})
		offset += len(blockBytes)
	}
	binary.LittleEndian.PutUint16(headerBytes[0x0a:], flags)

	if !sealed {
		parts := make([][]byte, 0, 1+len(blockParts))
		parts = append(parts, headerBytes)
		parts = append(parts, blockParts...)
		return concatCompactionBytes(parts), nil, nil
	}
	footerStart := offset
	indexOffset := int64(footerStart) + format.SegmentFooterSize
	footerBytes, err := format.EncodeFooter(headerBytes, indexOffset)
	if err != nil {
		return nil, nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "Failed to encode the segment footer")
	}
	indexRegionBytes, err := format.EncodeIndexRegionVersion(newEntries, segmentHeader.Version)
	if err != nil {
		return nil, nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "Failed to encode the segment index region")
	}
	parts := make([][]byte, 0, 2+len(blockParts))
	parts = append(parts, headerBytes)
	parts = append(parts, blockParts...)
	parts = append(parts, footerBytes, indexRegionBytes)
	// Format v2 seals without the `.idx` mirror: return nil so the caller removes any stale mirror.
	if segmentHeader.Version == format.FormatVersionV2 {
		return concatCompactionBytes(parts), nil, nil
	}
	return concatCompactionBytes(parts), indexRegionBytes, nil
}

func concatCompactionBytes(parts [][]byte) []byte {
	total := 0
	for _, part := range parts {
		total += len(part)
	}
	out := make([]byte, total)
	cursor := 0
	for _, part := range parts {
		copy(out[cursor:], part)
		cursor += len(part)
	}
	return out
}

func writeCompactionFile(filePath string, content []byte) error {
	if err := atomicfile.Write(filePath, content, 0o644); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "Failed to rewrite the segment file %s", filePath)
	}
	return nil
}

func removeFileQuietly(filePath string) error {
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "Failed to delete the file %s", filePath)
	}
	return nil
}

func indexFileBytes(filePath string) int64 {
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

// compactionDaySegmentCount counts the primary `yyyyMMdd-NNN.seg` files left in one day directory.
func compactionDaySegmentCount(dayDirectory string, day uint32) (int, error) {
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "Failed to read the day directory %s", dayDirectory)
	}
	dayLabel := strconv.FormatUint(uint64(day), 10)
	if len(dayLabel) < 8 {
		dayLabel = fmt.Sprintf("%08d", day)
	}
	count := 0
	for _, entry := range entries {
		matches := compactionSegmentFilePattern.FindStringSubmatch(entry.Name())
		if matches == nil || matches[1] != dayLabel {
			continue
		}
		if sequence, err := strconv.Atoi(matches[2]); err == nil && sequence >= 1 {
			count++
		}
	}
	return count, nil
}
