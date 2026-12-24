// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"errors"
	"os"
	"testing"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// TestAppendWriteFailureRollsBackPartialLine exercises a short write followed by ENOSPC: the file must
// be truncated back to its pre-append length so a later append cannot glue a record onto a fragment.
func TestAppendWriteFailureRollsBackPartialLine(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	originalWrite := writeAllFunc
	defer func() { writeAllFunc = originalWrite }()
	calls := 0
	writeAllFunc = func(file *os.File, payload []byte) error {
		calls++
		if calls == 1 {
			if _, writeErr := file.Write(payload[:10]); writeErr != nil {
				return writeErr
			}
			return errors.New("no space left on device")
		}
		return originalWrite(file, payload)
	}

	if _, err := log.Append([]Point{{MetricName: "wal.failed", Timestamp: baseTimestamp, Value: 1.5}}); !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
		t.Fatalf("append error = %v, want E_IO", err)
	}
	if log.poisoned != nil {
		t.Fatalf("log must not be poisoned when rollback succeeds: %v", log.poisoned)
	}
	if log.PendingBytes() != 0 {
		t.Fatalf("pending bytes after failed append = %d, want 0", log.PendingBytes())
	}
	if ids := log.OutstandingBatchIDs(); len(ids) != 0 {
		t.Fatalf("outstanding batches after failed append = %v, want none", ids)
	}
	for _, state := range log.files {
		info, statErr := os.Stat(state.path)
		if statErr != nil {
			t.Fatalf("stat %s: %v", state.path, statErr)
		}
		if info.Size() != 0 {
			t.Fatalf("%s size after rollback = %d, want 0", state.path, info.Size())
		}
		report, readErr := ReadFile(state.path, state.dateNumber)
		if readErr != nil {
			t.Fatalf("read after rollback: %v", readErr)
		}
		if len(report.Entries) != 0 || report.DiscardedTailBytes != 0 {
			t.Fatalf("rolled-back WAL is not empty: %+v", report)
		}
	}

	receipt, err := log.Append([]Point{{MetricName: "wal.next", Timestamp: baseTimestamp, Value: 2.5}})
	if err != nil {
		t.Fatalf("append after rollback: %v", err)
	}
	for _, dateNumber := range []uint32{receipt.FileRanges[0].DateNumber} {
		state := log.files[dateNumber]
		report, readErr := ReadFile(state.path, dateNumber)
		if readErr != nil {
			t.Fatalf("read after retry: %v", readErr)
		}
		if len(report.Entries) != 1 || report.Entries[0].MetricName != "wal.next" || report.DiscardedTailBytes != 0 {
			t.Fatalf("retry WAL = %+v", report)
		}
	}
}

// TestAppendFsyncFailureRollsBackAndReleasesSafePoint checks that a failed group fsync rolls the batch
// back (records included) so no permanently incomplete batch can pin the safe point.
func TestAppendFsyncFailureRollsBackAndReleasesSafePoint(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	first, err := log.Append([]Point{{MetricName: "wal.first", Timestamp: baseTimestamp, Value: 1.0}})
	if err != nil {
		t.Fatalf("first append: %v", err)
	}
	state := log.files[first.FileRanges[0].DateNumber]
	afterFirst, err := os.Stat(state.path)
	if err != nil {
		t.Fatalf("stat after first append: %v", err)
	}

	originalSync := syncFileFunc
	defer func() { syncFileFunc = originalSync }()
	syncFileFunc = func(*os.File) error { return errors.New("input/output error") }
	if _, err := log.Append([]Point{{MetricName: "wal.second", Timestamp: baseTimestamp + 1000, Value: 2.0}}); !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
		t.Fatalf("append error = %v, want E_IO", err)
	}
	syncFileFunc = originalSync

	afterSecond, err := os.Stat(state.path)
	if err != nil {
		t.Fatalf("stat after failed append: %v", err)
	}
	if afterSecond.Size() != afterFirst.Size() {
		t.Fatalf("file size after fsync rollback = %d, want %d", afterSecond.Size(), afterFirst.Size())
	}
	if ids := log.OutstandingBatchIDs(); len(ids) != 1 || ids[0] != first.BatchID {
		t.Fatalf("outstanding batches = %v, want only the first batch", ids)
	}

	third, err := log.Append([]Point{{MetricName: "wal.third", Timestamp: baseTimestamp + 2000, Value: 3.0}})
	if err != nil {
		t.Fatalf("third append: %v", err)
	}
	if marked := log.CompleteBatch(first.BatchID); marked != 1 {
		t.Fatalf("complete first marked = %d, want 1", marked)
	}
	if marked := log.CompleteBatch(third.BatchID); marked != 1 {
		t.Fatalf("complete third marked = %d, want 1", marked)
	}
	if _, err := log.CommitSafePoint(); err != nil {
		t.Fatalf("commit safe point: %v", err)
	}
	if log.PendingBytes() != 0 {
		t.Fatalf("pending bytes after safe point = %d, want 0 (failed batch must not pin it)", log.PendingBytes())
	}
}

