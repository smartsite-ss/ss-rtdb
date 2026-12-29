// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/recovery"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
)

// BackupManifestFileName is written by range backups so restore merges instead of replacing.
const BackupManifestFileName = "manifest.json"

// BackupOptions selects an optional day range (both ends inclusive, `yyyyMMdd` local time); nil
// fields mean unbounded (whole-database backup).
type BackupOptions struct {
	StartDay *uint32
	EndDay   *uint32
}

// BackupRange describes the effective range of a range backup.
type BackupRange struct {
	StartDay       uint32
	EndDay         uint32
	DayCount       int
	StartTimestamp int64
	EndTimestamp   int64
}

// BackupResult reports one completed backup.
type BackupResult struct {
	Database        string
	TargetDirectory string
	FileCount       int
	TotalBytes      int64
	Partial         bool
	Range           *BackupRange
	Days            []uint32
}

// RestoreResult reports one completed restore.
type RestoreResult struct {
	Database        string
	SourceDirectory string
	FileCount       int
	TotalBytes      int64
	Mode            string // "replace" | "merge"
	Days            []uint32
}

// RetentionSweepResult reports one database's retention sweep.
type RetentionSweepResult struct {
	Database           string
	RetentionDays      int
	DeletedDateNumbers []uint32
	Archived           []ArchivedDay
	SkippedDateNumbers []uint32
	DeletedBytes       int64
}

// walFileName renders a day's WAL file name (`yyyyMMdd.wal`).
func walFileName(dateNumber uint32) string {
	return fmt.Sprintf("%08d.wal", dateNumber)
}

// ArchivedDay is one day archive written during a sweep.
type ArchivedDay struct {
	DateNumber      uint32
	ArchiveFilePath string
	TotalBytes      int64
}

// backupManifest is the on-disk form of a range backup's manifest.
type backupManifest struct {
	Version   int      `json:"version"`
	Tool      string   `json:"tool"`
	Database  string   `json:"database"`
	Mode      string   `json:"mode"`
	StartDay  uint32   `json:"startDay"`
	EndDay    uint32   `json:"endDay"`
	Days      []uint32 `json:"days"`
	CreatedAt string   `json:"createdAt"`
}

