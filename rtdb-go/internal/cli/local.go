// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Offline `rtdbctl` operations against a local data root (spec/cli/commands.md §4.1). These mirror
// rtdb-node/packages/cli/src/local.ts: `size` is pure filesystem arithmetic, `repair` /
// `archive` / `restore --archive` take the data root lock explicitly, and a whole-database
// `restore` opens the engine for the duration (the open acquires the lock and reruns recovery).

package cli

import (
	"context"
	"os"
	"path/filepath"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/lock"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/recovery"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
)

// RepairSummary is the repair payload (spec/cli/commands.md §5, `repair` row).
type RepairSummary struct {
	Database                 string  `json:"database"`
	DateNumber               *uint32 `json:"dateNumber"`
	SegmentCount             int     `json:"segmentCount"`
	TruncatedSegmentCount    int     `json:"truncatedSegmentCount"`
	TruncatedBytes           int64   `json:"truncatedBytes"`
	RebuiltIndexCount        int     `json:"rebuiltIndexCount"`
	RebuiltSegmentIndexes    []int   `json:"rebuiltSegmentIndexes"`
	ReplayedEntryCount       int     `json:"replayedEntryCount"`
	DiscardedWalTailBytes    int64   `json:"discardedWalTailBytes"`
	RecoveredWalEntries      int     `json:"recoveredWalEntries"`
	DiscardedCorruptWalBytes int64   `json:"discardedCorruptWalBytes"`
}

// RestoreSummary is the whole-database restore payload.
type RestoreSummary struct {
	Database        string   `json:"database"`
	SourceDirectory string   `json:"sourceDirectory"`
	TargetDirectory string   `json:"targetDirectory"`
	FileCount       int      `json:"fileCount"`
	TotalBytes      int64    `json:"totalBytes"`
	Mode            string   `json:"mode"`
	Days            []uint32 `json:"days,omitempty"`
}

// ArchiveDaySummary is one manual day-archive payload.
type ArchiveDaySummary struct {
	Database        string `json:"database"`
	DayLabel        string `json:"dayLabel"`
	ArchiveFilePath string `json:"archiveFilePath"`
	EntryCount      int    `json:"entryCount"`
	TotalBytes      int64  `json:"totalBytes"`
}

// RestoreDaySummary is one archived-day restore payload.
type RestoreDaySummary struct {
	Database              string `json:"database"`
	DayLabel              string `json:"dayLabel"`
	SourceArchiveFilePath string `json:"sourceArchiveFilePath"`
	TargetDayDirectory    string `json:"targetDayDirectory"`
	FileCount             int    `json:"fileCount"`
	TotalBytes            int64  `json:"totalBytes"`
}

// ArchiveDaySummaryList is the `archive` (list) payload.
type ArchiveDaySummaryList struct {
	Database         string               `json:"database"`
	ArchiveDirectory string               `json:"archiveDirectory"`
	Archives         []ArchivedDaySummary `json:"archives"`
}

// ArchivedDaySummary is one landed archive row.
type ArchivedDaySummary struct {
	DateNumber      uint32 `json:"dateNumber"`
	DayLabel        string `json:"dayLabel"`
	ArchiveFilePath string `json:"archiveFilePath"`
	TotalBytes      int64  `json:"totalBytes"`
}

// MetricMetadataRebuildSummary is the `metadata rebuild` payload (fields match the Node CLI).
type MetricMetadataRebuildSummary struct {
	Database    string   `json:"database"`
	StartDay    *uint32  `json:"startDay"`
	EndDay      *uint32  `json:"endDay"`
	RebuiltDays []uint32 `json:"rebuiltDays"`
	MetricCount int      `json:"metricCount"`
}

// archiveDirectoryPath returns `{dataDir}/archive`.
func archiveDirectoryPath(dataDir string) string {
	return filepath.Join(dataDir, retention.ArchiveDirectoryName)
}

// requireDatabaseDirectory fails with E_DB_NOT_FOUND when a database directory is absent.
func requireDatabaseDirectory(dataDir string, database string) error {
	directory := filepath.Join(dataDir, database)
	if !retention.DirectoryExists(directory) {
		return rtdberrors.New(rtdberrors.CodeDatabaseNotFound, "cli: database does not exist: %s", directory)
	}
	return nil
}

// MeasureDatabaseSize measures one database's footprint (no data root lock).
func MeasureDatabaseSize(dataDir string, database string) (retention.DatabaseSizeReport, error) {
	return retention.MeasureDatabaseSize(dataDir, database)
}

