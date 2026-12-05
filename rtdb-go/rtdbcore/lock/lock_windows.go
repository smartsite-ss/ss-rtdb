// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

//go:build windows

package lock

import "syscall"

// processQueryLimitedInformation opens a process handle with the minimum access needed to read its
// exit code (PROCESS_QUERY_LIMITED_INFORMATION).
const processQueryLimitedInformation = 0x1000

// stillActive is STILL_ACTIVE: GetExitCodeProcess reports it while the process has not terminated.
const stillActive = 259

// isProcessAlive treats "the handle opens and the exit code is STILL_ACTIVE" as alive. Access denied
// means the process exists but belongs to another user, which also counts as alive (same intent as
// EPERM on Unix).
func isProcessAlive(processID int) bool {
	if processID <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(processID))
	if err != nil {
		return err == syscall.ERROR_ACCESS_DENIED
	}
	defer func() { _ = syscall.CloseHandle(handle) }()
	var exitCode uint32
	if err := syscall.GetExitCodeProcess(handle, &exitCode); err != nil {
		return true
	}
	return exitCode == stillActive
}
