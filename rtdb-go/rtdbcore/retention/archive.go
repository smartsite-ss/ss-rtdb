// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package retention

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// archiveEntryNameMaxBytes is the USTAR name limit; longer names would need a PAX header.
const archiveEntryNameMaxBytes = 100

// TarEntry is one archive member (file name plus content).
type TarEntry struct {
	Name  string
	Bytes []byte
}

// WriteTarGzipArchive writes a USTAR + gzip archive atomically (tmp + rename) and returns its byte
// count. Entries are plain files; directories are not represented, which is exactly what a day
// archive needs (every member is `yyyyMMdd/file`).
func WriteTarGzipArchive(archiveFilePath string, entries []TarEntry, modifiedAtMs int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(archiveFilePath), 0o755); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create the archive directory for %s", archiveFilePath)
	}
	temporaryFilePath := archiveFilePath + ".tmp"
	written, err := writeArchiveFile(temporaryFilePath, entries, modifiedAtMs)
	if err == nil {
		err = os.Rename(temporaryFilePath, archiveFilePath)
	}
	if err != nil {
		_ = os.Remove(temporaryFilePath)
		return 0, err
	}
	return written, nil
}

func writeArchiveFile(temporaryFilePath string, entries []TarEntry, modifiedAtMs int64) (int64, error) {
	file, err := os.Create(temporaryFilePath)
	if err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: create %s", temporaryFilePath)
	}
	defer func() { _ = file.Close() }()

	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	modifiedAt := time.UnixMilli(modifiedAtMs)
	for _, entry := range entries {
		if len(entry.Name) > archiveEntryNameMaxBytes {
			return 0, rtdberrors.New(rtdberrors.CodeInternal,
				"retention: archive entry name is too long (%dB > %dB): %s",
				len(entry.Name), archiveEntryNameMaxBytes, entry.Name)
		}
		header := &tar.Header{
			Name:    entry.Name,
			Mode:    0o644,
			Size:    int64(len(entry.Bytes)),
			ModTime: modifiedAt,
			Format:  tar.FormatUSTAR,
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: write the archive header for %s", entry.Name)
		}
		if _, err := tarWriter.Write(entry.Bytes); err != nil {
			return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: write the archive entry %s", entry.Name)
		}
	}
	if err := tarWriter.Close(); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: finalize the tar stream of %s", temporaryFilePath)
	}
	if err := gzipWriter.Close(); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: finalize the gzip stream of %s", temporaryFilePath)
	}
	if err := file.Sync(); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: fsync %s", temporaryFilePath)
	}
	info, err := file.Stat()
	if err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: stat %s", temporaryFilePath)
	}
	return info.Size(), nil
}

// ReadTarGzipEntries reads every member of an archive. A decompression failure or a truncated
// member yields E_IO instead of partial content, so a restore never consumes a half-read archive.
func ReadTarGzipEntries(archiveFilePath string) ([]TarEntry, error) {
	file, err := os.Open(archiveFilePath)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: open the archive %s", archiveFilePath)
	}
	defer func() { _ = file.Close() }()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: decompress the archive %s", archiveFilePath)
	}
	defer func() { _ = gzipReader.Close() }()
	tarReader := tar.NewReader(gzipReader)
	entries := make([]TarEntry, 0, 8)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read the archive %s", archiveFilePath)
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			continue
		}
		content, err := io.ReadAll(tarReader)
		if err != nil {
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err,
				"retention: read the archive entry %s of %s", header.Name, archiveFilePath)
		}
		entries = append(entries, TarEntry{Name: header.Name, Bytes: content})
	}
	return entries, nil
}

// ArchiveDayDirectory packs every regular file of a day directory into
// `{archiveDirectory}/{database}/yyyyMMdd.tar.gz`. Members are named `yyyyMMdd/{file name}`, so
// extraction lands directly in a day directory of the same name.
func ArchiveDayDirectory(options ArchiveOptions) (ArchiveResult, error) {
	targetDirectory := filepath.Join(options.ArchiveDirectory, options.Database)
	if err := os.MkdirAll(targetDirectory, 0o755); err != nil {
		return ArchiveResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create the archive directory %s", targetDirectory)
	}
	prefix := FormatDateFolderName(options.DateNumber)
	archiveFilePath := filepath.Join(targetDirectory, prefix+ArchiveFileExtension)

	directoryEntries, err := os.ReadDir(options.SourceDayDirectory)
	if err != nil {
		return ArchiveResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: read the day directory %s", options.SourceDayDirectory)
	}
	entries := make([]TarEntry, 0, len(directoryEntries))
	for _, directoryEntry := range directoryEntries {
		if !directoryEntry.Type().IsRegular() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(options.SourceDayDirectory, directoryEntry.Name()))
		if err != nil {
			return ArchiveResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
				"retention: read %s", filepath.Join(options.SourceDayDirectory, directoryEntry.Name()))
		}
		entries = append(entries, TarEntry{Name: prefix + "/" + directoryEntry.Name(), Bytes: content})
	}
	sort.Slice(entries, func(left, right int) bool { return entries[left].Name < entries[right].Name })

	modifiedAt := options.ModifiedAtMs
	if modifiedAt == 0 {
		modifiedAt = time.Now().UnixMilli()
	}
	totalBytes, err := WriteTarGzipArchive(archiveFilePath, entries, modifiedAt)
	if err != nil {
		return ArchiveResult{}, err
	}
	return ArchiveResult{ArchiveFilePath: archiveFilePath, EntryCount: len(entries), TotalBytes: totalBytes}, nil
}

