// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package types

import (
	"math"
	"testing"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/codec"
)

// TestValueTypeParity keeps the public value type codes identical to the on-disk block header codes.
func TestValueTypeParity(t *testing.T) {
	pairs := []struct {
		public ValueType
		disk   codec.ValueType
		name   string
	}{
		{TypeFloat64, codec.TypeFloat64, "f64"},
		{TypeInt64, codec.TypeInt64, "i64"},
		{TypeBool, codec.TypeBool, "bool"},
		{TypeString, codec.TypeString, "string"},
	}
	for _, pair := range pairs {
		if uint8(pair.public) != uint8(pair.disk) {
			t.Errorf("%s: public code %d != disk code %d", pair.name, pair.public, pair.disk)
		}
		if pair.public.String() != pair.name {
			t.Errorf("%s: String() = %q", pair.name, pair.public.String())
		}
		if !pair.public.Valid() {
			t.Errorf("%s: Valid() = false", pair.name)
		}
	}
	if TypeInvalid.Valid() {
		t.Error("TypeInvalid must not be valid")
	}
	if TypeInvalid.String() != "invalid" {
		t.Errorf("TypeInvalid.String() = %q", TypeInvalid.String())
	}
}

func TestValueAccessors(t *testing.T) {
	if value, ok := Float64(1.5).AsFloat64(); !ok || value != 1.5 {
		t.Fatalf("AsFloat64 = %v, %v", value, ok)
	}
	if _, ok := Float64(1.5).AsInt64(); ok {
		t.Fatal("AsInt64 must reject an f64 value")
	}
	if value, ok := Int64(-42).AsInt64(); !ok || value != -42 {
		t.Fatalf("AsInt64 = %v, %v", value, ok)
	}
	if value, ok := Bool(true).AsBool(); !ok || !value {
		t.Fatalf("AsBool = %v, %v", value, ok)
	}
	if value, ok := Text("abc").AsString(); !ok || value != "abc" {
		t.Fatalf("AsString = %v, %v", value, ok)
	}
	if (Value{}).IsValid() {
		t.Fatal("the zero value must be invalid")
	}
	if (Value{}).Type() != TypeInvalid {
		t.Fatalf("zero value type = %v", (Value{}).Type())
	}
	if got := Int64(7).String(); got != "i64(7)" {
		t.Fatalf("String() = %q", got)
	}
	if got := Text("x").String(); got != `string("x")` {
		t.Fatalf("String() = %q", got)
	}
}

func TestValueIsNaNHelper(t *testing.T) {
	if !IsNaNValue(Float64(math.NaN())) {
		t.Fatal("NaN helper missed a NaN f64")
	}
	if IsNaNValue(Float64(1)) || IsNaNValue(Int64(0)) {
		t.Fatal("NaN helper must only report NaN f64 values")
	}
}

func TestLimits(t *testing.T) {
	if MetricNameMaxBytes != 512 || StringValueMaxBytes != 256 {
		t.Fatalf("byte limits drifted: %d / %d", MetricNameMaxBytes, StringValueMaxBytes)
	}
	if Int64MaxSafeInteger != 1<<53 {
		t.Fatalf("Int64MaxSafeInteger = %d", Int64MaxSafeInteger)
	}
	if MaxAggregateWindows != 100_000 || MaxQueryAtTimestamps != 10_000 || MaxQueryLastMetrics != 1_000 || DefaultRangeLimit != 100_000 {
		t.Fatal("query limits drifted from the reference implementation")
	}
}
