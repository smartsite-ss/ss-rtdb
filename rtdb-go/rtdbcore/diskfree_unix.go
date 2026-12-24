// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

//go:build !windows

package rtdbcore

import "syscall"

// availableDiskBytes returns the unprivileged available bytes of the filesystem that contains path.
func availableDiskBytes(path string) (uint64, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(path, &stats); err != nil {
		return 0, err
	}
	return uint64(stats.Bsize) * uint64(stats.Bavail), nil
}
