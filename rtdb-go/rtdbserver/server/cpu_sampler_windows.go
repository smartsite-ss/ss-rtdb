// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

//go:build windows

package server

import (
	"syscall"
	"unsafe"
)

var (
	kernel32CPU           = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentProcess = kernel32CPU.NewProc("GetCurrentProcess")
	procGetProcessTimes   = kernel32CPU.NewProc("GetProcessTimes")
)

// fileTime mirrors the Win32 FILETIME structure (100-nanosecond intervals since 1601-01-01).
type fileTime struct {
	low  uint32
	high uint32
}

// microseconds converts a FILETIME value to microseconds.
func (t fileTime) microseconds() int64 {
	return int64((uint64(t.high)<<32 | uint64(t.low)) / 10)
}

// sampleProcessCPU reads the cumulative process user/kernel CPU time (Win32 GetProcessTimes).
func sampleProcessCPU() (int64, int64, bool) {
	handle, _, _ := procGetCurrentProcess.Call()
	var creation, exit, kernel, user fileTime
	result, _, _ := procGetProcessTimes.Call(
		handle,
		uintptr(unsafe.Pointer(&creation)),
		uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if result == 0 {
		return 0, 0, false
	}
	return user.microseconds(), kernel.microseconds(), true
}
