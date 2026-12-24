// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package wal implements the write-ahead log: JSONL append, group fsync, batch completion and
// safe-point truncation (spec/format/walfile-v1.md).
//
// The WAL is the only consistency point for "accepted but not yet persisted to a segment" points.
// One file per local day, one point per line, `\n` terminated. A successful append means the batch is
// recoverable; once every point of the batch has entered a segment the caller marks the batch complete
// and advances the safe point, which releases the prefix of the file.
package wal

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// AdoptedBatchID is the batch id of WAL content found on open; the caller completes it like any other
// batch once the replayed points are persisted.
const AdoptedBatchID = 0

// Point is one WAL entry. Value must be one of float64 (f64), int64 (i64), bool or string.
type Point struct {
	MetricName string
	Timestamp  int64
	Value      any
	Quality    uint8
}

// Options configures one WAL instance.
type Options struct {
	// DataDir is the data root (the WAL lives at {DataDir}/{Database}/{yyyyMMdd}/{yyyyMMdd}.wal).
	DataDir string
	// Database is the owning database name.
	Database string
	// Disabled turns every append into a no-op (batch ids still advance), for reloadable scenarios.
	Disabled bool
	// FsyncNone skips the group fsync after each append (only for reloadable scenarios).
	FsyncNone bool
	// DoNotAdoptExisting skips registering pre-existing content as the adopted batch.
	DoNotAdoptExisting bool
}

// FileRange is the on-disk range a batch occupies inside one day file.
type FileRange struct {
	DateNumber  uint32
	StartOffset int64
	EndOffset   int64
}

// Receipt is the outcome of one append (= one batch).
type Receipt struct {
	BatchID    int
	PointCount int
	// Synced reports whether this batch was fsynced (always false when disabled or FsyncNone).
	Synced bool
	// FileRanges covers every day file touched by the batch (a batch crossing midnight spans two).
	FileRanges []FileRange
}

// Truncation reports the bytes released by one safe-point advance.
type Truncation struct {
	ReleasedBytes  int64
	RemainingBytes int64
	FilesTruncated int
}

type batchRecord struct {
	batchID   int
	start     int64
	end       int64
	completed bool
}

type appendedFile struct {
	state *fileState
	start int64
}

type fileState struct {
	dateNumber uint32
	path       string
	file       *os.File
	bytes      int64
	records    []batchRecord
}

// Log is one database's WAL. It is not safe for concurrent use; the engine serializes appends.
type Log struct {
	options     Options
	files       map[uint32]*fileState
	nextBatchID int
	lastFsyncMs int64
	// poisoned is set when a failed append could not be rolled back; later appends are refused so the
	// file is never extended after a partial line.
	poisoned error
}

// Open creates the WAL handle. When the day directory already holds content it is registered as the
// adopted batch (id 0) so the safe point can release it after replay.
func Open(options Options) (*Log, error) {
	if options.DataDir == "" {
		return nil, rtdberrors.New(rtdberrors.CodeIO, "wal: data directory must not be empty")
	}
	log := &Log{options: options, files: map[uint32]*fileState{}, nextBatchID: AdoptedBatchID + 1}
	if !options.Disabled && !options.DoNotAdoptExisting {
		if err := log.adoptExisting(); err != nil {
			return nil, err
		}
	}
	return log, nil
}

