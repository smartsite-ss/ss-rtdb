// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package retention

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// File extensions of the data files (kept local so this package does not import `store`).
const (
	segmentExtension = ".seg"
	indexExtension   = ".idx"
	walExtension     = ".wal"
)

// DayFileEntry is one file inside a day directory. Name is relative to that directory and uses `/`.
type DayFileEntry struct {
	Name  string
	Bytes int64
	// ModifiedAt is the file's modification time (ms epoch). The console lists it next to the size so an
	// operator can tell a long-sealed day from one that is still being appended to.
	ModifiedAt int64
}

// MetadataFileEntry is one database-level metadata file at the database root. Name is the file name.
type MetadataFileEntry struct {
	Name       string
	Bytes      int64
	ModifiedAt int64
}

// DaySizeEntry is one day directory's footprint plus its individual files.
type DaySizeEntry struct {
	DateNumber uint32
	DayLabel   string
	FileCount  int
	TotalBytes int64
	Files      []DayFileEntry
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
	// MetadataFiles lists the database-level metadata files at the database root.
	MetadataFiles []MetadataFileEntry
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
		files, err := measureDayFiles(filepath.Join(directory, FormatDateFolderName(dateNumber)))
		if err != nil {
			return DatabaseSizeReport{}, err
		}
		totalBytes := int64(0)
		for _, file := range files {
			totalBytes += file.Bytes
		}
		report.Days = append(report.Days, DaySizeEntry{
			DateNumber: dateNumber,
			DayLabel:   FormatDateFolderName(dateNumber),
			FileCount:  len(files),
			TotalBytes: totalBytes,
			Files:      files,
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
	metadataFiles, err := measureMetadataFiles(directory)
	if err != nil {
		return DatabaseSizeReport{}, err
	}
	report.MetadataFiles = metadataFiles
	return report, nil
}

// measureMetadataFiles lists the known database-level metadata files at the database root. A stray WAL or
// user note is not metadata, so the console gets a stable, understandable set of rows.
func measureMetadataFiles(databaseDirectory string) ([]MetadataFileEntry, error) {
	names := []string{format.DatabaseMetricsFileName, QualityFileName, RetentionFileName}
	files := make([]MetadataFileEntry, 0, len(names))
	for _, name := range names {
		info, err := os.Stat(filepath.Join(databaseDirectory, name))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err,
				"retention: stat metadata file %s", filepath.Join(databaseDirectory, name))
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, MetadataFileEntry{
			Name:       name,
			Bytes:      info.Size(),
			ModifiedAt: info.ModTime().UnixMilli(),
		})
	}
	return files, nil
}

// measureDayFiles lists every regular file below one day directory, sorted by relative name.
func measureDayFiles(dayDirectory string) ([]DayFileEntry, error) {
	files := make([]DayFileEntry, 0)
	var collect func(string) error
	collect = func(currentDirectory string) error {
		entries, err := os.ReadDir(currentDirectory)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read directory %s", currentDirectory)
		}
		for _, entry := range entries {
			entryPath := filepath.Join(currentDirectory, entry.Name())
			if entry.IsDir() {
				if err := collect(entryPath); err != nil {
					return err
				}
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: stat %s", entryPath)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			relative, err := filepath.Rel(dayDirectory, entryPath)
			if err != nil {
				return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: relative path %s", entryPath)
			}
			files = append(files, DayFileEntry{
				Name:       filepath.ToSlash(relative),
				Bytes:      info.Size(),
				ModifiedAt: info.ModTime().UnixMilli(),
			})
		}
		return nil
	}
	if err := collect(dayDirectory); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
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
