// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package types defines the public value model of the embedded engine: value types, points,
// option structs and query result shapes (Detailed Design §4.1 / §4.2). It is a leaf package and
// must not import any other rtdbcore package; wire-format mapping (i64 as decimal text, non-finite
// floats as null) belongs to the HTTP layer, not here.
package types

import (
	"fmt"
	"math"
)

// ValueType is locked on the first write of a metric; later writes with another type yield
// E_TYPE_MISMATCH. The numeric codes are the on-disk block header values (format version 1).
type ValueType uint8

// Value type codes.
const (
	TypeInvalid ValueType = 0
	TypeFloat64 ValueType = 1
	TypeInt64   ValueType = 2
	TypeBool    ValueType = 3
	TypeString  ValueType = 4
)

// String returns the short name used in logs and error messages ("f64", "i64", "bool", "string").
func (t ValueType) String() string {
	switch t {
	case TypeFloat64:
		return "f64"
	case TypeInt64:
		return "i64"
	case TypeBool:
		return "bool"
	case TypeString:
		return "string"
	default:
		return "invalid"
	}
}

// Valid reports whether the type is one of the four storable value types.
func (t ValueType) Valid() bool {
	return t >= TypeFloat64 && t <= TypeString
}

// Value is a tagged union. The zero value is invalid and must never reach the write path; the
// constructors below are the only way to obtain a valid Value, so the tag and payload cannot
// diverge.
type Value struct {
	typ ValueType
	f64 float64
	i64 int64
	bl  bool
	str string
}

// Float64 wraps an f64 value.
func Float64(v float64) Value { return Value{typ: TypeFloat64, f64: v} }

// Int64 wraps an i64 value (callers must keep |v| <= Int64MaxSafeInteger).
func Int64(v int64) Value { return Value{typ: TypeInt64, i64: v} }

// Bool wraps a boolean value.
func Bool(v bool) Value { return Value{typ: TypeBool, bl: v} }

// Text wraps a string value.
func Text(v string) Value { return Value{typ: TypeString, str: v} }

// Type returns the tag of the value.
func (v Value) Type() ValueType { return v.typ }

// IsValid reports whether the value carries one of the four storable types.
func (v Value) IsValid() bool { return v.typ.Valid() }

// AsFloat64 returns the f64 payload and whether the value is an f64.
func (v Value) AsFloat64() (float64, bool) {
	if v.typ != TypeFloat64 {
		return 0, false
	}
	return v.f64, true
}

// AsInt64 returns the i64 payload and whether the value is an i64.
func (v Value) AsInt64() (int64, bool) {
	if v.typ != TypeInt64 {
		return 0, false
	}
	return v.i64, true
}

// AsBool returns the bool payload and whether the value is a bool.
func (v Value) AsBool() (bool, bool) {
	if v.typ != TypeBool {
		return false, false
	}
	return v.bl, true
}

// AsString returns the string payload and whether the value is a string.
func (v Value) AsString() (string, bool) {
	if v.typ != TypeString {
		return "", false
	}
	return v.str, true
}

// String renders the value for logs and test failures; it is never a wire format.
func (v Value) String() string {
	switch v.typ {
	case TypeFloat64:
		return fmt.Sprintf("f64(%v)", v.f64)
	case TypeInt64:
		return fmt.Sprintf("i64(%d)", v.i64)
	case TypeBool:
		return fmt.Sprintf("bool(%t)", v.bl)
	case TypeString:
		return fmt.Sprintf("string(%q)", v.str)
	default:
		return "invalid"
	}
}

// Point is one data point: ms epoch timestamp, typed value and a u8 quality flag
// (0x00 = Good; bit layout in the storage design).
type Point struct {
	Timestamp int64
	Value     Value
	Quality   uint8
}

// WritePoint is a Point bound to a metric name. Name is an optional human-readable display label
// (e.g. `deviceName.tagName`); on write it fills an empty `metricInfo[].label` in metrics.json.
type WritePoint struct {
	Metric string
	Name   string
	Point
}

// RangeOptions configures a range read.
type RangeOptions struct {
	Start int64  // inclusive, ms epoch
	End   int64  // inclusive, ms epoch
	Limit int    // 0 = DefaultRangeLimit
	Order string // "asc" (default) | "desc"
}

// LastOptions configures a last-point read.
type LastOptions struct {
	Before *int64 // nil = latest overall
}

// CountOptions configures a count read.
type CountOptions struct {
	Start int64
	End   int64
	Exact bool
}

// AggregateOptions configures a windowed aggregation.
type AggregateOptions struct {
	Start    int64
	End      int64
	Type     string // avg|sum|min|max|count|last
	WindowMs int64
}

// AtOptions configures a queryAt interpolation request.
type AtOptions struct {
	Timestamps []int64
	Mode       string // "step" (default) | "linear"
}

// ReceivedWindow is a server receive-time window (ms epoch) at block/batch granularity.
type ReceivedWindow struct {
	Min int64
	Max int64
}

// Series is a range read result.
type Series struct {
	Metric string
	Points []Point
	// Received is nil when no hit block carries a receive-time window (legacy-only data).
	Received *ReceivedWindow
}

// AggregateWindow is one aggregation window (start inclusive, end exclusive).
type AggregateWindow struct {
	Start int64
	End   int64
	Value Value
	Count int
}

// AtState describes where a queryAt result came from.
type AtState string

// queryAt result states.
const (
	AtExact        AtState = "exact"
	AtInterpolated AtState = "interpolated"
	AtExtrapolated AtState = "extrapolated"
	AtNoData       AtState = "no-data"
)

// AtPoint is one queryAt result.
type AtPoint struct {
	Timestamp int64
	Value     Value // invalid when State == AtNoData
	State     AtState
	Quality   uint8
}

// MetricSummary is one item of a metric listing.
type MetricSummary struct {
	Metric    string
	FirstTs   int64
	LastTs    int64
	ValueType ValueType // TypeInvalid when no block could be probed
}

// LastResult is one item of a batch last-point read (missing metrics carry a nil Point).
type LastResult struct {
	Metric string
	Point  *Point
}

// IsNaNValue is a helper for aggregate windows without coverage: the engine stores NaN for
// avg/min/max/last and 0 for sum/count.
func IsNaNValue(value Value) bool {
	f64, ok := value.AsFloat64()
	return ok && math.IsNaN(f64)
}
