// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

import (
	"fmt"
	"time"
)

// DateNumberFromTimestamp converts a ms-epoch timestamp to the `yyyyMMdd` number of the **server local
// timezone**, the day-bucketing rule shared by day directories, WAL files and segment names.
func DateNumberFromTimestamp(timestampMs int64) uint32 {
	local := time.UnixMilli(timestampMs).Local()
	year, month, day := local.Date()
	return uint32(year)*10000 + uint32(month)*100 + uint32(day)
}

// TimestampFromDateNumber returns the local-time instant of 00:00:00 on the given `yyyyMMdd` date.
func TimestampFromDateNumber(dateNumber uint32) (int64, error) {
	parsed, err := time.ParseInLocation("20060102", formatDateNumber(dateNumber), time.Local)
	if err != nil {
		return 0, fmt.Errorf("format: invalid date number %d: %w", dateNumber, err)
	}
	return parsed.UnixMilli(), nil
}

// NextDayTimestampFromDateNumber returns the local-time instant right after the given date.
func NextDayTimestampFromDateNumber(dateNumber uint32) (int64, error) {
	parsed, err := time.ParseInLocation("20060102", formatDateNumber(dateNumber), time.Local)
	if err != nil {
		return 0, fmt.Errorf("format: invalid date number %d: %w", dateNumber, err)
	}
	return parsed.AddDate(0, 0, 1).UnixMilli(), nil
}

func formatDateNumber(dateNumber uint32) string {
	return fmt.Sprintf("%08d", dateNumber)
}

// FormatDayMetricsFileName returns the day metric inventory sidecar name `yyyyMMdd.metrics`.
func FormatDayMetricsFileName(dateNumber uint32) string {
	return formatDateNumber(dateNumber) + DayMetricsExtension
}

// FormatBackfillSegmentFileName returns the reserved backfill segment name `yyyyMMdd.bfill.seg`.
func FormatBackfillSegmentFileName(dateNumber uint32) string {
	return fmt.Sprintf("%08d.%s.seg", dateNumber, BackfillMarker)
}
