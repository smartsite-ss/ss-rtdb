// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package retention implements the operational file layer: the per-database policy files
// (`retention.json`, `quality.json`), day-directory expiry planning and deletion, whole-day tar.gz
// archiving, and the directory copy/merge primitives shared by backup and restore.
package retention

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/format"
)

// Retention sweep interval (the engine's periodic timer).
const SweepIntervalMs int64 = 3_600_000

// Well-known names under a database directory.
const (
	// RetentionFileName is the per-database retention override (files-v1 §4.1).
	RetentionFileName = "retention.json"
	// QualityFileName is the per-database quality store override (Storage Design §3.1.5).
	QualityFileName = "quality.json"
	// ArchiveDirectoryName is the archive root under the data root.
	ArchiveDirectoryName = "archive"
	// ArchiveFileExtension is the day archive suffix.
	ArchiveFileExtension = ".tar.gz"
)

// millisecondsPerDay is one day in milliseconds (retention arithmetic).
const millisecondsPerDay int64 = 86_400_000

// DirectoryCopyResult reports how many files and bytes a copy produced.
type DirectoryCopyResult struct {
	FileCount  int
	TotalBytes int64
}

// ArchiveResult reports one day archive that was written.
type ArchiveResult struct {
	ArchiveFilePath string
	EntryCount      int
	TotalBytes      int64
}

// ArchivedDayEntry is one already-landed day archive.
type ArchivedDayEntry struct {
	DateNumber      uint32
	ArchiveFilePath string
	TotalBytes      int64
}

/* ---------- Policy files ---------- */

// RetentionFilePath returns `{dataDir}/{database}/retention.json`.
func RetentionFilePath(dataDir string, database string) string {
	return filepath.Join(dataDir, database, RetentionFileName)
}

// QualityFilePath returns `{dataDir}/{database}/quality.json`.
func QualityFilePath(dataDir string, database string) string {
	return filepath.Join(dataDir, database, QualityFileName)
}

// ReadRetentionDays reads the per-database retention override. The second result is false when the
// file is absent, unparsable, or carries a non-integer `retentionDays` (the caller then falls back to
// the global default).
func ReadRetentionDays(dataDir string, database string) (int, bool, error) {
	return readRetentionDaysFromDirectory(filepath.Join(dataDir, database))
}

func readRetentionDaysFromDirectory(directory string) (int, bool, error) {
	filePath := filepath.Join(directory, RetentionFileName)
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: read the retention policy file %s", filePath)
	}
	var parsed struct {
		RetentionDays *float64 `json:"retentionDays"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.RetentionDays == nil {
		return 0, false, nil
	}
	value := *parsed.RetentionDays
	if value != float64(int64(value)) {
		return 0, false, nil
	}
	return int(value), true, nil
}

// WriteRetentionDays writes `{"retentionDays":N}` atomically (tmp + rename).
func WriteRetentionDays(dataDir string, database string, days int) error {
	directory := filepath.Join(dataDir, database)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: create the database directory %s", directory)
	}
	return writeFileAtomic(filepath.Join(directory, RetentionFileName),
		[]byte("{\"retentionDays\":"+strconv.Itoa(days)+"}\n"))
}

// ReadQualityStore reads the per-database quality store override; false when absent or unknown.
func ReadQualityStore(dataDir string, database string) (string, bool, error) {
	filePath := QualityFilePath(dataDir, database)
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: read the quality policy file %s", filePath)
	}
	var parsed struct {
		Store string `json:"store"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", false, nil
	}
	switch parsed.Store {
	case "all", "good-uncertain", "good":
		return parsed.Store, true, nil
	default:
		return "", false, nil
	}
}

// WriteQualityStore writes `{"store":"..."}` atomically.
func WriteQualityStore(dataDir string, database string, store string) error {
	switch store {
	case "all", "good-uncertain", "good":
	default:
		return rtdberrors.New(rtdberrors.CodeInternal, "retention: unknown quality store policy %q", store)
	}
	directory := filepath.Join(dataDir, database)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: create the database directory %s", directory)
	}
	return writeFileAtomic(filepath.Join(directory, QualityFileName),
		[]byte("{\"store\":\""+store+"\"}\n"))
}

/* ---------- Expiry planning ---------- */

