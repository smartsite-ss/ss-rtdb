// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

//go:build !windows

package server

import "syscall"

// sampleProcessCPU reads the cumulative process user/kernel CPU time (POSIX getrusage).
func sampleProcessCPU() (int64, int64, bool) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, 0, false
	}
	user := int64(usage.Utime.Sec)*1_000_000 + int64(usage.Utime.Usec)
	system := int64(usage.Stime.Sec)*1_000_000 + int64(usage.Stime.Usec)
	return user, system, true
}
