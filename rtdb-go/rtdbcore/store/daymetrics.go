// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"smartsite.top/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// Day metric inventory sidecar: `{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}.metrics`.
//
// Design: docs-e/03-详细设计/数据库标签个数统计方案-日级指标清单.md (Way B).
//
// The sidecar is a derived, rebuildable cache of the distinct metric names present in one day
// directory. It is never a source of truth: a missing, unreadable, corrupt, version-mismatched,
// day-mismatched or fingerprint-mismatched file is ignored and rebuilt from the day's segment files.
// Segment files remain the only truth, so retention (whole-day deletion), backup, archive and restore
// need no extra bookkeeping.
//
// File content (compact UTF-8 JSON, no BOM, no trailing newline; byte-identical to the Node writer):
//
//	{"version":1,"day":20261219,"fingerprint":"<sha256hex>","metrics":["a","b"]}
//
// `metrics` is deduplicated and sorted ascending by UTF-8 byte order (Go string order). Fingerprint
// scope: the day's primary segments `yyyyMMdd-NNN.seg` and the reserved backfill segment
// `yyyyMMdd.bfill.seg`, sorted by file name; for each file append `name \0 size \0 mtimeMs \n` and
// take the SHA-256 as lowercase hex. `.idx`, `.wal`, `.metrics` and unknown files are excluded.

const (
	// DayMetricsVersion is the sidecar format version written by this implementation.
	DayMetricsVersion = 1
	// DayMetricsMaxBytes bounds the sidecar size accepted on read; larger files are treated as corrupt.
	DayMetricsMaxBytes int64 = 64 * 1024 * 1024
)

// DayMetricsSegmentEntry is one segment file entering the day fingerprint.
type DayMetricsSegmentEntry struct {
	Name    string
	Size    int64
	MtimeMs int64
}

// DayMetricsFileRecord is the parsed sidecar document.
type DayMetricsFileRecord struct {
	Version     int
	Day         uint32
	Fingerprint string
	Metrics     []string
}

// DayMetricsLoadOptions configures LoadDayMetrics.
type DayMetricsLoadOptions struct {
	DataDir    string
	Database   string
	DateNumber uint32
	// Persist allows writing a rebuilt sidecar back to disk (false for today's / an active segment's day).
	Persist bool
	// ForceRebuild ignores any existing sidecar and always rebuilds from the segment files.
	ForceRebuild bool
	// ExtraMetrics are stable metric keys still held in the write buffer for this day. They are merged
	// into the sidecar so a newly seen key is persisted immediately, without values or timestamps.
	ExtraMetrics []string
}

// DayMetricsSnapshot is the result of LoadDayMetrics.
type DayMetricsSnapshot struct {
	DateNumber  uint32
	Metrics     []string
	Fingerprint string
	Rebuilt     bool
	Persisted   bool
}

// daySegmentFile is one segment file discovered in a day directory.
type daySegmentFile struct {
	name        string
	segmentPath string
	indexPath   string
	size        int64
	mtimeMs     int64
}

