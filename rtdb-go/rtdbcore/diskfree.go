// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// assertFreeDiskSpace enforces the disk low-watermark write guard (MinFreeBytes). It returns E_IO
// while the unprivileged available space of the data-root filesystem is below the threshold. An
// unmeasurable filesystem fails open so writes are never blocked by a statfs limitation.
func (e *Engine) assertFreeDiskSpace() error {
	if e.options.MinFreeBytes <= 0 {
		return nil
	}
	availableBytes, err := availableDiskBytes(e.dataDir)
	if err != nil {
		return nil
	}
	if availableBytes < uint64(e.options.MinFreeBytes) {
		return rtdberrors.New(rtdberrors.CodeIO,
			"engine: insufficient free disk space at %s: %d bytes available is below write.minFreeBytes (%d)",
			e.dataDir, availableBytes, e.options.MinFreeBytes)
	}
	return nil
}