// ArchiveOptions configures one day archive.
type ArchiveOptions struct {
	Database           string
	DateNumber         uint32
	SourceDayDirectory string
	ArchiveDirectory   string
	// ModifiedAtMs is the archive mtime (0 = now); fixed values keep repeat runs byte-identical.
	ModifiedAtMs int64
}

// ListArchivedDays lists a database's landed day archives (ascending by date). A missing directory
// yields an empty list; `.tmp` side files never match the extension and are skipped.
func ListArchivedDays(archiveDirectory string, database string) ([]ArchivedDayEntry, error) {
	directory := filepath.Join(archiveDirectory, database)
	entries, err := os.ReadDir(directory)
	if err != nil {
		if os.IsNotExist(err) {
			return []ArchivedDayEntry{}, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "retention: read the archive directory %s", directory)
	}
	archives := make([]ArchivedDayEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ArchiveFileExtension) {
			continue
		}
		label := strings.TrimSuffix(entry.Name(), ArchiveFileExtension)
		dateNumber, ok := ParseDateFolderName(label)
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err,
				"retention: stat the archive %s", filepath.Join(directory, entry.Name()))
		}
		archives = append(archives, ArchivedDayEntry{
			DateNumber:      dateNumber,
			ArchiveFilePath: filepath.Join(directory, entry.Name()),
			TotalBytes:      info.Size(),
		})
	}
	sort.Slice(archives, func(left, right int) bool { return archives[left].DateNumber < archives[right].DateNumber })
	return archives, nil
}

// ExtractTarGzipArchive restores a day archive into a day directory. Entries are written into a
// sibling `{target}.extracting` directory and renamed into place, so an interrupted extraction can
// never leave a half-written day directory in the data root.
func ExtractTarGzipArchive(options ExtractOptions) (DirectoryCopyResult, error) {
	entries, err := ReadTarGzipEntries(options.ArchiveFilePath)
	if err != nil {
		return DirectoryCopyResult{}, err
	}
	temporaryDirectory := options.TargetDayDirectory + ".extracting"
	if err := os.RemoveAll(temporaryDirectory); err != nil {
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: clear %s", temporaryDirectory)
	}
	result := DirectoryCopyResult{}
	cleanup := func() { _ = os.RemoveAll(temporaryDirectory) }
	if err := os.MkdirAll(temporaryDirectory, 0o755); err != nil {
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create %s", temporaryDirectory)
	}
	for _, entry := range entries {
		fileName, err := archiveEntryFileName(entry.Name, options.ArchiveFilePath)
		if err != nil {
			cleanup()
			return DirectoryCopyResult{}, err
		}
		if err := writeFileAtomic(filepath.Join(temporaryDirectory, fileName), entry.Bytes); err != nil {
			cleanup()
			return DirectoryCopyResult{}, err
		}
		result.FileCount++
		result.TotalBytes += int64(len(entry.Bytes))
	}
	if err := os.RemoveAll(options.TargetDayDirectory); err != nil {
		cleanup()
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: replace the day directory %s", options.TargetDayDirectory)
	}
	if err := os.MkdirAll(filepath.Dir(options.TargetDayDirectory), 0o755); err != nil {
		cleanup()
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: create the parent of %s", options.TargetDayDirectory)
	}
	if err := os.Rename(temporaryDirectory, options.TargetDayDirectory); err != nil {
		cleanup()
		return DirectoryCopyResult{}, rtdberrors.Wrap(rtdberrors.CodeIO, err,
			"retention: rename %s", options.TargetDayDirectory)
	}
	return result, nil
}

// ExtractOptions configures one archive extraction.
type ExtractOptions struct {
	ArchiveFilePath    string
	TargetDayDirectory string
}

// archiveEntryFileName strips the `yyyyMMdd/` prefix and rejects any name that could escape the
// target directory (path separators, `..`, absolute paths).
func archiveEntryFileName(entryName string, archiveFilePath string) (string, error) {
	_, fileName, found := strings.Cut(entryName, "/")
	if !found || fileName == "" {
		return "", rtdberrors.New(rtdberrors.CodeIO,
			"retention: archive entry name has no day prefix: %q (%s)", entryName, archiveFilePath)
	}
	if fileName == "." || fileName == ".." || strings.ContainsAny(fileName, `/\`) || filepath.IsAbs(fileName) {
		return "", rtdberrors.New(rtdberrors.CodeIO,
			"retention: archive entry name would escape the target directory: %q (%s)", entryName, archiveFilePath)
	}
	return fileName, nil
}
