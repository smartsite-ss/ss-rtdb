// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/codec"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/lock"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
)

// ReblockOptions configures one offline day reblock (same semantics as the Node implementation).
type ReblockOptions struct {
	// Apply false runs a dry run: the planned output is encoded to a temporary directory and
	// measured, then removed; no data-root file is modified.
	Apply bool
	// DateNumber restricts the rewrite to one yyyyMMdd day directory (nil = every day).
	DateNumber *uint32
	// TargetPoints is the target points per rewritten block (clamped 4096..65536; 0 = default).
	TargetPoints int
	// FormatVersion selects the written segment format (1 or 2); 0 preserves the day's source
	// version (the highest version among the day's segments).
	FormatVersion uint16
}

// ReblockSummary is the outcome of one offline reblock run (JSON fields identical on Node and Go).
type ReblockSummary struct {
	Database        string   `json:"database"`
	DryRun          bool     `json:"dryRun"`
	DateNumber      *uint32  `json:"dateNumber"`
	TargetPoints    int      `json:"targetPoints"`
	ScannedDays     int      `json:"scannedDays"`
	RewrittenDays   []uint32 `json:"rewrittenDays"`
	SkippedDays     []uint32 `json:"skippedDays"`
	ScannedSegments int      `json:"scannedSegments"`
	ScannedBlocks   int      `json:"scannedBlocks"`
	ScannedPoints   int64    `json:"scannedPoints"`
	WrittenSegments int      `json:"writtenSegments"`
	WrittenBlocks   int      `json:"writtenBlocks"`
	BeforeBytes     int64    `json:"beforeBytes"`
	AfterBytes      int64    `json:"afterBytes"`
	SavedBytes      int64    `json:"savedBytes"`
}

// reblockSeries accumulates one metric's points decoded from a day's segments.
type reblockSeries struct {
	valueType  codec.ValueType
	timestamps []int64
	f64        []float64
	i64        []int64
	bools      []bool
	strs       []string
	qualities  []uint8
	orders     []int64
}

func (s *reblockSeries) appendBlock(timestamps []int64, values codec.Values, quality []uint8, order *int64) error {
	if s.valueType == 0 {
		s.valueType = values.Type
	} else if s.valueType != values.Type {
		return fmt.Errorf("value type changed within the day: %d vs %d", s.valueType, values.Type)
	}
	for index, timestamp := range timestamps {
		s.timestamps = append(s.timestamps, timestamp)
		switch s.valueType {
		case codec.TypeFloat64:
			s.f64 = append(s.f64, values.F64[index])
		case codec.TypeInt64:
			s.i64 = append(s.i64, values.I64[index])
		case codec.TypeBool:
			s.bools = append(s.bools, values.Bool[index])
		case codec.TypeString:
			s.strs = append(s.strs, values.Str[index])
		}
		if index < len(quality) {
			s.qualities = append(s.qualities, quality[index])
		} else {
			s.qualities = append(s.qualities, 0)
		}
		s.orders = append(s.orders, *order)
		*order = *order + 1
	}
	return nil
}

// buildBlocks sorts the accumulated points, drops duplicate timestamps (keeping the first occurrence
// in source order, matching the query read path) and splits the result into target-size blocks.
func (s *reblockSeries) buildBlocks(metricName string, targetPoints int) []store.Block {
	count := len(s.timestamps)
	if count == 0 {
		return nil
	}
	order := make([]int, count)
	for index := range order {
		order[index] = index
	}
	sort.SliceStable(order, func(left, right int) bool {
		if s.timestamps[order[left]] != s.timestamps[order[right]] {
			return s.timestamps[order[left]] < s.timestamps[order[right]]
		}
		return s.orders[order[left]] < s.orders[order[right]]
	})
	unique := make([]int, 0, count)
	var lastTimestamp int64
	first := true
	for _, source := range order {
		timestamp := s.timestamps[source]
		if !first && timestamp == lastTimestamp {
			continue
		}
		first = false
		lastTimestamp = timestamp
		unique = append(unique, source)
	}

	blocks := make([]store.Block, 0, (len(unique)+targetPoints-1)/targetPoints)
	for start := 0; start < len(unique); start += targetPoints {
		end := start + targetPoints
		if end > len(unique) {
			end = len(unique)
		}
		selection := unique[start:end]
		pointCount := len(selection)
		timestamps := make([]int64, pointCount)
		qualities := make([]uint8, pointCount)
		hasQuality := false
		values := codec.Values{Type: s.valueType}
		switch s.valueType {
		case codec.TypeFloat64:
			values.F64 = make([]float64, pointCount)
		case codec.TypeInt64:
			values.I64 = make([]int64, pointCount)
		case codec.TypeBool:
			values.Bool = make([]bool, pointCount)
		case codec.TypeString:
			values.Str = make([]string, pointCount)
		}
		for position, source := range selection {
			timestamps[position] = s.timestamps[source]
			qualities[position] = s.qualities[source]
			if qualities[position] != 0 {
				hasQuality = true
			}
			switch s.valueType {
			case codec.TypeFloat64:
				values.F64[position] = s.f64[source]
			case codec.TypeInt64:
				values.I64[position] = s.i64[source]
			case codec.TypeBool:
				values.Bool[position] = s.bools[source]
			case codec.TypeString:
				values.Str[position] = s.strs[source]
			}
		}
		var quality []uint8
		if hasQuality {
			quality = qualities
		}
		blocks = append(blocks, store.Block{
			MetricName: metricName,
			ValueType:  s.valueType,
			Timestamps: timestamps,
			Values:     values,
			Quality:    quality,
		})
	}
	return blocks
}

