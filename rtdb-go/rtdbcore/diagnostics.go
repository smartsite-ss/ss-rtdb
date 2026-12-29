// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// parseDiagnosticsDayFolder parses a `yyyyMMdd` day directory name into a date number.
func parseDiagnosticsDayFolder(name string) (uint32, bool) {
	if len(name) != 8 {
		return 0, false
	}
	for index := 0; index < len(name); index++ {
		if name[index] < '0' || name[index] > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseUint(name, 10, 32)
	if err != nil {
		return 0, false
	}
	day := uint32(value)
	if _, err := format.TimestampFromDateNumber(day); err != nil {
		return 0, false
	}
	return day, true
}

// DiagnosticsTotals is the read-only block-level storage summary shared by `rtdbctl diagnose`
// (mirrors rtdb-node/packages/core/src/diagnostics.ts). Ratios are fractions in [0, 1] (0 when
// there are no segment bytes), rounded to six decimals; AvgPointsPerBlock is rounded to two.
type DiagnosticsTotals struct {
	Segments           int            `json:"segments"`
	SealedSegments     int            `json:"sealedSegments"`
	UnsealedSegments   int            `json:"unsealedSegments"`
	CorruptSegments    int            `json:"corruptSegments"`
	Blocks             int64          `json:"blocks"`
	Points             int64          `json:"points"`
	AvgPointsPerBlock  float64        `json:"avgPointsPerBlock"`
	SegmentBytes       int64          `json:"segmentBytes"`
	BlockBytes         int64          `json:"blockBytes"`
	BlockHeaderBytes   int64          `json:"blockHeaderBytes"`
	IndexRegionBytes   int64          `json:"indexRegionBytes"`
	IndexMirrorBytes   int64          `json:"indexMirrorBytes"`
	TrailingBytes      int64          `json:"trailingBytes"`
	BlockHeaderRatio   float64        `json:"blockHeaderRatio"`
	IndexRegionRatio   float64        `json:"indexRegionRatio"`
	IndexMirrorRatio   float64        `json:"indexMirrorRatio"`
	QualityBlocks      int64          `json:"qualityBlocks"`
	ReceivedTimeBlocks int64          `json:"receivedTimeBlocks"`
	BackfillBlocks     int64          `json:"backfillBlocks"`
	TimestampCodecs    map[string]int `json:"timestampCodecs"`
	ValueCodecs        map[string]int `json:"valueCodecs"`
	ValueTypes         map[string]int `json:"valueTypes"`
}

// DayDiagnostics is one day directory's diagnostics summary.
type DayDiagnostics struct {
	Day          uint32   `json:"day"`
	SegmentFiles []string `json:"segmentFiles"`
	DiagnosticsTotals
}

// DatabaseDiagnostics is one database's diagnostics summary.
type DatabaseDiagnostics struct {
	Database string            `json:"database"`
	Days     []DayDiagnostics  `json:"days"`
	Totals   DiagnosticsTotals `json:"totals"`
}

// DiagnosticsReport is the root payload of `rtdbctl diagnose --json`.
type DiagnosticsReport struct {
	DataDir   string                `json:"dataDir"`
	Databases []DatabaseDiagnostics `json:"databases"`
	Totals    DiagnosticsTotals     `json:"totals"`
}

func newDiagnosticsTotals() DiagnosticsTotals {
	return DiagnosticsTotals{
		TimestampCodecs: map[string]int{},
		ValueCodecs:     map[string]int{},
		ValueTypes:      map[string]int{},
	}
}

func addDiagnosticsInto(target *DiagnosticsTotals, source DiagnosticsTotals) {
	target.Segments += source.Segments
	target.SealedSegments += source.SealedSegments
	target.UnsealedSegments += source.UnsealedSegments
	target.CorruptSegments += source.CorruptSegments
	target.Blocks += source.Blocks
	target.Points += source.Points
	target.SegmentBytes += source.SegmentBytes
	target.BlockBytes += source.BlockBytes
	target.BlockHeaderBytes += source.BlockHeaderBytes
	target.IndexRegionBytes += source.IndexRegionBytes
	target.IndexMirrorBytes += source.IndexMirrorBytes
	target.TrailingBytes += source.TrailingBytes
	target.QualityBlocks += source.QualityBlocks
	target.ReceivedTimeBlocks += source.ReceivedTimeBlocks
	target.BackfillBlocks += source.BackfillBlocks
	for key, count := range source.TimestampCodecs {
		target.TimestampCodecs[key] += count
	}
	for key, count := range source.ValueCodecs {
		target.ValueCodecs[key] += count
	}
	for key, count := range source.ValueTypes {
		target.ValueTypes[key] += count
	}
}

func roundDiagnostics(value float64, digits int) float64 {
	scale := math.Pow10(digits)
	return math.Round(value*scale) / scale
}

func finalizeDiagnostics(target *DiagnosticsTotals) {
	if target.Blocks == 0 {
		target.AvgPointsPerBlock = 0
	} else {
		target.AvgPointsPerBlock = roundDiagnostics(float64(target.Points)/float64(target.Blocks), 2)
	}
	if target.SegmentBytes == 0 {
		target.BlockHeaderRatio = 0
		target.IndexRegionRatio = 0
		target.IndexMirrorRatio = 0
	} else {
		target.BlockHeaderRatio = roundDiagnostics(float64(target.BlockHeaderBytes)/float64(target.SegmentBytes), 6)
		target.IndexRegionRatio = roundDiagnostics(float64(target.IndexRegionBytes)/float64(target.SegmentBytes), 6)
		target.IndexMirrorRatio = roundDiagnostics(float64(target.IndexMirrorBytes)/float64(target.SegmentBytes), 6)
	}
	if target.TimestampCodecs == nil {
		target.TimestampCodecs = map[string]int{}
	}
	if target.ValueCodecs == nil {
		target.ValueCodecs = map[string]int{}
	}
	if target.ValueTypes == nil {
		target.ValueTypes = map[string]int{}
	}
}

func scanDiagnosticsSegment(segmentPath string, indexPath string, totals *DiagnosticsTotals) {
	file, err := os.Open(segmentPath)
	if err != nil {
		totals.CorruptSegments++
		return
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		totals.CorruptSegments++
		return
	}
	segmentBytes := info.Size()
	totals.SegmentBytes += segmentBytes
	if indexInfo, statErr := os.Stat(indexPath); statErr == nil && indexInfo.Mode().IsRegular() {
		totals.IndexMirrorBytes += indexInfo.Size()
	}
	if segmentBytes < format.SegmentHeaderSize {
		totals.CorruptSegments++
		return
	}
	headerBytes := make([]byte, format.SegmentHeaderSize)
	if _, err := file.ReadAt(headerBytes, 0); err != nil {
		totals.CorruptSegments++
		return
	}
	if _, err := format.ParseHeader(headerBytes); err != nil {
		totals.CorruptSegments++
		return
	}

	sealed := false
	blockRegionEnd := segmentBytes
	indexRegionBytes := int64(0)
	footerBytes := make([]byte, format.SegmentFooterSize)
	footerMatchesAt := func(offset int64) bool {
		if offset < int64(format.SegmentHeaderSize) || offset+format.SegmentFooterSize > segmentBytes {
			return false
		}
		if _, err := file.ReadAt(footerBytes, offset); err != nil && err != io.EOF {
			return false
		}
		indexOffset := int64(binary.LittleEndian.Uint64(footerBytes[0:8]))
		if indexOffset != offset+format.SegmentFooterSize {
			return false
		}
		expectedCRC, crcErr := format.FooterCRC(headerBytes, indexOffset)
		if crcErr != nil {
			return false
		}
		return expectedCRC == binary.LittleEndian.Uint32(footerBytes[8:12])
	}
	totals.Segments++

	buffer := make([]byte, format.BlockHeaderFixedSize+512)
	cursor := int64(format.SegmentHeaderSize)
	for cursor < blockRegionEnd {
		if footerMatchesAt(cursor) {
			sealed = true
			blockRegionEnd = cursor
			indexRegionBytes = segmentBytes - cursor - format.SegmentFooterSize
			break
		}
		if cursor+int64(format.BlockHeaderFixedSize) > blockRegionEnd {
			break
		}
		window := int64(len(buffer))
		if remaining := blockRegionEnd - cursor; remaining < window {
			window = remaining
		}
		_, readErr := file.ReadAt(buffer[:window], cursor)
		if readErr != nil && readErr != io.EOF {
			break
		}
		header, ok := format.ParseBlockHeaderPrefix(buffer[:window], 0, int(window))
		if !ok || cursor+header.TotalLength > blockRegionEnd {
			break
		}
		totals.Blocks++
		totals.Points += int64(header.PointCount)
		totals.BlockBytes += header.TotalLength
		totals.BlockHeaderBytes += int64(format.BlockHeaderFixedSize + header.MetricLength)
		if header.Flags&format.BlockFlagQualityPresent != 0 {
			totals.QualityBlocks++
		}
		if header.Flags&format.BlockFlagReceivedTime != 0 {
			totals.ReceivedTimeBlocks++
		}
		if header.Flags&format.BlockFlagBackfill != 0 {
			totals.BackfillBlocks++
		}
		totals.TimestampCodecs[strconv.Itoa(int(header.TimestampCodecID))]++
		totals.ValueCodecs[strconv.Itoa(int(header.ValueCodecID))]++
		totals.ValueTypes[strconv.Itoa(int(header.ValueType))]++
		cursor += header.TotalLength
	}
	if sealed {
		totals.SealedSegments++
	} else {
		totals.UnsealedSegments++
		blockRegionEnd = segmentBytes
	}
	totals.IndexRegionBytes += indexRegionBytes
	if blockRegionEnd > cursor {
		totals.TrailingBytes += blockRegionEnd - cursor
	}
}

func scanDiagnosticsDay(dayDirectory string, day uint32) DayDiagnostics {
	totals := newDiagnosticsTotals()
	segmentFiles := make([]string, 0, 4)
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		finalizeDiagnostics(&totals)
		return DayDiagnostics{Day: day, SegmentFiles: segmentFiles, DiagnosticsTotals: totals}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".seg" {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		segmentPath := filepath.Join(dayDirectory, name)
		indexPath := filepath.Join(dayDirectory, name[:len(name)-len(".seg")]+".idx")
		segmentFiles = append(segmentFiles, name)
		scanDiagnosticsSegment(segmentPath, indexPath, &totals)
	}
	finalizeDiagnostics(&totals)
	return DayDiagnostics{Day: day, SegmentFiles: segmentFiles, DiagnosticsTotals: totals}
}

// DiagnoseDataRoot summarizes segment layout under dataDir, optionally filtered to one database.
// It never opens the engine, allocates no lock and writes nothing.
func DiagnoseDataRoot(dataDir string, database string) DiagnosticsReport {
	resolvedRoot, err := filepath.Abs(dataDir)
	if err != nil {
		resolvedRoot = dataDir
	}
	report := DiagnosticsReport{
		DataDir:   resolvedRoot,
		Databases: make([]DatabaseDiagnostics, 0, 4),
		Totals:    newDiagnosticsTotals(),
	}
	entries, err := os.ReadDir(resolvedRoot)
	if err != nil {
		finalizeDiagnostics(&report.Totals)
		return report
	}
	databaseNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if database != "" && entry.Name() != database {
			continue
		}
		databaseNames = append(databaseNames, entry.Name())
	}
	sort.Strings(databaseNames)
	for _, name := range databaseNames {
		databaseDirectory := filepath.Join(resolvedRoot, name)
		dayTotals := newDiagnosticsTotals()
		days := make([]DayDiagnostics, 0, 8)
		dayEntries, readErr := os.ReadDir(databaseDirectory)
		if readErr != nil {
			finalizeDiagnostics(&dayTotals)
			report.Databases = append(report.Databases, DatabaseDiagnostics{Database: name, Days: days, Totals: dayTotals})
			continue
		}
		type parsedDay struct {
			entry string
			day   uint32
		}
		parsed := make([]parsedDay, 0, len(dayEntries))
		for _, entry := range dayEntries {
			if !entry.IsDir() {
				continue
			}
			day, ok := parseDiagnosticsDayFolder(entry.Name())
			if !ok {
				continue
			}
			parsed = append(parsed, parsedDay{entry: entry.Name(), day: day})
		}
		sort.Slice(parsed, func(left, right int) bool { return parsed[left].day < parsed[right].day })
		for _, item := range parsed {
			diagnostics := scanDiagnosticsDay(filepath.Join(databaseDirectory, item.entry), item.day)
			days = append(days, diagnostics)
			dayCopy := diagnostics.DiagnosticsTotals
			dayCopy.TimestampCodecs = cloneIntMap(diagnostics.TimestampCodecs)
			dayCopy.ValueCodecs = cloneIntMap(diagnostics.ValueCodecs)
			dayCopy.ValueTypes = cloneIntMap(diagnostics.ValueTypes)
			addDiagnosticsInto(&dayTotals, dayCopy)
		}
		finalizeDiagnostics(&dayTotals)
		addDiagnosticsInto(&report.Totals, dayTotals)
		report.Databases = append(report.Databases, DatabaseDiagnostics{Database: name, Days: days, Totals: dayTotals})
	}
	finalizeDiagnostics(&report.Totals)
	return report
}

func cloneIntMap(input map[string]int) map[string]int {
	output := make(map[string]int, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}
