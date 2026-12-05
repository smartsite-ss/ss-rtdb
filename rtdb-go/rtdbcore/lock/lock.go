// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package lock implements the data root exclusive lock: one process may open a data root at a time
// (spec/format/files-v1.md §3). Acquisition is `O_CREAT|O_EXCL` + write + fsync, a live owner yields
// E_DB_LOCKED, and a dead owner's lock is reclaimed once.
package lock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// FileName is the lock file name under the data root.
const FileName = "lock"

// Owner is the lock file content.
type Owner struct {
	ProcessID  int   `json:"processId"`
	AcquiredAt int64 `json:"acquiredAt"`
}

// Acquisition reports the owner written by this instance and whether a stale lock was reclaimed.
type Acquisition struct {
	Owner          Owner
	ReclaimedStale bool
}

// Lock is one data root lock handle. Acquisition state is per instance; mutual exclusion inside the
// same process is tracked in heldPaths.
type Lock struct {
	dataDir  string
	filePath string
	held     bool
}

var (
	heldPathsMutex sync.Mutex
	heldPaths      = map[string]struct{}{}
)

// New builds a lock handle for a data root. The path is made absolute so the in-process exclusion set
// compares equivalent spellings of the same directory.
func New(dataDir string) (*Lock, error) {
	if dataDir == "" {
		return nil, rtdberrors.New(rtdberrors.CodeIO, "data root must not be empty")
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "resolve data root %s", dataDir)
	}
	return &Lock{dataDir: absolute, filePath: filepath.Join(absolute, FileName)}, nil
}

// DataDir returns the absolute data root.
func (l *Lock) DataDir() string { return l.dataDir }

// FilePath returns the absolute lock file path.
func (l *Lock) FilePath() string { return l.filePath }

// IsHeld reports whether this instance currently holds the lock.
func (l *Lock) IsHeld() bool { return l.held }

// Acquire claims the data root. A stale lock (owner process gone or content unparsable) is removed and
// retried once; a live owner yields E_DB_LOCKED. Acquiring twice on the same instance yields E_INTERNAL.
func (l *Lock) Acquire() (Acquisition, error) {
	if l.held {
		return Acquisition{}, rtdberrors.New(rtdberrors.CodeInternal, "this instance already holds the data root lock: %s", l.filePath)
	}
	heldPathsMutex.Lock()
	_, busy := heldPaths[l.filePath]
	heldPathsMutex.Unlock()
	if busy {
		return Acquisition{}, rtdberrors.New(rtdberrors.CodeDatabaseLocked, "data root already opened by another instance in this process: %s", l.dataDir)
	}

	reclaimedStale := false
	for attempt := 0; attempt < 2; attempt++ {
		owner := Owner{ProcessID: os.Getpid(), AcquiredAt: time.Now().UnixMilli()}
		file, err := os.OpenFile(l.filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			if writeErr := writeOwner(file, owner); writeErr != nil {
				_ = file.Close()
				_ = os.Remove(l.filePath)
				return Acquisition{}, writeErr
			}
			if closeErr := file.Close(); closeErr != nil {
				_ = os.Remove(l.filePath)
				return Acquisition{}, rtdberrors.Wrap(rtdberrors.CodeIO, closeErr, "close the data root lock file %s", l.filePath)
			}
			heldPathsMutex.Lock()
			heldPaths[l.filePath] = struct{}{}
			heldPathsMutex.Unlock()
			l.held = true
			return Acquisition{Owner: owner, ReclaimedStale: reclaimedStale}, nil
		}
		if !os.IsExist(err) {
			return Acquisition{}, rtdberrors.Wrap(rtdberrors.CodeIO, err, "create the data root lock file %s", l.filePath)
		}

		existing, parsed, readErr := l.ReadOwner()
		if readErr != nil {
			return Acquisition{}, readErr
		}
		if parsed && isProcessAlive(existing.ProcessID) {
			return Acquisition{}, rtdberrors.New(rtdberrors.CodeDatabaseLocked,
				"data root already opened by process %d (acquiredAt=%d): %s",
				existing.ProcessID, existing.AcquiredAt, l.dataDir)
		}
		if removeErr := os.Remove(l.filePath); removeErr != nil && !os.IsNotExist(removeErr) {
			return Acquisition{}, rtdberrors.Wrap(rtdberrors.CodeIO, removeErr, "remove the stale data root lock %s", l.filePath)
		}
		reclaimedStale = true
	}
	return Acquisition{}, rtdberrors.New(rtdberrors.CodeDatabaseLocked,
		"data root lock contention failed (still occupied after retry): %s", l.dataDir)
}

// Release deletes the lock file when this instance holds it. It is idempotent; releasing an unheld
// lock is a no-op.
func (l *Lock) Release() error {
	if !l.held {
		return nil
	}
	heldPathsMutex.Lock()
	delete(heldPaths, l.filePath)
	heldPathsMutex.Unlock()
	l.held = false
	if err := os.Remove(l.filePath); err != nil && !os.IsNotExist(err) {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "delete the data root lock file %s", l.filePath)
	}
	return nil
}

// ReadOwner reads the current lock owner. It returns ok=false when the file is missing or its content
// is unparsable (= a stale lock the caller may reclaim).
func (l *Lock) ReadOwner() (Owner, bool, error) {
	return ReadOwnerFile(l.filePath)
}

// ReadOwnerFile parses a lock document at an arbitrary path (used by diagnostics and by the fixture
// tests). Unparsable content reports ok=false rather than an error.
func ReadOwnerFile(path string) (Owner, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Owner{}, false, nil
		}
		return Owner{}, false, rtdberrors.Wrap(rtdberrors.CodeIO, err, "read the data root lock file %s", path)
	}
	var owner Owner
	if unmarshalErr := json.Unmarshal(raw, &owner); unmarshalErr != nil {
		return Owner{}, false, nil
	}
	if owner.ProcessID <= 0 || owner.AcquiredAt == 0 {
		return Owner{}, false, nil
	}
	return owner, true, nil
}

func writeOwner(file *os.File, owner Owner) error {
	encoded, err := json.Marshal(owner)
	if err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeInternal, err, "encode the lock owner")
	}
	line := append(encoded, '\n')
	if _, err := file.Write(line); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "write the data root lock file")
	}
	if err := file.Sync(); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "fsync the data root lock file")
	}
	return nil
}
