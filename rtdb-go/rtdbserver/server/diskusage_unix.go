// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

//go:build !windows

package server

import "syscall"

// statFilesystem reads the filesystem counters that contain path (Unix statfs).
func statFilesystem(path string) (diskSpace, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(path, &stats); err != nil {
		return diskSpace{}, err
	}
	blockSize := uint64(stats.Bsize)
	return diskSpace{
		totalBytes:     blockSize * uint64(stats.Blocks),
		freeBytes:      blockSize * uint64(stats.Bfree),
		availableBytes: blockSize * uint64(stats.Bavail),
	}, nil
}
