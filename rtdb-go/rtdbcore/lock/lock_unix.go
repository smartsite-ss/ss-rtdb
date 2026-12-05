// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

//go:build !windows

package lock

import "syscall"

// isProcessAlive mirrors the reference rule: `kill(pid, 0)` succeeding or returning EPERM (the process
// exists but this process may not signal it) counts as alive; any other result counts as dead.
func isProcessAlive(processID int) bool {
	if processID <= 0 {
		return false
	}
	err := syscall.Kill(processID, 0)
	return err == nil || err == syscall.EPERM
}
