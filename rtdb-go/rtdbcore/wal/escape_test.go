// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestAppendJSONStringMatchesEncodingJSON pins the allocation-free string encoder to encoding/json
// with SetEscapeHTML(false), so WAL lines stay byte-compatible with the reference writer.
func TestAppendJSONStringMatchesEncodingJSON(t *testing.T) {
	cases := []string{
		"",
		"plain",
		`quote"inside`,
		`back\slash`,
		"line\nbreak",
		"tab\there",
		"cr\rhere",
		"control\x01\x1f",
		"<html>&amp;",
		"café",
		"中文指标",
		"emoji😀",
		"\u2028\u2029",
		string([]byte{'a', 0xff, 'b'}),
		string([]byte{0x80}),
	}
	for _, value := range cases {
		var buffer bytes.Buffer
		encoder := json.NewEncoder(&buffer)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("encode %q: %v", value, err)
		}
		want := strings.TrimSuffix(buffer.String(), "\n")
		got := string(appendJSONString(nil, value))
		// encoding/json v2 writes invalid UTF-8 as the raw replacement rune while the v1 layout (and
		// the reference writer) escapes it; both decode to the same string, so compare bytes only for
		// valid UTF-8 and decoded values otherwise.
		if utf8.ValidString(value) {
			if got != want {
				t.Errorf("appendJSONString(%q) = %s, want %s", value, got, want)
			}
			continue
		}
		if decoded := decodeJSONString(t, got); decoded != decodeJSONString(t, want) {
			t.Errorf("appendJSONString(%q) = %s, want %s (decoded values differ)", value, got, want)
		}
	}
}

func decodeJSONString(t *testing.T, encoded string) string {
	t.Helper()
	var decoded string
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return decoded
}

// TestAppendJSONFloatMatchesEncodingJSON pins the float encoder to encoding/json, including the
// exponent switch-over and non-finite rejection.
func TestAppendJSONFloatMatchesEncodingJSON(t *testing.T) {
	values := []float64{
		0, math.Copysign(0, -1), 1.5, 0.1, 3, 1e-7, 1e-6, 1e-5, 1e20, 1e21, 1e100,
		5e-324, 123456789.123456789, math.MaxFloat64,
	}
	for _, value := range values {
		want, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal %v: %v", value, err)
		}
		got, err := appendJSONFloat(nil, value)
		if err != nil {
			t.Fatalf("appendJSONFloat(%v): %v", value, err)
		}
		if string(got) != string(want) {
			t.Errorf("appendJSONFloat(%v) = %s, want %s", value, got, want)
		}
	}
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := appendJSONFloat(nil, value); err == nil {
			t.Errorf("appendJSONFloat(%v) must reject a non-finite value", value)
		}
		if _, err := json.Marshal(value); err == nil {
			t.Errorf("json.Marshal(%v) unexpectedly succeeded", value)
		}
	}
}
