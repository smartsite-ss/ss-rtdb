// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package retention

import (
	"os"
	"path/filepath"
	"strings"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// File extensions of the data files (kept local so this package does not import `store`).
const (
	segmentExtension = ".seg"
	indexExtension   = ".idx"
	walExtension     = ".wal"
)

// DaySizeEntry is one day directory's footprint.
type DaySizeEntry struct {
	DateNumber uint32
	DayLabel   string
	FileCount  int
	TotalBytes int64
}

// SizeBreakdown splits a database's bytes by file role.
type SizeBreakdown struct {
	SegmentBytes int64
	IndexBytes   int64
	WALBytes     int64
	OtherBytes   int64
}

// DatabaseSizeReport is a database's on-disk footprint plus its per-day detail and policy state.
type DatabaseSizeReport struct {
	Database      string
	Directory     string
	FileCount     int
	TotalBytes    int64
	Breakdown     SizeBreakdown
	RetentionDays *int
	Days          []DaySizeEntry
}

// MeasureDatabaseSize measures one database's on-disk footprint. It takes **no data-root lock**: the
// result is a point-in-time snapshot, safe to take while the server is writing.
func MeasureDatabaseSize(dataDir string, database string) (DatabaseSizeReport, error) {
	if !isDatabaseName(database) {
		return DatabaseSizeReport{}, rtdberrors.New(rtdberrors.CodeInternal,
			"retention: invalid database name %q", database)
	}
	directory := filepath.Join(dataDir, database)
	if !DirectoryExists(directory) {
		return DatabaseSizeReport{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"retention: database does not exist: %s", directory)
	}
	total, err := MeasureDirectory(directory)
	if err != nil {
		return DatabaseSizeReport{}, err
	}
	days, err := listDayDirectoryNumbers(directory)
	if err != nil {
		return DatabaseSizeReport{}, err
	}
	report := DatabaseSizeReport{
		Database:   database,
		Directory:  directory,
		FileCount:  total.FileCount,
		TotalBytes: total.TotalBytes,
		Days:       make([]DaySizeEntry, 0, len(days)),
	}
	for _, dateNumber := range days {
		measured, err := MeasureDirectory(filepath.Join(directory, FormatDateFolderName(dateNumber)))
		if err != nil {
			return DatabaseSizeReport{}, err
		}
		report.Days = append(report.Days, DaySizeEntry{
			DateNumber: dateNumber,
			DayLabel:   FormatDateFolderName(dateNumber),
			FileCount:  measured.FileCount,
			TotalBytes: measured.TotalBytes,
		})
	}
	breakdown, err := measureBreakdown(directory, days)
	if err != nil {
		return DatabaseSizeReport{}, err
	}
	report.Breakdown = breakdown
	if override, ok, err := ReadRetentionDays(dataDir, database); err != nil {
		return DatabaseSizeReport{}, err
	} else if ok {
		report.RetentionDays = &override
	}
	return report, nil
}

// measureBreakdown splits the bytes of one database directory by file role.
func measureBreakdown(databaseDirectory string, days []uint32) (SizeBreakdown, error) {
	breakdown := SizeBreakdown{}
	directories := []string{databaseDirectory}
	for _, dateNumber := range days {
		directories = append(directories, filepath.Join(databaseDirectory, FormatDateFolderName(dateNumber)))
	}
	for _, directory := range directories {
		entries, err := os.ReadDir(directory)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return breakdown, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read %s", directory)
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return breakdown, rtdberrors.Wrap(rtdberrors.CodeIO, err,
					"retention: stat %s", filepath.Join(directory, entry.Name()))
			}
			switch {
			case strings.HasSuffix(entry.Name(), segmentExtension):
				breakdown.SegmentBytes += info.Size()
			case strings.HasSuffix(entry.Name(), indexExtension):
				breakdown.IndexBytes += info.Size()
			case strings.HasSuffix(entry.Name(), walExtension):
				breakdown.WALBytes += info.Size()
			default:
				breakdown.OtherBytes += info.Size()
			}
		}
	}
	return breakdown, nil
}

// listDayDirectoryNumbers lists the `yyyyMMdd` sub-directories of a database directory, ascending.
func listDayDirectoryNumbers(databaseDirectory string) ([]uint32, error) {
	entries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read %s", databaseDirectory)
	}
	days := make([]uint32, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if dateNumber, ok := ParseDateFolderName(entry.Name()); ok {
			days = append(days, dateNumber)
		}
	}
	sortUint32(days)
	return days, nil
}

// ListDayDirectoryNumbers is the exported form used by backup and retention sweeps.
func ListDayDirectoryNumbers(dataDir string, database string) ([]uint32, error) {
	return listDayDirectoryNumbers(filepath.Join(dataDir, database))
}

// sortUint32 sorts ascending (insertion sort keeps the helper dependency-free for tiny slices).
func sortUint32(values []uint32) {
	for index := 1; index < len(values); index++ {
		current := values[index]
		position := index - 1
		for position >= 0 && values[position] > current {
			values[position+1] = values[position]
			position--
		}
		values[position+1] = current
	}
}

// isDatabaseName mirrors the database naming rule (`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`).
func isDatabaseName(name string) bool {
	if len(name) < 1 || len(name) > 63 {
		return false
	}
	first := name[0]
	if (first < 'a' || first > 'z') && (first < 'A' || first > 'Z') {
		return false
	}
	for index := 1; index < len(name); index++ {
		character := name[index]
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || character == '_' {
			continue
		}
		return false
	}
	return true
}