// ComputeDayMetricsFingerprint computes the SHA-256 over `name \0 size \0 mtimeMs \n` of every
// entry, sorted ascending by the UTF-8 byte order of the name.
func ComputeDayMetricsFingerprint(entries []DayMetricsSegmentEntry) string {
	ordered := append([]DayMetricsSegmentEntry(nil), entries...)
	sort.Slice(ordered, func(left, right int) bool { return ordered[left].Name < ordered[right].Name })
	hash := sha256.New()
	buffer := make([]byte, 0, 64)
	for _, entry := range ordered {
		hash.Write([]byte(entry.Name))
		hash.Write([]byte{0})
		buffer = strconv.AppendInt(buffer[:0], entry.Size, 10)
		hash.Write(buffer)
		hash.Write([]byte{0})
		buffer = strconv.AppendInt(buffer[:0], entry.MtimeMs, 10)
		hash.Write(buffer)
		hash.Write([]byte{'\n'})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// EncodeDayMetricsFile serializes a sidecar record in the canonical compact JSON layout.
func EncodeDayMetricsFile(record DayMetricsFileRecord) []byte {
	buffer := make([]byte, 0, 128+len(record.Metrics)*24)
	buffer = append(buffer, `{"version":`...)
	buffer = strconv.AppendInt(buffer, int64(record.Version), 10)
	buffer = append(buffer, `,"day":`...)
	buffer = strconv.AppendUint(buffer, uint64(record.Day), 10)
	buffer = append(buffer, `,"fingerprint":"`...)
	buffer = append(buffer, record.Fingerprint...)
	buffer = append(buffer, `","metrics":[`...)
	for index, metric := range record.Metrics {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		buffer = appendCanonicalJSONString(buffer, metric)
	}
	buffer = append(buffer, "]}"...)
	return buffer
}

// appendCanonicalJSONString escapes a JSON string exactly like Node's JSON.stringify (short escapes
// for \b \t \n \f \r, lowercase \u00xx for other control bytes, raw UTF-8 otherwise).
func appendCanonicalJSONString(dst []byte, value string) []byte {
	const hexDigits = "0123456789abcdef"
	dst = append(dst, '"')
	for index := 0; index < len(value); index++ {
		character := value[index]
		switch character {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\t':
			dst = append(dst, '\\', 't')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\r':
			dst = append(dst, '\\', 'r')
		default:
			if character < 0x20 {
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[character>>4], hexDigits[character&0x0f])
			} else {
				dst = append(dst, character)
			}
		}
	}
	return append(dst, '"')
}

// LoadDayMetrics loads the distinct metric names of one day directory. A valid sidecar is returned
// directly; otherwise the names are rebuilt from the day's segments (sealed: `.idx` mirror; unsealed
// or missing/corrupt mirror: tolerant block-header scan) and, when Persist is true and the result is
// non-empty, written back atomically. Write failures are logged and ignored.
func LoadDayMetrics(options DayMetricsLoadOptions) (DayMetricsSnapshot, error) {
	if !ValidateDatabaseName(options.Database) {
		return DayMetricsSnapshot{}, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", options.Database)
	}
	dayDirectory := filepath.Join(options.DataDir, options.Database, fmt.Sprintf("%08d", options.DateNumber))
	files, err := collectDaySegmentFiles(dayDirectory, options.DateNumber)
	if err != nil {
		return DayMetricsSnapshot{}, err
	}
	entries := make([]DayMetricsSegmentEntry, 0, len(files))
	for _, file := range files {
		entries = append(entries, DayMetricsSegmentEntry{Name: file.name, Size: file.size, MtimeMs: file.mtimeMs})
	}
	fingerprint := ComputeDayMetricsFingerprint(entries)
	sidecarPath := filepath.Join(dayDirectory, format.FormatDayMetricsFileName(options.DateNumber))
	snapshot := DayMetricsSnapshot{
		DateNumber:  options.DateNumber,
		Metrics:     make([]string, 0),
		Fingerprint: fingerprint,
	}

	if len(files) == 0 {
		// A freshly opened day can hold only WAL. A sidecar carrying the empty-file fingerprint is still
		// valid; buffered keys are stable metadata and are merged in before the first block flush.
		if !options.ForceRebuild {
			if existing, ok := readValidDayMetricsFile(sidecarPath, options.DateNumber, fingerprint); ok {
				metrics, changed := mergeDayMetricNames(existing, options.ExtraMetrics)
				snapshot.Metrics = metrics
				if !changed {
					return snapshot, nil
				}
				if options.Persist {
					content := EncodeDayMetricsFile(DayMetricsFileRecord{
						Version: DayMetricsVersion, Day: options.DateNumber, Fingerprint: fingerprint, Metrics: metrics,
					})
					if err := atomicfile.Write(sidecarPath, content, 0o644); err != nil {
						log.Printf("[ss-rtdb] Failed to write the day metric sidecar %s: %v", sidecarPath, err)
					} else {
						snapshot.Persisted = true
					}
				}
				return snapshot, nil
			}
		}
		if len(options.ExtraMetrics) > 0 && options.Persist {
			metrics, _ := mergeDayMetricNames(nil, options.ExtraMetrics)
			content := EncodeDayMetricsFile(DayMetricsFileRecord{
				Version: DayMetricsVersion, Day: options.DateNumber, Fingerprint: fingerprint, Metrics: metrics,
			})
			if err := atomicfile.Write(sidecarPath, content, 0o644); err != nil {
				log.Printf("[ss-rtdb] Failed to write the day metric sidecar %s: %v", sidecarPath, err)
			} else {
				snapshot.Metrics = metrics
				snapshot.Rebuilt = true
				snapshot.Persisted = true
			}
		} else if options.Persist {
			_ = os.Remove(sidecarPath)
		}
		return snapshot, nil
	}

	if !options.ForceRebuild {
		if existing, ok := readValidDayMetricsFile(sidecarPath, options.DateNumber, fingerprint); ok {
			metrics, changed := mergeDayMetricNames(existing, options.ExtraMetrics)
			snapshot.Metrics = metrics
			if !changed {
				return snapshot, nil
			}
			if options.Persist {
				content := EncodeDayMetricsFile(DayMetricsFileRecord{
					Version: DayMetricsVersion, Day: options.DateNumber, Fingerprint: fingerprint, Metrics: metrics,
				})
				if err := atomicfile.Write(sidecarPath, content, 0o644); err != nil {
					log.Printf("[ss-rtdb] Failed to write the day metric sidecar %s: %v", sidecarPath, err)
				} else {
					snapshot.Persisted = true
				}
			}
			return snapshot, nil
		}
	}

	names := make(map[string]struct{}, 16)
	for _, file := range files {
		segmentNames, err := loadSegmentMetricNames(file.segmentPath, file.indexPath, file.size)
		if err != nil {
			return DayMetricsSnapshot{}, err
		}
		for _, name := range segmentNames {
			names[name] = struct{}{}
		}
	}
	base := make([]string, 0, len(names))
	for name := range names {
		base = append(base, name)
	}
	metrics, _ := mergeDayMetricNames(base, options.ExtraMetrics)
	snapshot.Metrics = metrics
	snapshot.Rebuilt = true

	if options.Persist && len(metrics) > 0 {
		content := EncodeDayMetricsFile(DayMetricsFileRecord{
			Version:     DayMetricsVersion,
			Day:         options.DateNumber,
			Fingerprint: fingerprint,
			Metrics:     metrics,
		})
		if err := atomicfile.Write(sidecarPath, content, 0o644); err != nil {
			log.Printf("[ss-rtdb] Failed to write the day metric sidecar %s: %v", sidecarPath, err)
		} else {
			snapshot.Persisted = true
		}
	}
	return snapshot, nil
}

// DayMetricsSegmentReadOptions configures ReadDayMetricsFromSegments.
type DayMetricsSegmentReadOptions struct {
	DataDir    string
	Database   string
	DateNumber uint32
}

// DayDirectoryHasSegmentFiles reports whether the day directory contains at least one primary or
// backfill segment file (false when the directory does not exist).
func DayDirectoryHasSegmentFiles(dayDirectory string, dateNumber uint32) (bool, error) {
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read the day directory %s", dayDirectory)
	}
	backfillName := format.FormatBackfillSegmentFileName(dateNumber)
	dayLabel := fmt.Sprintf("%08d", dateNumber)
	for _, entry := range entries {
		name := entry.Name()
		if name == backfillName {
			return true, nil
		}
		matches := segmentFilePattern.FindStringSubmatch(name)
		if matches == nil || matches[1] != dayLabel {
			continue
		}
		if sequence, err := strconv.Atoi(matches[2]); err == nil && sequence >= 1 {
			return true, nil
		}
	}
	return false, nil
}

