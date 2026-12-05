// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"

// Public aliases so embedded callers can stay on the rtdbcore import (Detailed Design §4.3 / LIB-25).
type (
	// Value is a tagged value union.
	Value = types.Value
	// ValueType is the metric value type locked by the first write.
	ValueType = types.ValueType
	// Point is one data point.
	Point = types.Point
	// WritePoint is a point bound to a metric name.
	WritePoint = types.WritePoint
	// RangeOptions configures a range read.
	RangeOptions = types.RangeOptions
	// LastOptions configures a last-point read.
	LastOptions = types.LastOptions
	// CountOptions configures a count read.
	CountOptions = types.CountOptions
	// AggregateOptions configures a windowed aggregation.
	AggregateOptions = types.AggregateOptions
	// AtOptions configures a queryAt request.
	AtOptions = types.AtOptions
	// ReceivedWindow is a server receive-time window.
	ReceivedWindow = types.ReceivedWindow
	// Series is a range read result.
	Series = types.Series
	// AggregateWindow is one aggregation window.
	AggregateWindow = types.AggregateWindow
	// AtState describes where a queryAt result came from.
	AtState = types.AtState
	// AtPoint is one queryAt result.
	AtPoint = types.AtPoint
	// MetricSummary is one item of a metric listing.
	MetricSummary = types.MetricSummary
	// LastResult is one item of a batch last-point read.
	LastResult = types.LastResult
)

// Value type codes (LIB-25).
const (
	TypeInvalid = types.TypeInvalid
	TypeFloat64 = types.TypeFloat64
	TypeInt64   = types.TypeInt64
	TypeBool    = types.TypeBool
	TypeString  = types.TypeString
)

// Write-path and query limits (LIB-25).
const (
	MetricNameMaxBytes   = types.MetricNameMaxBytes
	StringValueMaxBytes  = types.StringValueMaxBytes
	Int64MaxSafeInteger  = types.Int64MaxSafeInteger
	MaxAggregateWindows  = types.MaxAggregateWindows
	MaxQueryAtTimestamps = types.MaxQueryAtTimestamps
	MaxQueryLastMetrics  = types.MaxQueryLastMetrics
	DefaultRangeLimit    = types.DefaultRangeLimit
)

// Float64 wraps an f64 value.
func Float64(value float64) Value { return types.Float64(value) }

// Int64 wraps an i64 value.
func Int64(value int64) Value { return types.Int64(value) }

// Bool wraps a boolean value.
func Bool(value bool) Value { return types.Bool(value) }

// Text wraps a string value.
func Text(value string) Value { return types.Text(value) }