// Append writes one batch and returns its receipt. Points are grouped by local day; every touched file
// is fsynced once when the fsync policy is enabled. A write or fsync failure rolls every file touched
// by the batch back to its pre-append length (removing the batch records) so a retry cannot glue a
// new line onto a partial one; when that rollback itself fails the log is poisoned and refuses further
// appends until reopened.
func (l *Log) Append(points []Point) (Receipt, error) {
	if l.poisoned != nil {
		return Receipt{}, l.poisoned
	}
	receipt := Receipt{BatchID: l.nextBatchID, PointCount: len(points)}
	l.nextBatchID++
	if l.options.Disabled || len(points) == 0 {
		return receipt, nil
	}

	// Encode every line before touching a file so a value error cannot leave a half-written batch.
	// Lines are grouped per day and joined into one buffer, so each touched file takes a single write
	// instead of one write per point.
	order := make([]uint32, 0, 2)
	counts := make(map[uint32]int, 2)
	for _, point := range points {
		dateNumber := format.DateNumberFromTimestamp(point.Timestamp)
		if counts[dateNumber] == 0 {
			order = append(order, dateNumber)
		}
		counts[dateNumber]++
	}
	payloads := make(map[uint32][]byte, len(order))
	for _, dateNumber := range order {
		// 64 bytes covers a short metric name plus timestamp, value and framing; longer names grow once.
		payloads[dateNumber] = make([]byte, 0, counts[dateNumber]*64)
	}
	for index, point := range points {
		dateNumber := format.DateNumberFromTimestamp(point.Timestamp)
		encoded, err := appendLine(payloads[dateNumber], point)
		if err != nil {
			return Receipt{}, rtdberrors.Wrap(rtdberrors.CodeInvalidPoint, err, "wal: point %d", index)
		}
		payloads[dateNumber] = encoded
	}

	touched := make([]*fileState, 0, len(order))
	appended := make([]appendedFile, 0, len(order))
	rollback := func() error {
		var firstErr error
		for index := len(appended) - 1; index >= 0; index-- {
			entry := appended[index]
			if err := rollbackTruncate(entry.state.path, entry.start); err != nil {
				if firstErr == nil {
					firstErr = rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: roll back %s to %d bytes", entry.state.path, entry.start)
				}
				continue
			}
			entry.state.bytes = entry.start
			kept := entry.state.records[:0]
			for _, record := range entry.state.records {
				if record.batchID != receipt.BatchID {
					kept = append(kept, record)
				}
			}
			entry.state.records = kept
		}
		return firstErr
	}
	fail := func(cause error) error {
		if rollbackErr := rollback(); rollbackErr != nil {
			l.poisoned = rtdberrors.Wrap(rtdberrors.CodeIO, rollbackErr, "wal: rollback failed after append failure; further writes are refused until reopen")
			return l.poisoned
		}
		return cause
	}

	for _, dateNumber := range order {
		state, err := l.requireFileState(dateNumber)
		if err != nil {
			return Receipt{}, fail(err)
		}
		start := state.bytes
		payload := payloads[dateNumber]
		appended = append(appended, appendedFile{state: state, start: start})
		if err := writeAllFunc(state.file, payload); err != nil {
			return Receipt{}, fail(rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: append %s", state.path))
		}
		state.bytes += int64(len(payload))
		state.records = append(state.records, batchRecord{batchID: receipt.BatchID, start: start, end: state.bytes})
		receipt.FileRanges = append(receipt.FileRanges, FileRange{DateNumber: dateNumber, StartOffset: start, EndOffset: state.bytes})
		touched = append(touched, state)
	}

	if !l.options.FsyncNone {
		for _, state := range touched {
			if err := syncFileFunc(state.file); err != nil {
				return Receipt{}, fail(rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: fsync %s", state.path))
			}
		}
		receipt.Synced = true
		l.lastFsyncMs = time.Now().UnixMilli()
	}
	return receipt, nil
}

// CompleteBatch marks every range of a batch as flushed into segments. Unknown ids are ignored.
func (l *Log) CompleteBatch(batchID int) int {
	marked := 0
	for _, state := range l.files {
		for index := range state.records {
			if state.records[index].batchID != batchID || state.records[index].completed {
				continue
			}
			state.records[index].completed = true
			marked++
		}
	}
	return marked
}

// CommitSafePoint releases the prefix of every day file up to the start of its earliest incomplete
// batch; a file with no incomplete batch is cleared entirely.
func (l *Log) CommitSafePoint() (Truncation, error) {
	result := Truncation{}
	for _, state := range l.files {
		target := int64(0)
		for _, record := range state.records {
			if !record.completed {
				target = record.start
				break
			}
		}
		released, err := l.truncateFileTo(state, target)
		if err != nil {
			return result, err
		}
		if released > 0 {
			result.FilesTruncated++
		}
		result.ReleasedBytes += released
		result.RemainingBytes += state.bytes
	}
	return result, nil
}

// OutstandingBatchIDs lists incomplete batch ids in ascending order.
func (l *Log) OutstandingBatchIDs() []int {
	seen := map[int]struct{}{}
	for _, state := range l.files {
		for _, record := range state.records {
			if !record.completed {
				seen[record.batchID] = struct{}{}
			}
		}
	}
	ids := make([]int, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	for left := 0; left < len(ids); left++ {
		for right := left + 1; right < len(ids); right++ {
			if ids[right] < ids[left] {
				ids[left], ids[right] = ids[right], ids[left]
			}
		}
	}
	return ids
}

// PendingBytes is the retained WAL size over all day files.
func (l *Log) PendingBytes() int64 {
	var total int64
	for _, state := range l.files {
		total += state.bytes
	}
	return total
}

// OpenFileCount is the number of day files with an open handle.
func (l *Log) OpenFileCount() int { return len(l.files) }

// IssuedBatchCount is the number of batches issued so far (including the adopted batch).
func (l *Log) IssuedBatchCount() int { return l.nextBatchID }

// LastFsyncMs is the epoch ms of the last group fsync (0 when the policy is none).
func (l *Log) LastFsyncMs() int64 { return l.lastFsyncMs }

// Close fsyncs and closes every open day file. It is idempotent.
func (l *Log) Close() error {
	var firstErr error
	for dateNumber, state := range l.files {
		if !l.options.FsyncNone {
			if err := state.file.Sync(); err != nil && firstErr == nil {
				firstErr = rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: fsync %s", state.path)
			}
		}
		if err := state.file.Close(); err != nil && firstErr == nil {
			firstErr = rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: close %s", state.path)
		}
		delete(l.files, dateNumber)
	}
	return firstErr
}

// ReleaseDay fsyncs, closes and forgets one day's WAL file so the retention sweep can delete the day
// directory while the engine keeps running. Committed data stays durable: the day file is empty once
// its batches completed, and a later append to the same day simply recreates the file.
func (l *Log) ReleaseDay(dateNumber uint32) error {
	state, ok := l.files[dateNumber]
	if !ok {
		return nil
	}
	delete(l.files, dateNumber)
	if l.options.Disabled {
		return nil
	}
	if !l.options.FsyncNone {
		if err := state.file.Sync(); err != nil {
			return rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: fsync %s", state.path)
		}
	}
	if err := state.file.Close(); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: close %s", state.path)
	}
	return nil
}

// Indirections over the OS primitives so failure-injection tests can exercise rollback paths without
// changing the public API.
var (
	writeAllFunc     = writeAll
	syncFileFunc     = func(file *os.File) error { return file.Sync() }
	rollbackTruncate = os.Truncate
)

// writeAll writes payload to file completely. os.File.Write reports a short count only together with
// an error, but looping keeps the helper correct on every platform.
func writeAll(file *os.File, payload []byte) error {
	for written := 0; written < len(payload); {
		count, err := file.Write(payload[written:])
		if err != nil {
			return err
		}
		written += count
	}
	return nil
}

func (l *Log) requireFileState(dateNumber uint32) (*fileState, error) {
	if state, ok := l.files[dateNumber]; ok {
		return state, nil
	}
	dayDirectory := filepath.Join(l.options.DataDir, l.options.Database, fmt.Sprintf("%08d", dateNumber))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: create day directory %s", dayDirectory)
	}
	path := filepath.Join(dayDirectory, fmt.Sprintf("%08d.wal", dateNumber))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: open %s", path)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: stat %s", path)
	}
	state := &fileState{dateNumber: dateNumber, path: path, file: file, bytes: info.Size()}
	l.files[dateNumber] = state
	return state, nil
}

