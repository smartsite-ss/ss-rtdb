// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package types

// Write-path and query limits shared with the reference implementation (Detailed Design §4.2).
const (
	// MetricNameMaxBytes is the UTF-8 byte limit of a metric name (newline and NUL are forbidden).
	MetricNameMaxBytes = 512
	// StringValueMaxBytes is the UTF-8 byte limit of a string value.
	StringValueMaxBytes = 256
	// Int64MaxSafeInteger is the write range of i64 values: 2^53 keeps SDK numbers exact.
	Int64MaxSafeInteger int64 = 1 << 53
	// MaxAggregateWindows caps the number of aggregation windows (E_INVALID_RANGE beyond it).
	MaxAggregateWindows = 100_000
	// MaxQueryAtTimestamps caps the queryAt timestamp count.
	MaxQueryAtTimestamps = 10_000
	// MaxQueryLastMetrics caps the metric count of a batch last-point read.
	MaxQueryLastMetrics = 1_000
	// DefaultRangeLimit is the default RangeOptions.Limit.
	DefaultRangeLimit = 100_000
)
