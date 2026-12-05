// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package atomicfile writes files with the tmp + fsync + rename convention used by the whole storage
// layer (spec/format/files-v1.md §7). Readers therefore observe either the old or the new content,
// never a half-written file, even across a power loss.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Suffix is appended to the target path to build the temporary file name. It never matches a data
// file name, so scanners ignore leftovers from an interrupted write.
const Suffix = ".tmp"

// Write atomically replaces path with data: write to `<path>.tmp`, fsync, close, rename, then fsync
// the parent directory on platforms that allow opening it (Unix; Windows returns an error that is
// ignored because NTFS journals the rename itself).
func Write(path string, data []byte, perm os.FileMode) error {
	temporaryPath := path + Suffix
	file, err := os.OpenFile(temporaryPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return fmt.Errorf("atomicfile: create %s: %w", temporaryPath, err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("atomicfile: write %s: %w", temporaryPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("atomicfile: fsync %s: %w", temporaryPath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("atomicfile: close %s: %w", temporaryPath, err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("atomicfile: rename %s: %w", path, err)
	}
	syncDirectory(filepath.Dir(path))
	return nil
}

// syncDirectory fsyncs a directory entry after a rename. It is best effort: Windows cannot open a
// directory as a file, and Unix errors here only weaken durability of the rename itself.
func syncDirectory(directory string) {
	handle, err := os.Open(directory)
	if err != nil {
		return
	}
	_ = handle.Sync()
	_ = handle.Close()
}
