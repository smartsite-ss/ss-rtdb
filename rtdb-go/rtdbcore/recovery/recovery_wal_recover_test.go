// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package recovery

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

func TestRecoverWalOptionSalvagesEmbeddedRecords(t *testing.T) {
	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, "demo", "20261205")
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	walPath := filepath.Join(dayDirectory, "20261205.wal")
	content := "{\"m\":\"a\",\"t\":1,\"v\":1}\nnot-json{\"m\":\"b\",\"t\":2,\"v\":2}garbage\n"
	if err := os.WriteFile(walPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}

	// Default recovery stays strict.
	if _, err := Recover(Options{DataDir: dataDir, Databases: []string{"demo"}}); !rtdberrors.IsCode(err, rtdberrors.CodeCorruptSegment) {
		t.Fatalf("strict Recover error = %v, want E_CORRUPT_SEGMENT", err)
	}

	report, err := Recover(Options{DataDir: dataDir, Databases: []string{"demo"}, RecoverWal: true})
	if err != nil {
		t.Fatalf("Recover with RecoverWal: %v", err)
	}
	if report.ReplayedEntryCount != 2 || report.RecoveredWalEntryCount != 1 {
		t.Fatalf("replayed=%d recovered=%d", report.ReplayedEntryCount, report.RecoveredWalEntryCount)
	}
	if report.DiscardedCorruptWalBytes != int64(len("not-json")+len("garbage")) {
		t.Fatalf("discarded corrupt bytes = %d", report.DiscardedCorruptWalBytes)
	}
	if len(report.Databases) != 1 || len(report.Databases[0].WalFiles) != 1 {
		t.Fatalf("database report: %+v %+v", report.Databases, report.Databases[0].WalFiles)
	}
	walFile := report.Databases[0].WalFiles[0]
	if walFile.RecoveredEntryCount != 1 || walFile.DiscardedCorruptBytes != int64(len("not-json")+len("garbage")) {
		t.Fatalf("wal report: %+v", walFile)
	}
	if len(report.Databases[0].ReplayedEntries) != 2 || report.Databases[0].ReplayedEntries[1].MetricName != "b" {
		t.Fatalf("replayed entries: %+v", report.Databases[0].ReplayedEntries)
	}

	// The rewritten file is clean, so a normal strict recovery now succeeds.
	second, err := Recover(Options{DataDir: dataDir, Databases: []string{"demo"}})
	if err != nil {
		t.Fatalf("strict Recover after salvage: %v", err)
	}
	if second.ReplayedEntryCount != 2 || second.RecoveredWalEntryCount != 0 || second.DiscardedCorruptWalBytes != 0 {
		t.Fatalf("second recovery: %+v", second)
	}
	rewritten, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatalf("read rewritten wal: %v", err)
	}
	if string(rewritten) != "{\"m\":\"a\",\"t\":1,\"v\":1}\n{\"m\":\"b\",\"t\":2,\"v\":2}\n" {
		t.Fatalf("rewritten wal = %q", fmt.Sprintf("%s", rewritten))
	}
}