// ReblockDatabase rewrites one database's day segments offline under the data root lock. It fails
// with E_DB_LOCKED while a server holds the lock.
func ReblockDatabase(dataDir string, database string, options ReblockOptions) (ReblockSummary, error) {
	if !store.ValidateDatabaseName(database) {
		return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeInvalidPoint, "Invalid database name: %s", database)
	}
	databaseDirectory := filepath.Join(dataDir, database)
	if !retention.DirectoryExists(databaseDirectory) {
		return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"Database does not exist: %s", databaseDirectory)
	}
	if options.FormatVersion != 0 && options.FormatVersion != format.FormatVersion && options.FormatVersion != format.FormatVersionV2 {
		return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeInvalidPoint,
			"Unsupported segment format version: %d", options.FormatVersion)
	}
	absoluteDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return ReblockSummary{}, err
	}
	dataRootLock, err := lock.New(absoluteDataDir)
	if err != nil {
		return ReblockSummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return ReblockSummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()
	return runReblock(dataDir, database, options)
}

func runReblock(dataDir string, database string, options ReblockOptions) (ReblockSummary, error) {
	targetPoints := options.TargetPoints
	if targetPoints == 0 {
		targetPoints = Defaults.BlockTargetPoints
	}
	if targetPoints < 4096 {
		targetPoints = 4096
	}
	if targetPoints > 65536 {
		targetPoints = 65536
	}
	summary := ReblockSummary{
		Database:      database,
		DryRun:        !options.Apply,
		DateNumber:    options.DateNumber,
		TargetPoints:  targetPoints,
		RewrittenDays: []uint32{},
		SkippedDays:   []uint32{},
	}
	days, err := store.ListDayDirectories(dataDir, database)
	if err != nil {
		return ReblockSummary{}, err
	}
	descriptors, err := store.ListSegments(dataDir, database)
	if err != nil {
		return ReblockSummary{}, err
	}
	descriptorByKey := make(map[string]store.SegmentDescriptor, len(descriptors))
	descriptorsByDay := make(map[uint32][]store.SegmentDescriptor)
	for _, descriptor := range descriptors {
		key := strconv.FormatUint(uint64(descriptor.DateNumber), 10) + "/" + strconv.Itoa(descriptor.Sequence)
		descriptorByKey[key] = descriptor
		descriptorsByDay[descriptor.DateNumber] = append(descriptorsByDay[descriptor.DateNumber], descriptor)
	}
	refs, err := store.ScanBlockRefs(dataDir, database)
	if err != nil {
		return ReblockSummary{}, err
	}
	refsByDay := make(map[uint32][]store.BlockRef)
	for _, ref := range refs {
		refsByDay[ref.DateNumber] = append(refsByDay[ref.DateNumber], ref)
	}
	changedDays := make(map[uint32]struct{})

	for _, day := range days {
		if options.DateNumber != nil && day != *options.DateNumber {
			continue
		}
		summary.ScannedDays++
		dayDirectory := retention.DayDirectoryPath(dataDir, database, day)
		walPath := filepath.Join(dayDirectory, fmt.Sprintf("%08d.wal", day))
		if info, statErr := os.Stat(walPath); statErr == nil && info.Size() > 0 {
			summary.SkippedDays = append(summary.SkippedDays, day)
			continue
		}
		// The reserved backfill sidecar (`yyyyMMdd.bfill.seg`) is not part of the normal segment
		// sequences; skip such days rather than dropping or duplicating their data.
		if _, statErr := os.Stat(filepath.Join(dayDirectory, format.FormatBackfillSegmentFileName(day))); statErr == nil {
			summary.SkippedDays = append(summary.SkippedDays, day)
			continue
		}
		dayRefs := refsByDay[day]
		if len(dayRefs) == 0 {
			continue
		}

		oldFiles := make([]string, 0, len(descriptorsByDay[day])*2)
		beforeBytes := int64(0)
		dayVersion := uint16(format.FormatVersion)
		segmentsWithBlocks := make(map[int]struct{})
		for _, descriptor := range descriptorsByDay[day] {
			if info, statErr := os.Stat(descriptor.SegmentPath); statErr == nil {
				oldFiles = append(oldFiles, descriptor.SegmentPath)
				beforeBytes += info.Size()
				if info.Size() >= int64(format.SegmentHeaderSize) {
					head := make([]byte, format.SegmentHeaderSize)
					if file, openErr := os.Open(descriptor.SegmentPath); openErr == nil {
						if _, readErr := file.ReadAt(head, 0); readErr == nil {
							if header, parseErr := format.ParseHeader(head); parseErr == nil && header.Version > dayVersion {
								dayVersion = header.Version
							}
						}
						_ = file.Close()
					}
				}
			}
			if info, statErr := os.Stat(descriptor.IndexPath); statErr == nil {
				oldFiles = append(oldFiles, descriptor.IndexPath)
				beforeBytes += info.Size()
			}
		}
		if len(oldFiles) == 0 {
			continue
		}

		seriesByMetric := make(map[string]*reblockSeries)
		order := int64(0)
		for _, ref := range dayRefs {
			key := strconv.FormatUint(uint64(ref.DateNumber), 10) + "/" + strconv.Itoa(ref.Sequence)
			descriptor, ok := descriptorByKey[key]
			if !ok {
				return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeCorruptSegment,
					"segment %08d/%03d of %s is missing while its block is indexed", ref.DateNumber, ref.Sequence, database)
			}
			raw, readErr := store.ReadBlockBytes(descriptor, ref.Offset, ref.Length)
			if readErr != nil {
				return ReblockSummary{}, readErr
			}
			header, parsed := format.TryParseBlockHeader(raw, 0, len(raw))
			if !parsed || header.TotalLength != int64(len(raw)) {
				return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeCorruptBlock,
					"Invalid block header during reblock: %s@%d", descriptor.SegmentPath, ref.Offset)
			}
			if format.BlockCRC(raw, header) != header.CRC32 {
				return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeCorruptBlock,
					"Block data CRC verification failed during reblock: %s@%d", descriptor.SegmentPath, ref.Offset)
			}
			timestamps, values, quality, decodeErr := format.DecodeBlock(raw, header)
			if decodeErr != nil {
				return ReblockSummary{}, rtdberrors.Wrap(rtdberrors.CodeCorruptBlock, decodeErr,
					"decode block %s@%d (metric %s)", descriptor.SegmentPath, ref.Offset, header.MetricName)
			}
			series := seriesByMetric[header.MetricName]
			if series == nil {
				series = &reblockSeries{}
				seriesByMetric[header.MetricName] = series
			}
			if appendErr := series.appendBlock(timestamps, values, quality, &order); appendErr != nil {
				return ReblockSummary{}, rtdberrors.New(rtdberrors.CodeTypeMismatch,
					"metric %s in %s: %v", header.MetricName, descriptor.SegmentPath, appendErr)
			}
			segmentsWithBlocks[ref.Sequence] = struct{}{}
			summary.ScannedBlocks++
			summary.ScannedPoints += int64(ref.PointCount)
		}
		summary.ScannedSegments += len(segmentsWithBlocks)
		summary.BeforeBytes += beforeBytes
		if len(seriesByMetric) == 0 {
			continue
		}

		metricNames := make([]string, 0, len(seriesByMetric))
		for name := range seriesByMetric {
			metricNames = append(metricNames, name)
		}
		sort.Strings(metricNames)
		blocks := make([]store.Block, 0, len(metricNames))
		for _, name := range metricNames {
			blocks = append(blocks, seriesByMetric[name].buildBlocks(name, targetPoints)...)
		}
		version := dayVersion
		if options.FormatVersion != 0 {
			version = options.FormatVersion
		}

		tempRoot := filepath.Join(filepath.Join(dataDir, database),
			".reblock-tmp-"+strconv.Itoa(os.Getpid())+"-"+strconv.FormatInt(time.Now().UnixNano(), 10))
		if mkErr := os.MkdirAll(tempRoot, 0o755); mkErr != nil {
			return ReblockSummary{}, rtdberrors.Wrap(rtdberrors.CodeIO, mkErr, "create reblock temp directory %s", tempRoot)
		}
		writtenBlocks, writtenSegments, afterBytes, tempErr := writeReblockTemp(tempRoot, database, day, version, blocks)
		if tempErr == nil {
			summary.WrittenBlocks += writtenBlocks
			summary.WrittenSegments += writtenSegments
			summary.AfterBytes += afterBytes
			summary.RewrittenDays = append(summary.RewrittenDays, day)
			if options.Apply {
				if applyErr := applyReblockDay(tempRoot, database, day, dayDirectory, oldFiles); applyErr != nil {
					tempErr = applyErr
				} else {
					changedDays[day] = struct{}{}
				}
			}
		}
		_ = os.RemoveAll(tempRoot)
		if tempErr != nil {
			return ReblockSummary{}, tempErr
		}
	}

	summary.SavedBytes = summary.BeforeBytes - summary.AfterBytes
	if options.Apply && len(changedDays) > 0 {
		if _, refreshErr := store.RefreshDatabaseMetrics(store.DatabaseMetricsRefreshOptions{
			DataDir:      dataDir,
			Database:     database,
			ExcludedDays: map[uint32]struct{}{},
			ForcedDays:   changedDays,
			Persist:      true,
		}); refreshErr != nil {
			return ReblockSummary{}, refreshErr
		}
	}
	return summary, nil
}