// RunRetention sweeps every database immediately (the same path the hourly timer takes).
func (e *Engine) RunRetention(ctx context.Context) ([]RetentionSweepResult, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	databases, err := e.ListDatabases(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]RetentionSweepResult, 0, len(databases))
	for _, database := range databases {
		result, err := e.sweepDatabase(ctx, database)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

// sweepDatabase plans the expired day directories of one database and deletes the safe ones
// (archiving first when configured). A day whose WAL still holds data is skipped, so accepted
// points stay 100% queryable.
func (e *Engine) sweepDatabase(ctx context.Context, database string) (RetentionSweepResult, error) {
	if err := ctx.Err(); err != nil {
		return RetentionSweepResult{}, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: retention sweep canceled")
	}
	result := RetentionSweepResult{Database: database}

	e.writeMu.Lock()
	context, hasContext := e.existingDatabase(database)
	retentionDays := e.options.RetentionDays
	var prefixes []retention.PrefixRule
	if hasContext {
		retentionDays = e.effectiveRetentionDays(context)
		prefixes = append([]retention.PrefixRule(nil), context.retentionPrefixes...)
	}
	e.writeMu.Unlock()
	result.RetentionDays = retentionDays
	if retentionDays <= 0 && len(prefixes) == 0 {
		return result, nil
	}

	nowMs := time.Now().UnixMilli()
	days, err := retention.ListDayDirectoryNumbers(e.dataDir, database)
	if err != nil {
		return result, err
	}
	excludedSet := map[uint32]struct{}{format.DateNumberFromTimestamp(nowMs): {}}
	if activeDay, ok := e.activeSegmentDay(database); ok {
		excludedSet[activeDay] = struct{}{}
	}
	policy := retention.RetentionPolicy{RetentionDays: &retentionDays, Prefixes: prefixes}
	candidates := make([]uint32, 0)
	for _, dateNumber := range days {
		if _, skip := excludedSet[dateNumber]; skip {
			continue
		}
		if retention.IsDayDirectoryExpired(dateNumber, retentionDays, nowMs) {
			candidates = append(candidates, dateNumber)
			continue
		}
		if len(prefixes) == 0 {
			continue
		}
		// Prefix rules can expire only part of a day: only delete the whole day online when every
		// metric in it has expired under its own effective retention; partial expiry needs compact.
		snapshot, snapshotErr := store.LoadDayMetrics(store.DayMetricsLoadOptions{
			DataDir:    e.dataDir,
			Database:   database,
			DateNumber: dateNumber,
			Persist:    false,
		})
		if snapshotErr != nil || len(snapshot.Metrics) == 0 {
			continue
		}
		allExpired := true
		for _, metric := range snapshot.Metrics {
			if !retention.IsDayDirectoryExpired(dateNumber, retention.EffectiveRetentionDays(policy, metric, retentionDays), nowMs) {
				allExpired = false
				break
			}
		}
		if allExpired {
			candidates = append(candidates, dateNumber)
		}
	}
	sort.Slice(candidates, func(left, right int) bool { return candidates[left] < candidates[right] })

	for _, dateNumber := range candidates {
		dayDirectory := retention.DayDirectoryPath(e.dataDir, database, dateNumber)
		walPath := dayDirectory + "/" + walFileName(dateNumber)
		if info, err := os.Stat(walPath); err == nil && info.Size() > 0 {
			result.SkippedDateNumbers = append(result.SkippedDateNumbers, dateNumber)
			continue
		}

		e.writeMu.Lock()
		// Release the day's WAL handle so the directory can be deleted while the engine runs.
		if context, ok := e.existingDatabase(database); ok {
			if err := context.wal.ReleaseDay(dateNumber); err != nil {
				e.writeMu.Unlock()
				return result, err
			}
		}
		e.invalidateReadState(database)
		var archive ArchivedDay
		if e.options.ArchiveBeforeDelete {
			archived, err := retention.ArchiveDayDirectory(retention.ArchiveOptions{
				Database:           database,
				DateNumber:         dateNumber,
				SourceDayDirectory: dayDirectory,
				ArchiveDirectory:   e.options.ArchiveDir,
			})
			if err != nil {
				e.writeMu.Unlock()
				return result, err
			}
			archive = ArchivedDay{
				DateNumber:      dateNumber,
				ArchiveFilePath: archived.ArchiveFilePath,
				TotalBytes:      archived.TotalBytes,
			}
		}
		e.writeMu.Unlock()

		deletedBytes, err := retention.DeleteDayDirectory(dayDirectory)
		if err != nil {
			return result, err
		}
		if e.options.ArchiveBeforeDelete {
			result.Archived = append(result.Archived, archive)
		}
		result.DeletedBytes += deletedBytes
		result.DeletedDateNumbers = append(result.DeletedDateNumbers, dateNumber)
	}
	if len(result.DeletedDateNumbers) > 0 {
		e.writeMu.Lock()
		if context, ok := e.existingDatabase(database); ok {
			if err := context.reloadMetricSummaries(e.dataDir); err != nil {
				e.writeMu.Unlock()
				return result, err
			}
		}
		e.invalidateReadState(database)
		// Cascade: remove the deleted days from metrics.json and recompute the union from the
		// remaining valid day sidecars.
		e.tryRefreshDatabaseMetricsLocked(database)
		e.writeMu.Unlock()
	}
	return result, nil
}

// activeSegmentDay returns the day directory that holds the database's open unsealed segment (0
// when the last segment was already sealed).
func (e *Engine) activeSegmentDay(database string) (uint32, bool) {
	if context, ok := e.existingDatabase(database); ok {
		if day := context.writer.appender.ActiveDay(); day != 0 {
			return day, true
		}
	}
	return 0, false
}

// Backup copies a database into `{targetDir}/{database}`: wholesale for a whole-database backup, or
// only the selected day directories plus a manifest for a range backup.
func (e *Engine) Backup(ctx context.Context, database string, targetDir string, options BackupOptions) (BackupResult, error) {
	if err := e.ready(ctx); err != nil {
		return BackupResult{}, err
	}
	if !store.ValidateDatabaseName(database) {
		return BackupResult{}, rtdberrors.New(rtdberrors.CodeInternal, "engine: invalid database name %q", database)
	}
	sourceDirectory := filepath.Join(e.dataDir, database)
	if !retention.DirectoryExists(sourceDirectory) {
		return BackupResult{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"engine: database does not exist; cannot back up: %s", database)
	}
	targetDirectory := filepath.Join(targetDir, database)

	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if options.StartDay == nil && options.EndDay == nil {
		copied, err := retention.CopyDirectoryReplacing(sourceDirectory, targetDirectory)
		if err != nil {
			return BackupResult{}, err
		}
		return BackupResult{
			Database:        database,
			TargetDirectory: targetDirectory,
			FileCount:       copied.FileCount,
			TotalBytes:      copied.TotalBytes,
		}, nil
	}
	if options.StartDay != nil && options.EndDay != nil && *options.StartDay > *options.EndDay {
		return BackupResult{}, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"engine: startDay must not be after endDay: %08d > %08d", *options.StartDay, *options.EndDay)
	}
	allDays, err := retention.ListDayDirectoryNumbers(e.dataDir, database)
	if err != nil {
		return BackupResult{}, err
	}
	days := make([]uint32, 0, len(allDays))
	for _, day := range allDays {
		if options.StartDay != nil && day < *options.StartDay {
			continue
		}
		if options.EndDay != nil && day > *options.EndDay {
			continue
		}
		days = append(days, day)
	}
	if len(days) == 0 {
		available := "the database has no day directory yet"
		if len(allDays) > 0 {
			available = fmt.Sprintf("available days: %s..%s",
				retention.FormatDateFolderName(allDays[0]), retention.FormatDateFolderName(allDays[len(allDays)-1]))
		}
		return BackupResult{}, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"engine: no day directory in the requested backup range (%s)", available)
	}
	copied, err := retention.CopyDayDirectoriesReplacing(retention.DayCopyOptions{
		SourceDirectory: sourceDirectory,
		TargetDirectory: targetDirectory,
		DateNumbers:     days,
		RootFileNames:   []string{retention.RetentionFileName, retention.QualityFileName, store.MetricAliasesFileName},
	})
	if err != nil {
		return BackupResult{}, err
	}
	effectiveStart := days[0]
	if options.StartDay != nil {
		effectiveStart = *options.StartDay
	}
	effectiveEnd := days[len(days)-1]
	if options.EndDay != nil {
		effectiveEnd = *options.EndDay
	}
	startTimestamp, err := format.TimestampFromDateNumber(effectiveStart)
	if err != nil {
		return BackupResult{}, err
	}
	endTimestamp, err := format.NextDayTimestampFromDateNumber(effectiveEnd)
	if err != nil {
		return BackupResult{}, err
	}
	manifest := backupManifest{
		Version:   1,
		Tool:      "ss-rtdb",
		Database:  database,
		Mode:      "range",
		StartDay:  effectiveStart,
		EndDay:    effectiveEnd,
		Days:      days,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return BackupResult{}, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: encode the backup manifest")
	}
	if err := os.WriteFile(filepath.Join(targetDirectory, BackupManifestFileName),
		append(manifestBytes, '\n'), 0o644); err != nil {
		return BackupResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err, "engine: write the backup manifest")
	}
	return BackupResult{
		Database:        database,
		TargetDirectory: targetDirectory,
		FileCount:       copied.FileCount,
		TotalBytes:      copied.TotalBytes,
		Partial:         true,
		Days:            days,
		Range: &BackupRange{
			StartDay:       effectiveStart,
			EndDay:         effectiveEnd,
			DayCount:       len(days),
			StartTimestamp: startTimestamp,
			EndTimestamp:   endTimestamp - 1,
		},
	}, nil
}