// adoptExisting registers the content of every non-empty day file as the adopted batch.
func (l *Log) adoptExisting() error {
	databaseDirectory := filepath.Join(l.options.DataDir, l.options.Database)
	entries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: list %s", databaseDirectory)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !isDayDirectoryName(entry.Name()) {
			continue
		}
		dateNumber := parseDateNumber(entry.Name())
		path := filepath.Join(databaseDirectory, entry.Name(), fmt.Sprintf("%08d.wal", dateNumber))
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: stat %s", path)
		}
		if info.Size() == 0 {
			continue
		}
		state, err := l.requireFileState(dateNumber)
		if err != nil {
			return err
		}
		state.records = append(state.records, batchRecord{batchID: AdoptedBatchID, start: 0, end: state.bytes})
	}
	return nil
}

// truncateFileTo cuts a day file down to target bytes. Clearing uses path truncation (an append handle
// stays valid); keeping a prefix uses an atomic rewrite and reopens the handle, so a power loss during
// truncation cannot corrupt the retained region.
func (l *Log) truncateFileTo(state *fileState, target int64) (int64, error) {
	if target == state.bytes {
		return 0, nil
	}
	before := state.bytes
	if target == 0 {
		if err := os.Truncate(state.path, 0); err != nil {
			return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: clear %s", state.path)
		}
		state.bytes = 0
		state.records = nil
		return before, nil
	}

	content, err := os.ReadFile(state.path)
	if err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: read %s", state.path)
	}
	if int64(len(content)) < target {
		return 0, rtdberrors.New(rtdberrors.CodeIO, "wal: %s shrank below the safe point (%d < %d bytes)", state.path, len(content), target)
	}
	if err := state.file.Close(); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: close %s", state.path)
	}
	if err := atomicfile.Write(state.path, content[target:], 0o644); err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: rewrite %s", state.path)
	}
	reopened, err := os.OpenFile(state.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, rtdberrors.Wrap(rtdberrors.CodeIO, err, "wal: reopen %s", state.path)
	}
	state.file = reopened
	retained := state.records[:0]
	for _, record := range state.records {
		if record.start < target {
			continue
		}
		retained = append(retained, batchRecord{
			batchID:   record.batchID,
			start:     record.start - target,
			end:       record.end - target,
			completed: record.completed,
		})
	}
	state.records = retained
	state.bytes = before - target
	return target, nil
}

func isDayDirectoryName(name string) bool {
	if len(name) != 8 {
		return false
	}
	for _, character := range name {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func parseDateNumber(name string) uint32 {
	var value uint32
	for _, character := range name {
		value = value*10 + uint32(character-'0')
	}
	return value
}