// writeReblockTemp encodes the blocks into the temporary day directory and returns the number of
// blocks, the number of `.seg` files and the total bytes of the written files.
func writeReblockTemp(tempRoot string, database string, day uint32, version uint16, blocks []store.Block) (int, int, int64, error) {
	result, err := store.WriteSegments(store.Options{
		DataDir:       tempRoot,
		Database:      database,
		Date:          day,
		StartSequence: 1,
		FormatVersion: version,
	}, blocks)
	if err != nil {
		return 0, 0, 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "encode reblocked segments for day %d", day)
	}
	tempDayDirectory := filepath.Join(tempRoot, database, fmt.Sprintf("%08d", day))
	entries, err := os.ReadDir(tempDayDirectory)
	if err != nil {
		return 0, 0, 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "read reblock temp directory %s", tempDayDirectory)
	}
	segmentCount := 0
	totalBytes := int64(0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".seg") && !strings.HasSuffix(name, ".idx") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return 0, 0, 0, rtdberrors.Wrap(rtdberrors.CodeIO, infoErr, "stat reblock temp file %s", name)
		}
		totalBytes += info.Size()
		if strings.HasSuffix(name, ".seg") {
			segmentCount++
		}
	}
	writtenBlocks := 0
	for _, segment := range result.Segments {
		writtenBlocks += segment.BlockCount
	}
	return writtenBlocks, segmentCount, totalBytes, nil
}

