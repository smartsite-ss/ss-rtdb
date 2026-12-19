// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"smartsite.top/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// Database-level metric metadata: `{dataDir}/{database}/metrics.json`.
//
// Design: docs-e/03-详细设计/存储结构详细设计.md §8.4 (level 2 of the two-level derived metadata).
//
// It aggregates every persisted day sidecar (`{yyyyMMdd}/{yyyyMMdd}.metrics`): the day fingerprint
// list, the union of all day metric names and a database-level fingerprint over the day entries.
// File content (compact UTF-8 JSON, no BOM, no trailing newline; byte-identical to the Node writer):
//
//	{"version":1,"database":"db","days":[{"day":20261205,"fingerprint":"<day fp>"}],"metrics":["a"],"fingerprint":"<64hex>"}
//
// Missing / unreadable / oversized / malformed / version-or-database-or-fingerprint-mismatched files
// are treated as invalid and rebuilt from the day sidecars (invalid day sidecars from segments).

const (
	// DatabaseMetricsVersion is the database-level format version written by this implementation.
	DatabaseMetricsVersion = 1
	// DatabaseMetricsMaxBytes bounds the database-level file size accepted on read.
	DatabaseMetricsMaxBytes int64 = 64 * 1024 * 1024
)

// DatabaseMetricsDayEntry is one persisted day sidecar summarized in the database-level file.
type DatabaseMetricsDayEntry struct {
	Day         uint32
	Fingerprint string
}

// DatabaseMetricsFileRecord is the parsed database-level document.
type DatabaseMetricsFileRecord struct {
	Version     int
	Database    string
	Days        []DatabaseMetricsDayEntry
	Metrics     []string
	Fingerprint string
}

// DatabaseMetricsDaySnapshot is one day's rebuilt/loaded inventory used to build the database record.
type DatabaseMetricsDaySnapshot struct {
	Day         uint32
	Fingerprint string
	Metrics     []string
}

// DatabaseMetricsRefreshOptions configures RefreshDatabaseMetrics.
type DatabaseMetricsRefreshOptions struct {
	DataDir  string
	Database string
	// ExcludedDays are skipped entirely (today and the active segment's day).
	ExcludedDays map[uint32]struct{}
	// ForcedDays ignore existing sidecars and rebuild from segments.
	ForcedDays map[uint32]struct{}
	// OverlayMetrics holds newly seen, still-buffered metric keys per day; merged into that day's sidecar.
	OverlayMetrics map[uint32][]string
	// Persist allows writing rebuilt day sidecars and metrics.json.
	Persist bool
}

// DatabaseMetricsRefreshResult is the result of RefreshDatabaseMetrics.
type DatabaseMetricsRefreshResult struct {
	Record      DatabaseMetricsFileRecord
	RebuiltDays []uint32
	// Persisted is true when metrics.json is up to date on disk (written, unchanged, or not needed).
	Persisted bool
}

