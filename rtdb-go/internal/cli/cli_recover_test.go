// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRepairRecoverWalFlag(t *testing.T) {
	dataDir := tempDataDir(t)
	seedDatabase(t, dataDir, "demo", 0)
	dayDirectory := filepath.Join(dataDir, "demo", "20260101")
	if err := os.WriteFile(filepath.Join(dayDirectory, "20260101.wal"),
		[]byte("junk{\"m\":\"a\",\"t\":1,\"v\":1}junk-junk\n"), 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}

	// Without the flag the strict reader fails with the repair hint.
	code, _, stderr := runCapture(t, nil, "repair", "demo", "--data-dir", dataDir, "--json")
	if code != 1 {
		t.Fatalf("repair without --recover-wal: code=%d stderr=%q", code, stderr)
	}

	code, stdout, stderr := runCapture(t, nil, "repair", "demo", "--recover-wal", "--data-dir", dataDir, "--json")
	if code != 0 {
		t.Fatalf("repair --recover-wal exit=%d stderr=%q", code, stderr)
	}
	var summary struct {
		RecoveredWalEntries      int   `json:"recoveredWalEntries"`
		DiscardedCorruptWalBytes int64 `json:"discardedCorruptWalBytes"`
		ReplayedEntryCount       int   `json:"replayedEntryCount"`
	}
	if err := json.Unmarshal([]byte(stdout), &summary); err != nil {
		t.Fatalf("decode repair payload: %v (%q)", err, stdout)
	}
	if summary.RecoveredWalEntries != 1 || summary.ReplayedEntryCount != 1 || summary.DiscardedCorruptWalBytes != int64(len("junk")+len("junk-junk")) {
		t.Fatalf("summary: %+v", summary)
	}

	// A second run is clean and idempotent.
	code, secondStdout, stderr := runCapture(t, nil, "repair", "demo", "--recover-wal", "--data-dir", dataDir, "--json")
	if code != 0 {
		t.Fatalf("second repair exit=%d stderr=%q", code, stderr)
	}
	if err := json.Unmarshal([]byte(secondStdout), &summary); err != nil {
		t.Fatalf("decode second repair payload: %v", err)
	}
	if summary.RecoveredWalEntries != 0 || summary.DiscardedCorruptWalBytes != 0 || summary.ReplayedEntryCount != 1 {
		t.Fatalf("second summary: %+v", summary)
	}
}
