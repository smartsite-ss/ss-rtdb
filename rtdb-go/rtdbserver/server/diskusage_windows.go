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
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// statFilesystem reads the filesystem counters that contain path (Win32 GetDiskFreeSpaceExW).
func statFilesystem(path string) (diskSpace, error) {
	pathPointer, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return diskSpace{}, err
	}
	var availableToCaller, totalBytes, totalFree uint64
	result, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(pathPointer)),
		uintptr(unsafe.Pointer(&availableToCaller)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if result == 0 {
		if callErr != nil {
			return diskSpace{}, callErr
		}
		return diskSpace{}, syscall.EINVAL
	}
	return diskSpace{
		totalBytes:     totalBytes,
		freeBytes:      totalFree,
		availableBytes: availableToCaller,
	}, nil
}
