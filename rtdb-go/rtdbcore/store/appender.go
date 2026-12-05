// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/format"
)

// AppenderOptions configures one active-segment appender.
type AppenderOptions struct {
	DataDir string
	// Database is the owning database; the directory is created on first append.
	Database string
	// MaxBytes is the segment roll threshold (segment header plus block bytes); <= 0 uses the default.
	MaxBytes int64
	// MaxSegmentsPerDay caps the sequence number (also bounded by the 3-digit format limit).
	MaxSegmentsPerDay int
	// CreatedAt fills the segment header (ms epoch); 0 means "now".
	CreatedAt int64
}

// Appender appends blocks to one active segment per (database, day) and seals segments on roll,
// day change and close. A sealed segment gets its Footer plus index region and the `.idx` mirror
// (format files-v1: `.idx` exists iff the segment is sealed). The appender is not safe for
// concurrent use; the engine serializes writes.
type Appender struct {
	options   AppenderOptions
	maxBytes  int64
	maxPerDay int

	day        uint32
	sequence   int
	segment    string
	indexPath  string
	file       *os.File
	bytes      int64
	blocks     int
	entries    []format.IndexEntry
	headerBits uint16
	// segmentCreatedAt is the header timestamp of the active segment (preserved on resume).
	segmentCreatedAt int64
}

var (
	dayDirectoryPattern = regexp.MustCompile(`^[0-9]{8}$`)
	segmentFilePattern  = regexp.MustCompile(`^([0-9]{8})-([0-9]{3})\.seg$`)
)

// OpenAppender resumes the newest day's unsealed segment when one exists, otherwise prepares to
// create the next segment on the first append. The caller must have run recovery first, because an
// unsealed segment is trusted to end exactly at its last complete block.
func OpenAppender(options AppenderOptions) (*Appender, error) {
	if !databaseNamePattern.MatchString(options.Database) {
		return nil, rtdberrors.New(rtdberrors.CodeInternal, "store: invalid database name %q", options.Database)
	}
	if options.DataDir == "" {
		return nil, rtdberrors.New(rtdberrors.CodeIO, "store: data directory must not be empty")
	}
	maxBytes := options.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultSegmentMaxBytes
	}
	maxPerDay := options.MaxSegmentsPerDay
	if maxPerDay <= 0 || maxPerDay > format.MaxSegmentSequence {
		maxPerDay = format.MaxSegmentSequence
	}
	appender := &Appender{options: options, maxBytes: maxBytes, maxPerDay: maxPerDay}

	databaseDirectory := filepath.Join(options.DataDir, options.Database)
	days, err := listDayDirectories(databaseDirectory)
	if err != nil {
		return nil, err
	}
	if len(days) == 0 {
		return appender, nil
	}
	lastDay := days[len(days)-1]
	sequences, err := listSegmentSequences(filepath.Join(databaseDirectory, fmt.Sprintf("%08d", lastDay)), lastDay)
	if err != nil {
		return nil, err
	}
	if len(sequences) == 0 {
		return appender, nil
	}
	sequence := sequences[len(sequences)-1]
	appender.day = lastDay
	appender.sequence = sequence
	segmentPath, indexPath := segmentPaths(databaseDirectory, lastDay, sequence)
	if fileExists(indexPath) {
		// The last segment is sealed: the next append creates sequence+1.
		return appender, nil
	}
	if err := appender.resume(segmentPath, indexPath); err != nil {
		return nil, err
	}
	return appender, nil
}