// DayDirectoryHasPersistableInventory reports whether the day directory can contribute a persisted
// inventory: it has segment files, or a WAL-only day already carries a sidecar created from buffered /
// replayed keys.
func DayDirectoryHasPersistableInventory(dayDirectory string, dateNumber uint32) (bool, error) {
	hasSegments, err := DayDirectoryHasSegmentFiles(dayDirectory, dateNumber)
	if err != nil || hasSegments {
		return hasSegments, err
	}
	sidecarPath := filepath.Join(dayDirectory, format.FormatDayMetricsFileName(dateNumber))
	info, err := os.Stat(sidecarPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: inspect the day inventory %s", sidecarPath)
	}
	return !info.IsDir(), nil
}

// ReadDayMetricsFromSegments rebuilds one day's metric inventory from its segment files only: any
// existing sidecar is ignored and nothing is written.
func ReadDayMetricsFromSegments(options DayMetricsSegmentReadOptions) (DayMetricsSnapshot, error) {
	if !ValidateDatabaseName(options.Database) {
		return DayMetricsSnapshot{}, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", options.Database)
	}
	dayDirectory := filepath.Join(options.DataDir, options.Database, fmt.Sprintf("%08d", options.DateNumber))
	files, err := collectDaySegmentFiles(dayDirectory, options.DateNumber)
	if err != nil {
		return DayMetricsSnapshot{}, err
	}
	entries := make([]DayMetricsSegmentEntry, 0, len(files))
	for _, file := range files {
		entries = append(entries, DayMetricsSegmentEntry{Name: file.name, Size: file.size, MtimeMs: file.mtimeMs})
	}
	names := make(map[string]struct{}, 16)
	for _, file := range files {
		segmentNames, err := loadSegmentMetricNames(file.segmentPath, file.indexPath, file.size)
		if err != nil {
			return DayMetricsSnapshot{}, err
		}
		for _, name := range segmentNames {
			names[name] = struct{}{}
		}
	}
	metrics := make([]string, 0, len(names))
	for name := range names {
		metrics = append(metrics, name)
	}
	sort.Strings(metrics)
	return DayMetricsSnapshot{
		DateNumber:  options.DateNumber,
		Metrics:     metrics,
		Fingerprint: ComputeDayMetricsFingerprint(entries),
		Rebuilt:     true,
	}, nil
}