// ComputeDatabaseMetricsFingerprint computes the SHA-256 over `decimal(day) \0 dayFingerprint \n` of
// every day entry, sorted ascending by day.
func ComputeDatabaseMetricsFingerprint(days []DatabaseMetricsDayEntry) string {
	ordered := append([]DatabaseMetricsDayEntry(nil), days...)
	sort.Slice(ordered, func(left, right int) bool { return ordered[left].Day < ordered[right].Day })
	hash := sha256.New()
	buffer := make([]byte, 0, 24)
	for _, entry := range ordered {
		buffer = strconv.AppendUint(buffer[:0], uint64(entry.Day), 10)
		hash.Write(buffer)
		hash.Write([]byte{0})
		hash.Write([]byte(entry.Fingerprint))
		hash.Write([]byte{'\n'})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// EncodeDatabaseMetricsFile serializes a database-level record in the canonical compact JSON layout.
func EncodeDatabaseMetricsFile(record DatabaseMetricsFileRecord) []byte {
	buffer := make([]byte, 0, 192+len(record.Days)*96+len(record.Metrics)*24)
	buffer = append(buffer, `{"version":`...)
	buffer = strconv.AppendInt(buffer, int64(record.Version), 10)
	buffer = append(buffer, `,"database":`...)
	buffer = appendCanonicalJSONString(buffer, record.Database)
	buffer = append(buffer, `,"days":[`...)
	for index, entry := range record.Days {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		buffer = append(buffer, `{"day":`...)
		buffer = strconv.AppendUint(buffer, uint64(entry.Day), 10)
		buffer = append(buffer, `,"fingerprint":`...)
		buffer = appendCanonicalJSONString(buffer, entry.Fingerprint)
		buffer = append(buffer, '}')
	}
	buffer = append(buffer, `],"metrics":[`...)
	for index, metric := range record.Metrics {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		buffer = appendCanonicalJSONString(buffer, metric)
	}
	buffer = append(buffer, `],"fingerprint":`...)
	buffer = appendCanonicalJSONString(buffer, record.Fingerprint)
	buffer = append(buffer, '}')
	return buffer
}

// BuildDatabaseMetricsRecord builds the canonical database-level record from day snapshots (sorted
// ascending by day; metrics union deduplicated and sorted by UTF-8 byte order).
func BuildDatabaseMetricsRecord(database string, snapshots []DatabaseMetricsDaySnapshot) DatabaseMetricsFileRecord {
	ordered := append([]DatabaseMetricsDaySnapshot(nil), snapshots...)
	sort.Slice(ordered, func(left, right int) bool { return ordered[left].Day < ordered[right].Day })
	days := make([]DatabaseMetricsDayEntry, 0, len(ordered))
	union := make(map[string]struct{}, 32)
	for _, snapshot := range ordered {
		days = append(days, DatabaseMetricsDayEntry{Day: snapshot.Day, Fingerprint: snapshot.Fingerprint})
		for _, metric := range snapshot.Metrics {
			union[metric] = struct{}{}
		}
	}
	metrics := make([]string, 0, len(union))
	for metric := range union {
		metrics = append(metrics, metric)
	}
	sort.Strings(metrics)
	return DatabaseMetricsFileRecord{
		Version:     DatabaseMetricsVersion,
		Database:    database,
		Days:        days,
		Metrics:     metrics,
		Fingerprint: ComputeDatabaseMetricsFingerprint(days),
	}
}

func isLowerHex64(value string) bool {
	if len(value) != 64 {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func isValidDatabaseMetricsDay(day int) bool {
	if day < 10000101 || day > 99991231 {
		return false
	}
	_, err := format.TimestampFromDateNumber(uint32(day))
	return err == nil
}

// ReadValidDatabaseMetricsFile reads and validates `{databaseDirectory}/metrics.json`; ok=false when
// missing, unreadable, oversized, malformed or failing structure / version / database / sort-order /
// fingerprint validation.
func ReadValidDatabaseMetricsFile(databaseDirectory string, database string) (DatabaseMetricsFileRecord, bool) {
	filePath := filepath.Join(databaseDirectory, format.DatabaseMetricsFileName)
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > DatabaseMetricsMaxBytes {
		return DatabaseMetricsFileRecord{}, false
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return DatabaseMetricsFileRecord{}, false
	}
	var payload struct {
		Version  *int    `json:"version"`
		Database *string `json:"database"`
		Days     *[]struct {
			Day         *int    `json:"day"`
			Fingerprint *string `json:"fingerprint"`
		} `json:"days"`
		Metrics     *[]string `json:"metrics"`
		Fingerprint *string   `json:"fingerprint"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return DatabaseMetricsFileRecord{}, false
	}
	if payload.Version == nil || payload.Database == nil || payload.Days == nil ||
		payload.Metrics == nil || payload.Fingerprint == nil {
		return DatabaseMetricsFileRecord{}, false
	}
	if *payload.Version != DatabaseMetricsVersion || *payload.Database != database {
		return DatabaseMetricsFileRecord{}, false
	}
	if !isLowerHex64(*payload.Fingerprint) {
		return DatabaseMetricsFileRecord{}, false
	}

	days := make([]DatabaseMetricsDayEntry, 0, len(*payload.Days))
	previousDay := 0
	for _, item := range *payload.Days {
		if item.Day == nil || item.Fingerprint == nil {
			return DatabaseMetricsFileRecord{}, false
		}
		if !isValidDatabaseMetricsDay(*item.Day) || *item.Day <= previousDay {
			return DatabaseMetricsFileRecord{}, false
		}
		if !isLowerHex64(*item.Fingerprint) {
			return DatabaseMetricsFileRecord{}, false
		}
		days = append(days, DatabaseMetricsDayEntry{Day: uint32(*item.Day), Fingerprint: *item.Fingerprint})
		previousDay = *item.Day
	}

	metrics := make([]string, 0, len(*payload.Metrics))
	for index, metric := range *payload.Metrics {
		if index > 0 && (*payload.Metrics)[index-1] >= metric {
			return DatabaseMetricsFileRecord{}, false
		}
		metrics = append(metrics, metric)
	}
	if *payload.Fingerprint != ComputeDatabaseMetricsFingerprint(days) {
		return DatabaseMetricsFileRecord{}, false
	}
	return DatabaseMetricsFileRecord{
		Version:     DatabaseMetricsVersion,
		Database:    database,
		Days:        days,
		Metrics:     metrics,
		Fingerprint: *payload.Fingerprint,
	}, true
}

// WriteDatabaseMetricsFile writes metrics.json atomically when its content differs from the canonical
// encoding; write failures are logged and reported as false. Returns true when the file is up to date.
func WriteDatabaseMetricsFile(filePath string, record DatabaseMetricsFileRecord) bool {
	content := EncodeDatabaseMetricsFile(record)
	if existing, err := os.ReadFile(filePath); err == nil && bytes.Equal(existing, content) {
		return true
	}
	if err := atomicfile.Write(filePath, content, 0o644); err != nil {
		log.Printf("[ss-rtdb] Failed to write the database metrics file %s: %v", filePath, err)
		return false
	}
	return true
}

// RefreshDatabaseMetrics rebuilds the database-level record from the current day directories.
//
// Every non-excluded day with segment files is loaded via LoadDayMetrics (valid sidecars reused;
// missing/corrupt/fingerprint-mismatched sidecars rebuilt from segments and persisted; ForcedDays
// ignore existing sidecars). Day files are written before metrics.json and metrics.json is written
// only when the record differs.
func RefreshDatabaseMetrics(options DatabaseMetricsRefreshOptions) (DatabaseMetricsRefreshResult, error) {
	if !ValidateDatabaseName(options.Database) {
		return DatabaseMetricsRefreshResult{}, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", options.Database)
	}
	existingDays, err := ListDayDirectories(options.DataDir, options.Database)
	if err != nil {
		return DatabaseMetricsRefreshResult{}, err
	}
	rebuiltSet := make(map[uint32]struct{})
	snapshots := make([]DatabaseMetricsDaySnapshot, 0, len(existingDays))
	for _, dateNumber := range existingDays {
		if _, excluded := options.ExcludedDays[dateNumber]; excluded {
			continue
		}
		_, forced := options.ForcedDays[dateNumber]
		snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
			DataDir:      options.DataDir,
			Database:     options.Database,
			DateNumber:   dateNumber,
			Persist:      options.Persist,
			ForceRebuild: forced,
			ExtraMetrics: options.OverlayMetrics[dateNumber],
		})
		if err != nil {
			return DatabaseMetricsRefreshResult{}, err
		}
		if forced || snapshot.Rebuilt {
			rebuiltSet[dateNumber] = struct{}{}
		}
		if len(snapshot.Metrics) > 0 {
			snapshots = append(snapshots, DatabaseMetricsDaySnapshot{
				Day:         dateNumber,
				Fingerprint: snapshot.Fingerprint,
				Metrics:     snapshot.Metrics,
			})
		}
	}
	record := BuildDatabaseMetricsRecord(options.Database, snapshots)
	databaseDirectory := filepath.Join(options.DataDir, options.Database)
	filePath := filepath.Join(databaseDirectory, format.DatabaseMetricsFileName)
	persisted := true
	if options.Persist && directoryExists(databaseDirectory) {
		if len(record.Days) > 0 || fileExists(filePath) {
			persisted = WriteDatabaseMetricsFile(filePath, record)
		}
	}
	rebuiltDays := make([]uint32, 0, len(rebuiltSet))
	for dateNumber := range rebuiltSet {
		rebuiltDays = append(rebuiltDays, dateNumber)
	}
	sort.Slice(rebuiltDays, func(left, right int) bool { return rebuiltDays[left] < rebuiltDays[right] })
	return DatabaseMetricsRefreshResult{
		Record:      record,
		RebuiltDays: rebuiltDays,
		Persisted:   persisted,
	}, nil
}

func directoryExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