// resume reopens an unsealed segment and rebuilds its index entries by scanning block headers.
func (a *Appender) resume(segmentPath string, indexPath string) error {
	file, err := os.OpenFile(segmentPath, os.O_RDWR, 0o644)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: open segment %s", segmentPath)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: stat segment %s", segmentPath)
	}
	size := info.Size()
	headerBytes := make([]byte, format.SegmentHeaderSize)
	if _, err := file.ReadAt(headerBytes, 0); err != nil {
		_ = file.Close()
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read segment header %s", segmentPath)
	}
	header, err := format.ParseHeader(headerBytes)
	if err != nil {
		_ = file.Close()
		return rtdberrors.Wrap(rtdberrors.CodeCorruptSegment, err, "store: %s", segmentPath)
	}
	cursor := int64(format.SegmentHeaderSize)
	entries := make([]format.IndexEntry, 0, 16)
	buffer := make([]byte, format.BlockHeaderFixedSize+512)
	for cursor+int64(format.BlockHeaderFixedSize) <= size {
		window := int64(len(buffer))
		if remaining := size - cursor; remaining < window {
			window = remaining
		}
		if _, err := file.ReadAt(buffer[:window], cursor); err != nil && err != io.EOF {
			_ = file.Close()
			return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read block header %s@%d", segmentPath, cursor)
		}
		blockHeader, ok := format.ParseBlockHeaderPrefix(buffer[:window], 0, int(window))
		if !ok || cursor+blockHeader.TotalLength > size {
			break
		}
		entries = append(entries, format.IndexEntry{
			MetricName:   blockHeader.MetricName,
			Offset:       uint64(cursor),
			Length:       uint64(blockHeader.TotalLength),
			PointCount:   blockHeader.PointCount,
			TimestampMin: blockHeader.TimestampMin,
			TimestampMax: blockHeader.TimestampMax,
		})
		cursor += blockHeader.TotalLength
	}
	if cursor < size {
		// Recovery truncates trailing garbage; this is a second line of defence for a caller that skipped it.
		if err := file.Truncate(cursor); err != nil {
			_ = file.Close()
			return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: truncate segment %s to %d", segmentPath, cursor)
		}
	}
	a.file = file
	a.segment = segmentPath
	a.indexPath = indexPath
	a.bytes = cursor
	a.blocks = len(entries)
	a.entries = entries
	a.headerBits = header.Flags
	a.segmentCreatedAt = header.CreatedAt
	return nil
}

// AppendBlock appends one encoded block, rolling the segment when the day changes or the size
// threshold is crossed. The sealed segment (if any) is returned so the caller can account for it.
func (a *Appender) AppendBlock(block EncodedBlock) (*SegmentInfo, error) {
	if len(block.Bytes) == 0 {
		return nil, rtdberrors.New(rtdberrors.CodeInternal, "store: empty block")
	}
	day := format.DateNumberFromTimestamp(block.Entry.TimestampMin)
	var sealed *SegmentInfo
	if a.file != nil && (day != a.day || (a.blocks > 0 && a.bytes+int64(len(block.Bytes)) > a.maxBytes)) {
		info, err := a.Seal()
		if err != nil {
			return nil, err
		}
		sealed = info
	}
	if a.file == nil {
		if err := a.openSegment(day); err != nil {
			return sealed, err
		}
	}
	if _, err := a.file.Seek(0, io.SeekEnd); err != nil {
		return sealed, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: seek segment %s", a.segment)
	}
	if _, err := a.file.Write(block.Bytes); err != nil {
		return sealed, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: append block to %s", a.segment)
	}
	entry := block.Entry
	entry.Offset = uint64(a.bytes)
	entry.Length = uint64(len(block.Bytes))
	a.entries = append(a.entries, entry)
	a.bytes += int64(len(block.Bytes))
	a.blocks++
	a.headerBits |= block.SegmentFlags
	return sealed, nil
}

// openSegment creates a fresh segment file for the day with the next free sequence.
func (a *Appender) openSegment(day uint32) error {
	databaseDirectory := filepath.Join(a.options.DataDir, a.options.Database)
	dayDirectory := filepath.Join(databaseDirectory, fmt.Sprintf("%08d", day))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: create day directory %s", dayDirectory)
	}
	next := 1
	if day == a.day && a.sequence > 0 {
		next = a.sequence + 1
	} else {
		sequences, err := listSegmentSequences(dayDirectory, day)
		if err != nil {
			return err
		}
		if len(sequences) > 0 {
			next = sequences[len(sequences)-1] + 1
		}
	}
	if next > a.maxPerDay {
		return rtdberrors.New(rtdberrors.CodeIO, "store: segment sequence for day %08d exceeds the limit (%d)", day, a.maxPerDay)
	}
	segmentPath, indexPath := segmentPaths(databaseDirectory, day, next)
	file, err := os.OpenFile(segmentPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: create segment %s", segmentPath)
	}
	createdAt := a.options.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().UnixMilli()
	}
	headerBytes := format.EncodeHeader(format.Header{
		Version:   format.FormatVersion,
		Flags:     0,
		Date:      day,
		CreatedAt: createdAt,
	})
	if _, err := file.Write(headerBytes); err != nil {
		_ = file.Close()
		_ = os.Remove(segmentPath)
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: write segment header %s", segmentPath)
	}
	a.day = day
	a.sequence = next
	a.segment = segmentPath
	a.indexPath = indexPath
	a.file = file
	a.segmentCreatedAt = createdAt
	a.bytes = int64(len(headerBytes))
	a.blocks = 0
	a.entries = nil
	a.headerBits = 0
	return nil
}