// collectDaySegmentFiles enumerates the day's primary and backfill segment files with size and mtime.
func collectDaySegmentFiles(dayDirectory string, dateNumber uint32) ([]daySegmentFile, error) {
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read the day directory %s", dayDirectory)
	}
	backfillName := format.FormatBackfillSegmentFileName(dateNumber)
	dayLabel := fmt.Sprintf("%08d", dateNumber)
	files := make([]daySegmentFile, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name != backfillName {
			matches := segmentFilePattern.FindStringSubmatch(name)
			if matches == nil || matches[1] != dayLabel {
				continue
			}
			if sequence, err := strconv.Atoi(matches[2]); err != nil || sequence < 1 {
				continue
			}
		}
		segmentPath := filepath.Join(dayDirectory, name)
		// Use os.Stat instead of entry.Info(): on Windows the directory entry cached by ReadDir can
		// report size 0 for a file that is still open for writing (the active segment).
		info, err := os.Stat(segmentPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: stat %s", segmentPath)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		indexName := strings.TrimSuffix(name, ".seg") + ".idx"
		files = append(files, daySegmentFile{
			name:        name,
			segmentPath: segmentPath,
			indexPath:   filepath.Join(dayDirectory, indexName),
			size:        info.Size(),
			mtimeMs:     info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(files, func(left, right int) bool { return files[left].name < files[right].name })
	return files, nil
}

// mergeDayMetricNames merges stable metric keys into a base list, sorted by UTF-8 byte order. Only names are
// stored — never real-time values, timestamps or counters — so writes of known keys never change the body.
func mergeDayMetricNames(base []string, extra []string) ([]string, bool) {
	names := make(map[string]struct{}, len(base)+len(extra))
	for _, name := range base {
		names[name] = struct{}{}
	}
	changed := false
	for _, name := range extra {
		if _, ok := names[name]; !ok {
			names[name] = struct{}{}
			changed = true
		}
	}
	metrics := make([]string, 0, len(names))
	for name := range names {
		metrics = append(metrics, name)
	}
	sort.Strings(metrics)
	return metrics, changed
}

// readValidDayMetricsFile reads and validates a sidecar; ok=false when missing or invalid.
func readValidDayMetricsFile(filePath string, dateNumber uint32, fingerprint string) ([]string, bool) {
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > DayMetricsMaxBytes {
		return nil, false
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, false
	}
	var payload struct {
		Version     *int      `json:"version"`
		Day         *uint32   `json:"day"`
		Fingerprint *string   `json:"fingerprint"`
		Metrics     *[]string `json:"metrics"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	if payload.Version == nil || payload.Day == nil || payload.Fingerprint == nil || payload.Metrics == nil {
		return nil, false
	}
	if *payload.Version != DayMetricsVersion || *payload.Day != dateNumber || *payload.Fingerprint != fingerprint {
		return nil, false
	}
	metrics := make([]string, len(*payload.Metrics))
	copy(metrics, *payload.Metrics)
	return metrics, true
}

// loadSegmentMetricNames returns the metric names covered by one segment file. Sealed segments parse
// the `.idx` mirror when consistent with the Footer layout; missing/corrupt mirrors and unsealed
// segments fall back to a tolerant block-header scan. No value types are probed and no block index
// entries are materialized. Corrupt files contribute no names here.
func loadSegmentMetricNames(segmentPath string, indexPath string, size int64) ([]string, error) {
	if size < int64(format.SegmentHeaderSize) {
		return nil, nil
	}
	file, err := os.Open(segmentPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: open segment %s", segmentPath)
	}
	defer func() { _ = file.Close() }()

	headerBytes := make([]byte, format.SegmentHeaderSize)
	if _, err := file.ReadAt(headerBytes, 0); err != nil {
		return nil, nil
	}
	if _, err := format.ParseHeader(headerBytes); err != nil {
		return nil, nil
	}

	blockRegionEnd := size
	fromMirror := false
	names := make([]string, 0, 16)
	if indexInfo, err := os.Stat(indexPath); err == nil && indexInfo.Mode().IsRegular() {
		indexSize := indexInfo.Size()
		if size >= int64(format.SegmentHeaderSize+format.SegmentFooterSize)+indexSize {
			footerStart := size - indexSize - format.SegmentFooterSize
			if footerMatchesAt(file, headerBytes, size, footerStart) {
				blockRegionEnd = footerStart
				if indexBytes, err := os.ReadFile(indexPath); err == nil &&
					int64(len(indexBytes)) == indexSize &&
					size-footerStart == format.SegmentFooterSize+indexSize {
					if parsed, err := format.ParseIndexMetricNames(indexBytes, 0, len(indexBytes)); err == nil {
						names = parsed
						fromMirror = true
					}
				}
			}
		}
	}

	if !fromMirror {
		cursor := int64(format.SegmentHeaderSize)
		buffer := make([]byte, format.BlockHeaderFixedSize+512)
		for cursor+int64(format.BlockHeaderFixedSize) <= blockRegionEnd {
			if blockRegionEnd == size && footerMatchesAt(file, headerBytes, size, cursor) {
				break
			}
			window := int64(len(buffer))
			if remaining := blockRegionEnd - cursor; remaining < window {
				window = remaining
			}
			if _, err := file.ReadAt(buffer[:window], cursor); err != nil && err != io.EOF {
				return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read block header %s@%d", segmentPath, cursor)
			}
			header, ok := format.ParseBlockHeaderPrefix(buffer[:window], 0, int(window))
			if !ok || cursor+header.TotalLength > blockRegionEnd {
				break
			}
			names = append(names, header.MetricName)
			cursor += header.TotalLength
		}
	}
	return names, nil
}

// footerMatchesAt verifies the Footer CRC and layout at an absolute footer offset.
func footerMatchesAt(file *os.File, headerBytes []byte, size int64, footerStart int64) bool {
	if footerStart < int64(format.SegmentHeaderSize) || footerStart+format.SegmentFooterSize > size {
		return false
	}
	footerBytes := make([]byte, format.SegmentFooterSize)
	if _, err := file.ReadAt(footerBytes, footerStart); err != nil && err != io.EOF {
		return false
	}
	indexOffset := int64(binary.LittleEndian.Uint64(footerBytes))
	if indexOffset != footerStart+format.SegmentFooterSize {
		return false
	}
	expected, err := format.FooterCRC(headerBytes, indexOffset)
	if err != nil {
		return false
	}
	actual := binary.LittleEndian.Uint32(footerBytes[8:])
	return expected == actual
}