// ReadRetentionDaysOffline reads the per-database retention override (ok=false when unset).
func ReadRetentionDaysOffline(dataDir string, database string) (int, bool, error) {
	return retention.ReadRetentionDays(dataDir, database)
}

// RepairDatabase runs a startup-style recovery pass on one database under the data root lock.
// `dateNumber` only narrows the reported detail (recovery itself is database-scoped and idempotent).
// `recoverWal` enables the explicit malformed-WAL-line salvage pass (offline only).
func RepairDatabase(dataDir string, database string, dateNumber *uint32, recoverWal bool) (RepairSummary, error) {
	if err := requireDatabaseDirectory(dataDir, database); err != nil {
		return RepairSummary{}, err
	}
	dataRootLock, err := lock.New(dataDir)
	if err != nil {
		return RepairSummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return RepairSummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()

	report, err := recovery.Recover(recovery.Options{DataDir: dataDir, Databases: []string{database}, RecoverWal: recoverWal})
	if err != nil {
		return RepairSummary{}, err
	}
	summary := RepairSummary{Database: database, DateNumber: dateNumber, RebuiltSegmentIndexes: []int{}}
	for _, databaseReport := range report.Databases {
		if databaseReport.Database != database {
			continue
		}
		for _, segment := range databaseReport.Segments {
			if dateNumber != nil && segment.DateNumber != *dateNumber {
				continue
			}
			summary.SegmentCount++
			if segment.TruncatedBytes > 0 {
				summary.TruncatedSegmentCount++
			}
			summary.TruncatedBytes += segment.TruncatedBytes
			if segment.IndexRebuilt {
				summary.RebuiltIndexCount++
				summary.RebuiltSegmentIndexes = append(summary.RebuiltSegmentIndexes,
					int(segment.DateNumber)*1000+segment.Sequence)
			}
		}
		for _, walFile := range databaseReport.WalFiles {
			if dateNumber != nil && walFile.DateNumber != *dateNumber {
				continue
			}
			summary.ReplayedEntryCount += walFile.EntryCount
			summary.DiscardedWalTailBytes += walFile.DiscardedTailBytes
			summary.RecoveredWalEntries += walFile.RecoveredEntryCount
			summary.DiscardedCorruptWalBytes += walFile.DiscardedCorruptBytes
		}
	}
	return summary, nil
}

// RestoreDatabase restores `{backupDir}/{database}` into the data root by opening the engine for the
// duration (the engine acquires the lock, reruns that database's recovery and replays the WAL).
func RestoreDatabase(ctx context.Context, dataDir string, database string, backupDir string) (RestoreSummary, error) {
	engine, err := rtdbcore.Open(ctx, rtdbcore.DefaultOptions(dataDir))
	if err != nil {
		return RestoreSummary{}, err
	}
	defer func() { _ = engine.Close(ctx) }()
	result, err := engine.Restore(ctx, backupDir, database)
	if err != nil {
		return RestoreSummary{}, err
	}
	return RestoreSummary{
		Database:        result.Database,
		SourceDirectory: result.SourceDirectory,
		TargetDirectory: filepath.Join(dataDir, database),
		FileCount:       result.FileCount,
		TotalBytes:      result.TotalBytes,
		Mode:            result.Mode,
		Days:            result.Days,
	}, nil
}

// RebuildDatabaseMetricMetadata rebuilds the derived metric metadata of one database offline (day
// sidecars + metrics.json), optionally limited to an inclusive day range. Opens the engine for the
// duration, which acquires the data root lock and reruns that database's startup recovery.
func RebuildDatabaseMetricMetadata(ctx context.Context, dataDir string, database string, startDay *uint32, endDay *uint32) (MetricMetadataRebuildSummary, error) {
	if err := requireDatabaseDirectory(dataDir, database); err != nil {
		return MetricMetadataRebuildSummary{}, err
	}
	engine, err := rtdbcore.Open(ctx, rtdbcore.DefaultOptions(dataDir))
	if err != nil {
		return MetricMetadataRebuildSummary{}, err
	}
	defer func() { _ = engine.Close(ctx) }()
	result, err := engine.RebuildMetricMetadata(ctx, database, rtdbcore.MetricMetadataRebuildOptions{
		StartDay: startDay,
		EndDay:   endDay,
	})
	if err != nil {
		return MetricMetadataRebuildSummary{}, err
	}
	rebuiltDays := result.RebuiltDays
	if rebuiltDays == nil {
		rebuiltDays = make([]uint32, 0)
	}
	return MetricMetadataRebuildSummary{
		Database:    result.Database,
		StartDay:    result.StartDay,
		EndDay:      result.EndDay,
		RebuiltDays: rebuiltDays,
		MetricCount: result.MetricCount,
	}, nil
}

// ListDatabaseArchives lists a database's landed day archives (no data root lock needed).
func ListDatabaseArchives(dataDir string, database string) (ArchiveDaySummaryList, error) {
	archiveDirectory := archiveDirectoryPath(dataDir)
	entries, err := retention.ListArchivedDays(archiveDirectory, database)
	if err != nil {
		return ArchiveDaySummaryList{}, err
	}
	list := ArchiveDaySummaryList{
		Database:         database,
		ArchiveDirectory: archiveDirectory,
		Archives:         make([]ArchivedDaySummary, 0, len(entries)),
	}
	for _, entry := range entries {
		list.Archives = append(list.Archives, ArchivedDaySummary{
			DateNumber:      entry.DateNumber,
			DayLabel:        retention.FormatDateFolderName(entry.DateNumber),
			ArchiveFilePath: entry.ArchiveFilePath,
			TotalBytes:      entry.TotalBytes,
		})
	}
	return list, nil
}

// ArchiveDatabaseDay packs one day directory to `{dataDir}/archive/{db}/yyyyMMdd.tar.gz` under the
// data root lock (the day may still hold the active segment).
func ArchiveDatabaseDay(dataDir string, database string, dateNumber uint32) (ArchiveDaySummary, error) {
	if err := requireDatabaseDirectory(dataDir, database); err != nil {
		return ArchiveDaySummary{}, err
	}
	dayDirectory := retention.DayDirectoryPath(dataDir, database, dateNumber)
	if !retention.DirectoryExists(dayDirectory) {
		return ArchiveDaySummary{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"cli: day directory does not exist: %s", dayDirectory)
	}
	dataRootLock, err := lock.New(dataDir)
	if err != nil {
		return ArchiveDaySummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return ArchiveDaySummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()

	result, err := retention.ArchiveDayDirectory(retention.ArchiveOptions{
		Database:           database,
		DateNumber:         dateNumber,
		SourceDayDirectory: dayDirectory,
		ArchiveDirectory:   archiveDirectoryPath(dataDir),
	})
	if err != nil {
		return ArchiveDaySummary{}, err
	}
	return ArchiveDaySummary{
		Database:        database,
		DayLabel:        retention.FormatDateFolderName(dateNumber),
		ArchiveFilePath: result.ArchiveFilePath,
		EntryCount:      result.EntryCount,
		TotalBytes:      result.TotalBytes,
	}, nil
}

// RestoreDatabaseDayFromArchive extracts one archived day back into the data root (whole-day
// replacement under the lock) followed by that database's recovery pass.
func RestoreDatabaseDayFromArchive(dataDir string, database string, dateNumber uint32) (RestoreDaySummary, error) {
	if err := requireDatabaseDirectory(dataDir, database); err != nil {
		return RestoreDaySummary{}, err
	}
	dayLabel := retention.FormatDateFolderName(dateNumber)
	archiveFilePath := filepath.Join(archiveDirectoryPath(dataDir), database, dayLabel+retention.ArchiveFileExtension)
	if _, err := os.Stat(archiveFilePath); err != nil {
		return RestoreDaySummary{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"cli: day archive does not exist: %s", archiveFilePath)
	}
	dataRootLock, err := lock.New(dataDir)
	if err != nil {
		return RestoreDaySummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return RestoreDaySummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()

	targetDayDirectory := retention.DayDirectoryPath(dataDir, database, dateNumber)
	extracted, err := retention.ExtractTarGzipArchive(retention.ExtractOptions{
		ArchiveFilePath:    archiveFilePath,
		TargetDayDirectory: targetDayDirectory,
	})
	if err != nil {
		return RestoreDaySummary{}, err
	}
	if _, err := recovery.Recover(recovery.Options{DataDir: dataDir, Databases: []string{database}}); err != nil {
		return RestoreDaySummary{}, err
	}
	return RestoreDaySummary{
		Database:              database,
		DayLabel:              dayLabel,
		SourceArchiveFilePath: archiveFilePath,
		TargetDayDirectory:    targetDayDirectory,
		FileCount:             extracted.FileCount,
		TotalBytes:            extracted.TotalBytes,
	}, nil
}