// Seal finishes the active segment: rewrite the header with the accumulated flags, append Footer and
// index region, fsync, then write the `.idx` mirror atomically. It is a no-op when no segment is open.
func (a *Appender) Seal() (*SegmentInfo, error) {
	if a.file == nil {
		return nil, nil
	}
	headerBytes := format.EncodeHeader(format.Header{
		Version:   format.FormatVersion,
		Flags:     a.headerBits,
		Date:      a.day,
		CreatedAt: a.segmentCreatedAt,
	})
	if _, err := a.file.WriteAt(headerBytes, 0); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: rewrite segment header %s", a.segment)
	}
	indexOffset := a.bytes + format.SegmentFooterSize
	footerBytes, err := format.EncodeFooter(headerBytes, indexOffset)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "store: encode footer %s", a.segment)
	}
	indexBytes, err := format.EncodeIndexRegion(a.entries)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "store: encode index region %s", a.segment)
	}
	if _, err := a.file.Seek(0, io.SeekEnd); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: seek segment %s", a.segment)
	}
	if _, err := a.file.Write(footerBytes); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: append footer to %s", a.segment)
	}
	if _, err := a.file.Write(indexBytes); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: append index region to %s", a.segment)
	}
	if err := a.file.Sync(); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: fsync segment %s", a.segment)
	}
	if err := a.file.Close(); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: close segment %s", a.segment)
	}
	if err := atomicfile.Write(a.indexPath, indexBytes, 0o644); err != nil {
		return nil, err
	}
	info := &SegmentInfo{
		Date:        a.day,
		Sequence:    a.sequence,
		SegmentPath: a.segment,
		IndexPath:   a.indexPath,
		Bytes:       int(a.bytes) + format.SegmentFooterSize + len(indexBytes),
		IndexBytes:  len(indexBytes),
		BlockCount:  a.blocks,
	}
	a.file = nil
	a.bytes = 0
	a.blocks = 0
	a.entries = nil
	a.headerBits = 0
	return info, nil
}

// Sync flushes the active segment to stable storage (no-op when no segment is open).
// Day returns the day directory the active segment lives in (0 before the first append).
func (a *Appender) Day() uint32 { return a.day }

// ActiveDay returns the day directory of the currently open **unsealed** segment (0 when the last
// segment was sealed). Retention excludes only this day, not the last sealed one.
func (a *Appender) ActiveDay() uint32 {
	if a.file == nil {
		return 0
	}
	return a.day
}

func (a *Appender) Sync() error {
	if a.file == nil {
		return nil
	}
	if err := a.file.Sync(); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: fsync segment %s", a.segment)
	}
	return nil
}

// Close seals the active segment (idempotent).
func (a *Appender) Close() error {
	_, err := a.Seal()
	return err
}

// Bytes reports the current segment size including the header (0 when no segment is open).
func (a *Appender) Bytes() int64 { return a.bytes }

// BlockCount reports the number of blocks in the active segment.
func (a *Appender) BlockCount() int { return a.blocks }

func segmentPaths(databaseDirectory string, day uint32, sequence int) (string, string) {
	dayDirectory := filepath.Join(databaseDirectory, fmt.Sprintf("%08d", day))
	base := fmt.Sprintf("%08d-%03d", day, sequence)
	return filepath.Join(dayDirectory, base+".seg"), filepath.Join(dayDirectory, base+".idx")
}

func listDayDirectories(databaseDirectory string) ([]uint32, error) {
	entries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read directory %s", databaseDirectory)
	}
	days := make([]uint32, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !dayDirectoryPattern.MatchString(entry.Name()) {
			continue
		}
		value, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil {
			continue
		}
		days = append(days, uint32(value))
	}
	sort.Slice(days, func(left, right int) bool { return days[left] < days[right] })
	return days, nil
}

func listSegmentSequences(dayDirectory string, day uint32) ([]int, error) {
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "store: read directory %s", dayDirectory)
	}
	sequences := make([]int, 0, len(entries))
	for _, entry := range entries {
		matches := segmentFilePattern.FindStringSubmatch(entry.Name())
		if matches == nil {
			continue
		}
		if matches[1] != fmt.Sprintf("%08d", day) {
			continue
		}
		sequence, err := strconv.Atoi(matches[2])
		if err != nil || sequence < 1 {
			continue
		}
		sequences = append(sequences, sequence)
	}
	sort.Ints(sequences)
	return sequences, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
