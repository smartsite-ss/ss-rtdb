// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package retention

import (
	"io"
	"os"
	"path/filepath"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// CopyDirectoryReplacing clears the target and copies the source directory wholesale (backup and
// restore share it). The result counts the bytes actually written into the target.
func CopyDirectoryReplacing(sourceDirectory string, targetDirectory string) (DirectoryCopyResult, error) {
	if !DirectoryExists(sourceDirectory) {
		return DirectoryCopyResult{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"retention: source directory does not exist: %s", sourceDirectory)
	}
	if err := os.RemoveAll(targetDirectory); err != nil {
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: clear the target directory %s", targetDirectory)
	}
	if err := os.MkdirAll(filepath.Dir(targetDirectory), 0o755); err != nil {
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create the parent of %s", targetDirectory)
	}
	if err := copyTree(sourceDirectory, targetDirectory); err != nil {
		return DirectoryCopyResult{}, err
	}
	return MeasureDirectory(targetDirectory)
}

// CopyDayDirectoriesReplacing clears the target and copies only the selected day directories plus
// the optional root-level files (day-granular range backup). Missing day directories are skipped, so
// a range that partly predates the first write still succeeds.
func CopyDayDirectoriesReplacing(options DayCopyOptions) (DirectoryCopyResult, error) {
	if !DirectoryExists(options.SourceDirectory) {
		return DirectoryCopyResult{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"retention: directory to back up does not exist: %s", options.SourceDirectory)
	}
	if err := os.RemoveAll(options.TargetDirectory); err != nil {
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: clear the target directory %s", options.TargetDirectory)
	}
	if err := os.MkdirAll(options.TargetDirectory, 0o755); err != nil {
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create the target directory %s", options.TargetDirectory)
	}
	for _, dateNumber := range options.DateNumbers {
		folderName := FormatDateFolderName(dateNumber)
		source := filepath.Join(options.SourceDirectory, folderName)
		if !DirectoryExists(source) {
			continue
		}
		if err := copyTree(source, filepath.Join(options.TargetDirectory, folderName)); err != nil {
			return DirectoryCopyResult{}, err
		}
	}
	for _, fileName := range options.RootFileNames {
		source := filepath.Join(options.SourceDirectory, fileName)
		if !fileExists(source) {
			continue
		}
		if err := copyFile(source, filepath.Join(options.TargetDirectory, fileName)); err != nil {
			return DirectoryCopyResult{}, err
		}
	}
	return MeasureDirectory(options.TargetDirectory)
}

// MergeDayDirectories merges backup day directories into an existing database directory. A day that
// exists in both is replaced as a whole (the backup wins for that day); every other day of the target
// is untouched, which is what makes a range restore safe. Root-level files are copied only when the
// target does not have them, so a live policy file is never silently overwritten by an older backup.
func MergeDayDirectories(options DayCopyOptions) (DirectoryCopyResult, error) {
	if !DirectoryExists(options.SourceDirectory) {
		return DirectoryCopyResult{}, rtdberrors.New(rtdberrors.CodeDatabaseNotFound,
			"retention: backup directory does not exist: %s", options.SourceDirectory)
	}
	result := DirectoryCopyResult{}
	if err := os.MkdirAll(options.TargetDirectory, 0o755); err != nil {
		return result, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create the target directory %s", options.TargetDirectory)
	}
	for _, dateNumber := range options.DateNumbers {
		folderName := FormatDateFolderName(dateNumber)
		source := filepath.Join(options.SourceDirectory, folderName)
		if !DirectoryExists(source) {
			continue
		}
		target := filepath.Join(options.TargetDirectory, folderName)
		if err := os.RemoveAll(target); err != nil {
			return result, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: clear the day directory %s", target)
		}
		if err := copyTree(source, target); err != nil {
			return result, err
		}
		measured, err := MeasureDirectory(target)
		if err != nil {
			return result, err
		}
		result.FileCount += measured.FileCount
		result.TotalBytes += measured.TotalBytes
	}
	for _, fileName := range options.RootFileNames {
		source := filepath.Join(options.SourceDirectory, fileName)
		target := filepath.Join(options.TargetDirectory, fileName)
		if !fileExists(source) || fileExists(target) {
			continue
		}
		if err := copyFile(source, target); err != nil {
			return result, err
		}
		info, err := os.Stat(target)
		if err != nil {
			return result, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: stat %s", target)
		}
		result.FileCount++
		result.TotalBytes += info.Size()
	}
	return result, nil
}

// DayCopyOptions configures a day-granular copy or merge.
type DayCopyOptions struct {
	SourceDirectory string
	TargetDirectory string
	DateNumbers     []uint32
	RootFileNames   []string
}

// copyTree copies a directory recursively, creating the target.
func copyTree(sourceDirectory string, targetDirectory string) error {
	if err := os.MkdirAll(targetDirectory, 0o755); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: create %s", targetDirectory)
	}
	entries, err := os.ReadDir(sourceDirectory)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read %s", sourceDirectory)
	}
	for _, entry := range entries {
		source := filepath.Join(sourceDirectory, entry.Name())
		target := filepath.Join(targetDirectory, entry.Name())
		if entry.IsDir() {
			if err := copyTree(source, target); err != nil {
				return err
			}
			continue
		}
		if !entry.Type().IsRegular() {
			continue
		}
		if err := copyFile(source, target); err != nil {
			return err
		}
	}
	return nil
}

// copyFile copies one regular file, truncating the target.
func copyFile(source string, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: open %s", source)
	}
	defer func() { _ = input.Close() }()
	output, err := os.Create(target)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: create %s", target)
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: copy %s -> %s", source, target)
	}
	if err := output.Close(); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: close %s", target)
	}
	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