// IsDayDirectoryExpired reports whether a day directory is expired: `day date + retentionDays <
// today`. A non-positive retention keeps data forever, and today never expires.
func IsDayDirectoryExpired(dateNumber uint32, retentionDays int, nowMs int64) bool {
	if retentionDays <= 0 {
		return false
	}
	dayStart, err := format.TimestampFromDateNumber(dateNumber)
	if err != nil {
		return false
	}
	todayStart, err := format.TimestampFromDateNumber(format.DateNumberFromTimestamp(nowMs))
	if err != nil {
		return false
	}
	return dayStart+int64(retentionDays)*millisecondsPerDay < todayStart
}

// PlanExpiredDayDirectories returns the ascending deletion candidates. Days listed in `excluded`
// (today and the day holding the active segment) are never returned.
func PlanExpiredDayDirectories(days []uint32, retentionDays int, nowMs int64, excluded []uint32) []uint32 {
	excludedSet := make(map[uint32]struct{}, len(excluded))
	for _, day := range excluded {
		excludedSet[day] = struct{}{}
	}
	candidates := make([]uint32, 0, len(days))
	for _, day := range days {
		if _, skip := excludedSet[day]; skip {
			continue
		}
		if !IsDayDirectoryExpired(day, retentionDays, nowMs) {
			continue
		}
		candidates = append(candidates, day)
	}
	sort.Slice(candidates, func(left, right int) bool { return candidates[left] < candidates[right] })
	return candidates
}

/* ---------- Measurement ---------- */

// DirectoryExists reports whether the path is an existing directory.
func DirectoryExists(directoryPath string) bool {
	info, err := os.Stat(directoryPath)
	return err == nil && info.IsDir()
}

// MeasureDirectory counts the files and bytes below a directory (a missing directory yields zeros).
func MeasureDirectory(directoryPath string) (DirectoryCopyResult, error) {
	result := DirectoryCopyResult{}
	entries, err := os.ReadDir(directoryPath)
	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return result, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read directory %s", directoryPath)
	}
	for _, entry := range entries {
		entryPath := filepath.Join(directoryPath, entry.Name())
		if entry.IsDir() {
			nested, err := MeasureDirectory(entryPath)
			if err != nil {
				return result, err
			}
			result.FileCount += nested.FileCount
			result.TotalBytes += nested.TotalBytes
			continue
		}
		if !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return result, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: stat %s", entryPath)
		}
		result.FileCount++
		result.TotalBytes += info.Size()
	}
	return result, nil
}

// DeleteDayDirectory removes a day directory recursively and returns the released byte count. A
// missing directory is treated as already deleted.
func DeleteDayDirectory(dayDirectoryPath string) (int64, error) {
	measurement, err := MeasureDirectory(dayDirectoryPath)
	if err != nil {
		return 0, err
	}
	if err := os.RemoveAll(dayDirectoryPath); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: delete the day directory %s", dayDirectoryPath)
	}
	return measurement.TotalBytes, nil
}

// DayDirectoryPath returns `{dataDir}/{database}/{yyyyMMdd}`.
func DayDirectoryPath(dataDir string, database string, dateNumber uint32) string {
	return filepath.Join(dataDir, database, FormatDateFolderName(dateNumber))
}

// FormatDateFolderName renders a day directory name (`yyyyMMdd`).
func FormatDateFolderName(dateNumber uint32) string {
	return fmt.Sprintf("%08d", dateNumber)
}

// ParseDateFolderName parses a `yyyyMMdd` day folder name; false when the name is not a valid day.
func ParseDateFolderName(name string) (uint32, bool) {
	if len(name) != 8 {
		return 0, false
	}
	value, err := strconv.ParseUint(name, 10, 32)
	if err != nil {
		return 0, false
	}
	if _, err := time.ParseInLocation("20060102", name, time.Local); err != nil {
		return 0, false
	}
	return uint32(value), true
}

// writeFileAtomic writes bytes through a sibling `.tmp` file and renames it into place.
func writeFileAtomic(filePath string, data []byte) error {
	temporaryPath := filePath + ".tmp"
	if err := os.WriteFile(temporaryPath, data, 0o644); err != nil {
		_ = os.Remove(temporaryPath)
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: write %s", temporaryPath)
	}
	if err := os.Rename(temporaryPath, filePath); err != nil {
		_ = os.Remove(temporaryPath)
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: replace %s", filePath)
	}
	return nil
}