// Restore replaces a database from a backup directory (or merges a range backup's days). The write
// context is closed first, the directory replaced or merged, then startup recovery reruns for that
// database and the WAL is replayed, so the database is immediately readable and writable again.
func (e *Engine) Restore(ctx context.Context, targetDir string, database string) (RestoreResult, error) {
	if err := e.ready(ctx); err != nil {
		return RestoreResult{}, err
	}
	sourceDirectory := filepath.Join(targetDir, database)
	if !retention.DirectoryExists(sourceDirectory) {
		return RestoreResult{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"engine: the database does not exist in the backup: %s", sourceDirectory)
	}
	targetDirectory := filepath.Join(e.dataDir, database)

	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	manifest, err := readBackupManifest(sourceDirectory)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := e.closeDatabaseContext(database); err != nil {
		return RestoreResult{}, err
	}
	e.invalidateReadState(database)

	var copied retention.DirectoryCopyResult
	mode := "replace"
	var days []uint32
	if manifest != nil {
		mode = "merge"
		days = manifest.Days
		copied, err = retention.MergeDayDirectories(retention.DayCopyOptions{
			SourceDirectory: sourceDirectory,
			TargetDirectory: targetDirectory,
			DateNumbers:     manifest.Days,
			RootFileNames:   []string{retention.RetentionFileName, retention.QualityFileName, store.MetricAliasesFileName},
		})
		if err != nil {
			return RestoreResult{}, err
		}
		// The manifest is backup metadata; never leak it into the live data root.
		if err := os.Remove(filepath.Join(targetDirectory, BackupManifestFileName)); err != nil && !os.IsNotExist(err) {
			return RestoreResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
				"engine: remove the backup manifest after restore")
		}
	} else {
		copied, err = retention.CopyDirectoryReplacing(sourceDirectory, targetDirectory)
		if err != nil {
			return RestoreResult{}, err
		}
	}

	report, err := recovery.Recover(recovery.Options{DataDir: e.dataDir, Databases: []string{database}})
	if err != nil {
		return RestoreResult{}, err
	}
	context, err := e.openDatabase(database)
	if err != nil {
		return RestoreResult{}, err
	}
	e.databases[database] = context
	for _, databaseReport := range report.Databases {
		if databaseReport.Database == database && len(databaseReport.ReplayedEntries) > 0 {
			if err := context.replay(databaseReport.ReplayedEntries); err != nil {
				return RestoreResult{}, err
			}
		}
	}
	e.invalidateReadState(database)
	// Aliases may have been replaced/merged with the backup; drop the cached map.
	e.aliasMu.Lock()
	delete(e.metricAliases, database)
	e.aliasMu.Unlock()
	// The restored directory set may differ from the backup's metrics.json (merge) or its day
	// fingerprints may have changed during recovery: rebuild the database-level metadata eagerly.
	e.tryRefreshDatabaseMetricsLocked(database)

	result := RestoreResult{
		Database:        database,
		SourceDirectory: sourceDirectory,
		FileCount:       copied.FileCount,
		TotalBytes:      copied.TotalBytes,
		Mode:            mode,
		Days:            days,
	}
	return result, nil
}

// readBackupManifest parses a range backup's manifest. An absent file yields nil (whole-database
// backup); a malformed manifest fails on purpose so a corrupt manifest never silently degrades into
// a whole-database replacement.
func readBackupManifest(backupDirectory string) (*backupManifest, error) {
	filePath := filepath.Join(backupDirectory, BackupManifestFileName)
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "engine: read the backup manifest %s", filePath)
	}
	var parsed backupManifest
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, rtdberrors.New(rtdberrors.CodeIO,
			"engine: backup manifest is not a valid JSON object %s: %v", filePath, err)
	}
	seen := make(map[uint32]struct{}, len(parsed.Days))
	days := make([]uint32, 0, len(parsed.Days))
	for _, day := range parsed.Days {
		if _, ok := seen[day]; ok {
			continue
		}
		seen[day] = struct{}{}
		days = append(days, day)
	}
	sort.Slice(days, func(left, right int) bool { return days[left] < days[right] })
	if parsed.Mode != "range" || len(days) == 0 {
		return nil, rtdberrors.New(rtdberrors.CodeIO,
			"engine: backup manifest is not a valid range manifest (mode/days missing): %s", filePath)
	}
	return &parsed, nil
}
