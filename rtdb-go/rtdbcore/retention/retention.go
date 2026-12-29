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
	"strings"
	"time"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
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

// RetentionPrefixMaxRules bounds the number of prefix rules accepted from one policy file.
const RetentionPrefixMaxRules = 256

// PrefixRule is one metric-prefix retention rule stored in retention.json.
type PrefixRule struct {
	Prefix        string
	RetentionDays int
}

// RetentionPolicy is the parsed retention.json content. RetentionDays is nil when absent/invalid
// (the global default applies); a valid Prefixes list still applies in that case.
type RetentionPolicy struct {
	RetentionDays *int
	Prefixes      []PrefixRule
}

func clampPolicyDays(days int) int {
	if days < 0 {
		return 0
	}
	if days > 3650 {
		return 3650
	}
	return days
}

// NormalizeRetentionPrefixes validates prefix rules: invalid entries are skipped, duplicate prefixes
// keep the last value, and the result is sorted by descending prefix length then prefix bytes.
func NormalizeRetentionPrefixes(rules []PrefixRule) []PrefixRule {
	byPrefix := make(map[string]int, len(rules))
	for _, rule := range rules {
		if len(rule.Prefix) == 0 || len(rule.Prefix) > 512 {
			continue
		}
		if len(byPrefix) >= RetentionPrefixMaxRules {
			break
		}
		byPrefix[rule.Prefix] = clampPolicyDays(rule.RetentionDays)
	}
	normalized := make([]PrefixRule, 0, len(byPrefix))
	for prefix, days := range byPrefix {
		normalized = append(normalized, PrefixRule{Prefix: prefix, RetentionDays: days})
	}
	sort.Slice(normalized, func(left, right int) bool {
		if len(normalized[left].Prefix) != len(normalized[right].Prefix) {
			return len(normalized[left].Prefix) > len(normalized[right].Prefix)
		}
		return normalized[left].Prefix < normalized[right].Prefix
	})
	return normalized
}

// ReadRetentionPolicy reads {databaseDirectory}/retention.json. The boolean is true when the file is
// a valid JSON object (even if retentionDays is invalid); missing/corrupt files report false.
func ReadRetentionPolicy(databaseDirectory string) (RetentionPolicy, bool, error) {
	filePath := filepath.Join(databaseDirectory, RetentionFileName)
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return RetentionPolicy{}, false, nil
		}
		return RetentionPolicy{}, false, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: read the retention policy file %s", filePath)
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return RetentionPolicy{}, false, nil
	}
	policy := RetentionPolicy{}
	if rawDays, ok := parsed["retentionDays"]; ok {
		var days int
		if err := json.Unmarshal(rawDays, &days); err == nil {
			clamped := clampPolicyDays(days)
			policy.RetentionDays = &clamped
		}
	}
	if rawPrefixes, ok := parsed["prefixes"]; ok {
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(rawPrefixes, &items); err == nil {
			candidates := make([]PrefixRule, 0, len(items))
			for _, item := range items {
				var prefix string
				var days int
				rawPrefix, hasPrefix := item["prefix"]
				rawDays, hasDays := item["retentionDays"]
				if !hasPrefix || !hasDays {
					continue
				}
				if err := json.Unmarshal(rawPrefix, &prefix); err != nil {
					continue
				}
				if err := json.Unmarshal(rawDays, &days); err != nil {
					continue
				}
				candidates = append(candidates, PrefixRule{Prefix: prefix, RetentionDays: days})
			}
			policy.Prefixes = NormalizeRetentionPrefixes(candidates)
		}
	}
	return policy, true, nil
}

// EffectiveRetentionDays returns the retention days that apply to one metric: the longest matching
// prefix rule wins, otherwise the policy's retentionDays, otherwise fallback.
func EffectiveRetentionDays(policy RetentionPolicy, metric string, fallback int) int {
	bestLength := -1
	bestDays := 0
	for _, rule := range policy.Prefixes {
		if len(rule.Prefix) > bestLength && strings.HasPrefix(metric, rule.Prefix) {
			bestLength = len(rule.Prefix)
			bestDays = rule.RetentionDays
		}
	}
	if bestLength >= 0 {
		return bestDays
	}
	if policy.RetentionDays != nil {
		return *policy.RetentionDays
	}
	return fallback
}

// ReadRetentionDays reads the per-database retention override. The second result is false when the
// file is absent, unparsable, or carries a non-integer retentionDays.
func ReadRetentionDays(dataDir string, database string) (int, bool, error) {
	policy, ok, err := ReadRetentionPolicy(filepath.Join(dataDir, database))
	if err != nil || !ok || policy.RetentionDays == nil {
		return 0, false, err
	}
	return *policy.RetentionDays, true, nil
}

func appendRetentionJSONString(dst []byte, value string) []byte {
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

// EncodeRetentionPolicy renders retention.json canonically (single line + newline; byte-identical
// with the Node encoder).
func EncodeRetentionPolicy(retentionDays int, prefixes []PrefixRule) []byte {
	if len(prefixes) == 0 {
		return []byte("{\"retentionDays\":" + strconv.Itoa(retentionDays) + "}\n")
	}
	ordered := append([]PrefixRule(nil), prefixes...)
	sort.Slice(ordered, func(left, right int) bool { return ordered[left].Prefix < ordered[right].Prefix })
	buffer := []byte("{\"retentionDays\":" + strconv.Itoa(retentionDays) + ",\"prefixes\":[")
	for index, rule := range ordered {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		buffer = append(buffer, `{"prefix":`...)
		buffer = appendRetentionJSONString(buffer, rule.Prefix)
		buffer = append(buffer, `,"retentionDays":`...)
		buffer = strconv.AppendInt(buffer, int64(clampPolicyDays(rule.RetentionDays)), 10)
		buffer = append(buffer, '}')
	}
	buffer = append(buffer, "]}\n"...)
	return buffer
}

// WriteRetentionPolicyFile writes retention.json atomically (tmp + fsync + rename).
func WriteRetentionPolicyFile(databaseDirectory string, retentionDays int, prefixes []PrefixRule) error {
	if err := os.MkdirAll(databaseDirectory, 0o755); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: create the database directory %s", databaseDirectory)
	}
	return writeFileAtomic(filepath.Join(databaseDirectory, RetentionFileName), EncodeRetentionPolicy(retentionDays, prefixes))
}

// WriteRetentionDays writes the database-level retentionDays while preserving existing prefix rules.
func WriteRetentionDays(dataDir string, database string, days int) error {
	directory := filepath.Join(dataDir, database)
	policy, _, err := ReadRetentionPolicy(directory)
	if err != nil {
		return err
	}
	return WriteRetentionPolicyFile(directory, days, policy.Prefixes)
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
