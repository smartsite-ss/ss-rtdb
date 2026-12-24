// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

func writeWALFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "20261205.wal")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	return path
}

func TestRecoverFileSalvagesEmbeddedRecords(t *testing.T) {
	valid := "{\"m\":\"a\",\"t\":1,\"v\":1}\n"
	glued := "{\"m\":\"b\",\"t\":2,\"v\":2}{\"m\":\"c\",\"t\":3,\"v\":\"9007199254740993\",\"vt\":2,\"q\":7}\n"
	garbagePrefix := "garbage"
	garbageSuffix := "trailing"
	wrapped := garbagePrefix + "{\"m\":\"d\",\"t\":4,\"v\":true}" + garbageSuffix + "\n"
	orphan := "not json\n"
	tail := "{\"m\":\"tail\",\"t\":5"
	path := writeWALFile(t, valid+glued+wrapped+orphan+tail)

	if _, err := ReadFile(path, 20261205); !rtdberrors.IsCode(err, rtdberrors.CodeCorruptSegment) {
		t.Fatalf("strict ReadFile error = %v, want E_CORRUPT_SEGMENT", err)
	}

	report, err := RecoverFile(path, 20261205)
	if err != nil {
		t.Fatalf("RecoverFile: %v", err)
	}
	if len(report.Entries) != 4 {
		t.Fatalf("entries = %d, want 4 (%+v)", len(report.Entries), report.Entries)
	}
	if report.RecoveredEntries != 3 {
		t.Fatalf("recovered entries = %d, want 3", report.RecoveredEntries)
	}
	if report.DiscardedCorruptBytes != int64(len(garbagePrefix)+len(garbageSuffix)+len("not json")) {
		t.Fatalf("discarded corrupt bytes = %d", report.DiscardedCorruptBytes)
	}
	if report.DiscardedTailBytes != int64(len(tail)) {
		t.Fatalf("discarded tail bytes = %d, want %d", report.DiscardedTailBytes, len(tail))
	}
	if report.ValidBytes != int64(mustFileSize(t, path)) {
		t.Fatalf("validBytes = %d, file size = %d", report.ValidBytes, mustFileSize(t, path))
	}

	wantMetrics := []string{"a", "b", "c", "d"}
	for index, want := range wantMetrics {
		if report.Entries[index].MetricName != want {
			t.Fatalf("entry %d metric = %q, want %q", index, report.Entries[index].MetricName, want)
		}
	}
	i64Entry := report.Entries[2]
	if i64Entry.Value != int64(9007199254740993) || i64Entry.Quality != 7 {
		t.Fatalf("i64 entry lost fields: %+v", i64Entry)
	}

	// After salvage the strict reader accepts the rewritten file and the tail is truncated by RepairTail.
	if _, err := ReadFile(path, 20261205); err != nil {
		t.Fatalf("strict ReadFile after salvage: %v", err)
	}
	if _, err := RepairTail(path, report.ValidBytes); err != nil {
		t.Fatalf("RepairTail: %v", err)
	}
	stripped, err := ReadFile(path, 20261205)
	if err != nil {
		t.Fatalf("strict ReadFile after tail truncation: %v", err)
	}
	if stripped.DiscardedTailBytes != 0 || len(stripped.Entries) != 4 {
		t.Fatalf("after rewrite: entries=%d tail=%d", len(stripped.Entries), stripped.DiscardedTailBytes)
	}

	// Salvage is idempotent: a second pass finds nothing to modify.
	second, err := RecoverFile(path, 20261205)
	if err != nil {
		t.Fatalf("second RecoverFile: %v", err)
	}
	if second.RecoveredEntries != 0 || second.DiscardedCorruptBytes != 0 || len(second.Entries) != 4 {
		t.Fatalf("second pass: recovered=%d discarded=%d entries=%d", second.RecoveredEntries, second.DiscardedCorruptBytes, len(second.Entries))
	}
}

func TestRecoverFileLeavesCleanFileUntouched(t *testing.T) {
	content := "{\"m\":\"a\",\"t\":1,\"v\":1}\n{\"m\":\"b\",\"t\":2,\"v\":2.5}\n"
	tail := "{\"m\":\"half\""
	path := writeWALFile(t, content+tail)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	report, err := RecoverFile(path, 20261205)
	if err != nil {
		t.Fatalf("RecoverFile: %v", err)
	}
	if report.RecoveredEntries != 0 || report.DiscardedCorruptBytes != 0 || len(report.Entries) != 2 {
		t.Fatalf("clean report: %+v", report)
	}
	if report.DiscardedTailBytes != int64(len(tail)) {
		t.Fatalf("tail bytes = %d, want %d", report.DiscardedTailBytes, len(tail))
	}
	if report.ValidBytes != int64(len(content)) {
		t.Fatalf("validBytes = %d, want %d", report.ValidBytes, len(content))
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("clean file must not be rewritten")
	}
}

func TestRecoverFileMissingFile(t *testing.T) {
	report, err := RecoverFile(filepath.Join(t.TempDir(), "missing.wal"), 20261205)
	if err != nil {
		t.Fatalf("RecoverFile missing: %v", err)
	}
	if report.FileBytes != 0 || len(report.Entries) != 0 {
		t.Fatalf("missing file report: %+v", report)
	}
}

func mustFileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Size()
}