// applyReblockDay swaps the day's old segment/index files with the temporary set, restoring the
// backup if any rename fails.
func applyReblockDay(tempRoot string, database string, day uint32, dayDirectory string, oldFiles []string) error {
	tempDayDirectory := filepath.Join(tempRoot, database, fmt.Sprintf("%08d", day))
	entries, err := os.ReadDir(tempDayDirectory)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "read reblock temp directory %s", tempDayDirectory)
	}
	newNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".seg") || strings.HasSuffix(name, ".idx") {
			newNames = append(newNames, name)
		}
	}
	sort.Strings(newNames)

	type movedFile struct {
		original string
		backup   string
	}
	backups := make([]movedFile, 0, len(oldFiles))
	placed := make([]string, 0, len(newNames))
	restore := func() {
		for _, target := range placed {
			_ = os.Remove(target)
		}
		for index := len(backups) - 1; index >= 0; index-- {
			backup := backups[index]
			if _, statErr := os.Stat(backup.backup); statErr == nil {
				_ = os.Rename(backup.backup, backup.original)
			}
		}
	}
	for _, oldPath := range oldFiles {
		backupPath := oldPath + ".reblock-old"
		if renameErr := os.Rename(oldPath, backupPath); renameErr != nil {
			restore()
			return rtdberrors.Wrap(rtdberrors.CodeIO, renameErr, "move %s to backup", oldPath)
		}
		backups = append(backups, movedFile{original: oldPath, backup: backupPath})
	}
	for _, name := range newNames {
		target := filepath.Join(dayDirectory, name)
		if renameErr := os.Rename(filepath.Join(tempDayDirectory, name), target); renameErr != nil {
			restore()
			return rtdberrors.Wrap(rtdberrors.CodeIO, renameErr, "install reblocked segment %s", target)
		}
		placed = append(placed, target)
	}
	for _, backup := range backups {
		if removeErr := os.Remove(backup.backup); removeErr != nil && !os.IsNotExist(removeErr) {
			// Leftover `.reblock-old` files are ignored by scanners; keep the rewrite result.
		}
	}
	return nil
}
