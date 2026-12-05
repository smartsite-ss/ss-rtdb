// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package lock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

func TestAcquireAndRelease(t *testing.T) {
	dataDir := t.TempDir()
	handle, err := New(dataDir)
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	acquisition, err := handle.Acquire()
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if acquisition.ReclaimedStale {
		t.Error("a fresh data root must not report a reclaimed stale lock")
	}
	if acquisition.Owner.ProcessID != os.Getpid() {
		t.Errorf("owner pid = %d, want %d", acquisition.Owner.ProcessID, os.Getpid())
	}
	if !handle.IsHeld() {
		t.Error("IsHeld must be true after acquire")
	}
	if _, err := os.Stat(filepath.Join(dataDir, FileName)); err != nil {
		t.Fatalf("lock file missing: %v", err)
	}
	owner, ok, err := handle.ReadOwner()
	if err != nil || !ok {
		t.Fatalf("read owner: ok=%t err=%v", ok, err)
	}
	if owner.ProcessID != acquisition.Owner.ProcessID || owner.AcquiredAt != acquisition.Owner.AcquiredAt {
		t.Errorf("owner = %+v, want %+v", owner, acquisition.Owner)
	}
	if err := handle.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if handle.IsHeld() {
		t.Error("IsHeld must be false after release")
	}
	if err := handle.Release(); err != nil {
		t.Errorf("release must be idempotent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, FileName)); !os.IsNotExist(err) {
		t.Error("release must delete the lock file")
	}
}

func TestAcquireTwiceOnSameInstanceFails(t *testing.T) {
	handle, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	if _, err := handle.Acquire(); err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _ = handle.Release() }()
	if _, err := handle.Acquire(); !rtdberrors.IsCode(err, rtdberrors.CodeInternal) {
		t.Fatalf("second acquire = %v, want E_INTERNAL", err)
	}
}

func TestSecondInstanceInSameProcessIsRejected(t *testing.T) {
	dataDir := t.TempDir()
	first, err := New(dataDir)
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	if _, err := first.Acquire(); err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer func() { _ = first.Release() }()

	second, err := New(dataDir)
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	if _, err := second.Acquire(); !rtdberrors.IsCode(err, rtdberrors.CodeDatabaseLocked) {
		t.Fatalf("second instance = %v, want E_DB_LOCKED", err)
	}
}

func TestLiveOwnerFromAnotherProcessIdIsRejected(t *testing.T) {
	dataDir := t.TempDir()
	document, err := json.Marshal(Owner{ProcessID: os.Getpid(), AcquiredAt: 1796428800000})
	if err != nil {
		t.Fatalf("marshal lock owner: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, FileName), append(document, '\n'), 0o644); err != nil {
		t.Fatalf("write lock file: %v", err)
	}
	handle, err := New(dataDir)
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	if _, err := handle.Acquire(); !rtdberrors.IsCode(err, rtdberrors.CodeDatabaseLocked) {
		t.Fatalf("acquire = %v, want E_DB_LOCKED for the live owner", err)
	}
}

func TestStaleLockIsReclaimedOnce(t *testing.T) {
	dataDir := t.TempDir()
	// A pid that cannot be alive: far above the platform pid range on both Windows and Linux.
	document, err := json.Marshal(Owner{ProcessID: 4_000_000, AcquiredAt: 1796428800000})
	if err != nil {
		t.Fatalf("marshal lock owner: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, FileName), append(document, '\n'), 0o644); err != nil {
		t.Fatalf("write lock file: %v", err)
	}
	handle, err := New(dataDir)
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	acquisition, err := handle.Acquire()
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer func() { _ = handle.Release() }()
	if !acquisition.ReclaimedStale {
		t.Error("a dead owner must be reported as a reclaimed stale lock")
	}
	if acquisition.Owner.ProcessID != os.Getpid() {
		t.Errorf("owner pid = %d, want %d", acquisition.Owner.ProcessID, os.Getpid())
	}
}

func TestUnparsableLockIsTreatedAsStale(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, FileName), []byte("not json\n"), 0o644); err != nil {
		t.Fatalf("write lock file: %v", err)
	}
	handle, err := New(dataDir)
	if err != nil {
		t.Fatalf("new lock: %v", err)
	}
	acquisition, err := handle.Acquire()
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer func() { _ = handle.Release() }()
	if !acquisition.ReclaimedStale {
		t.Error("unparsable content must be reclaimed as stale")
	}
}

func TestSpecFixtureLockDocument(t *testing.T) {
	_, ok, err := ReadOwnerFile(filepath.Join("..", "..", "..", "spec", "fixtures", "files", "lock.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	// The fixture wraps the document: {"fileName":"lock","document":{...}}.
	if ok {
		t.Fatal("the fixture wrapper is not a lock document and must not parse as one")
	}
	var wrapper struct {
		Document Owner `json:"document"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "files", "lock.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if wrapper.Document.ProcessID != 4242 || wrapper.Document.AcquiredAt != 1796428800000 {
		t.Errorf("fixture document = %+v", wrapper.Document)
	}
}