// TestAppendAcrossMidnightFailureRollsBackAllDayFiles verifies that when the second day file fails,
// the first day file written by the same batch is rolled back too (one append = one atomic batch).
func TestAppendAcrossMidnightFailureRollsBackAllDayFiles(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	originalWrite := writeAllFunc
	defer func() { writeAllFunc = originalWrite }()
	calls := 0
	writeAllFunc = func(file *os.File, payload []byte) error {
		calls++
		if calls == 2 {
			if _, writeErr := file.Write(payload[:5]); writeErr != nil {
				return writeErr
			}
			return errors.New("no space left on device")
		}
		return originalWrite(file, payload)
	}

	points := []Point{
		{MetricName: "wal.day1", Timestamp: baseTimestamp, Value: 1.0},
		{MetricName: "wal.day2", Timestamp: baseTimestamp + 24*3600*1000, Value: 2.0},
	}
	if _, err := log.Append(points); !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
		t.Fatalf("append error = %v, want E_IO", err)
	}
	if len(log.files) != 2 {
		t.Fatalf("day files = %d, want 2", len(log.files))
	}
	for _, state := range log.files {
		info, statErr := os.Stat(state.path)
		if statErr != nil {
			t.Fatalf("stat %s: %v", state.path, statErr)
		}
		if info.Size() != 0 {
			t.Fatalf("%s size after cross-day rollback = %d, want 0", state.path, info.Size())
		}
	}
	if log.PendingBytes() != 0 || len(log.OutstandingBatchIDs()) != 0 {
		t.Fatalf("log not rolled back: pending=%d outstanding=%v", log.PendingBytes(), log.OutstandingBatchIDs())
	}
}

// TestAppendRollbackFailurePoisonsLog verifies that when the rollback itself fails the log refuses all
// further appends instead of extending a file that may end in a partial line.
func TestAppendRollbackFailurePoisonsLog(t *testing.T) {
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "wal_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = log.Close() }()

	originalWrite := writeAllFunc
	originalTruncate := rollbackTruncate
	defer func() {
		writeAllFunc = originalWrite
		rollbackTruncate = originalTruncate
	}()
	writeAllFunc = func(file *os.File, payload []byte) error {
		if _, writeErr := file.Write(payload[:7]); writeErr != nil {
			return writeErr
		}
		return errors.New("no space left on device")
	}
	rollbackTruncate = func(string, int64) error { return errors.New("read-only file system") }

	if _, err := log.Append([]Point{{MetricName: "wal.first", Timestamp: baseTimestamp, Value: 1.0}}); !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
		t.Fatalf("append error = %v, want E_IO", err)
	}
	if log.poisoned == nil {
		t.Fatal("log must be poisoned when rollback fails")
	}
	sizeBefore := int64(-1)
	for _, state := range log.files {
		info, statErr := os.Stat(state.path)
		if statErr != nil {
			t.Fatalf("stat: %v", statErr)
		}
		sizeBefore = info.Size()
	}
	writeAllFunc = originalWrite
	rollbackTruncate = originalTruncate
	if _, err := log.Append([]Point{{MetricName: "wal.second", Timestamp: baseTimestamp, Value: 2.0}}); !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
		t.Fatalf("append after poisoning error = %v, want E_IO", err)
	}
	for _, state := range log.files {
		info, statErr := os.Stat(state.path)
		if statErr != nil {
			t.Fatalf("stat after poisoned append: %v", statErr)
		}
		if info.Size() != sizeBefore {
			t.Fatalf("poisoned log wrote %d bytes, want unchanged %d", info.Size(), sizeBefore)
		}
	}
}
