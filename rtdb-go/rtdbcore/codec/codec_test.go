// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

const fixtureDirectory = "../../../spec/fixtures"

type codecFixture struct {
	Name               string            `json:"name"`
	CodecID            uint8             `json:"codecId"`
	ValueType          uint8             `json:"valueType"`
	Count              int               `json:"count"`
	PayloadHex         string            `json:"payloadHex"`
	ExpectedValues     []json.RawMessage `json:"expectedValues"`
	ExpectedTimestamps []int64           `json:"expectedTimestamps"`
	DecodeOnly         bool              `json:"decodeOnly"`
}

func loadFixture(t *testing.T, relativePath string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtureDirectory, relativePath))
	if err != nil {
		t.Fatalf("read fixture %s: %v", relativePath, err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("parse fixture %s: %v", relativePath, err)
	}
}

func decodeHex(t *testing.T, value string) []byte {
	t.Helper()
	payload, err := hex.DecodeString(value)
	if err != nil {
		t.Fatalf("decode hex payload: %v", err)
	}
	return payload
}

func expectedValue(t *testing.T, valueType ValueType, raw json.RawMessage) any {
	t.Helper()
	switch valueType {
	case TypeFloat64:
		var number float64
		if err := json.Unmarshal(raw, &number); err != nil {
			t.Fatalf("expected f64 value: %v", err)
		}
		return number
	case TypeInt64:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatalf("expected i64 text: %v", err)
		}
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			t.Fatalf("parse expected i64 %q: %v", text, err)
		}
		return number
	case TypeBool:
		var flag bool
		if err := json.Unmarshal(raw, &flag); err != nil {
			t.Fatalf("expected bool value: %v", err)
		}
		return flag
	case TypeString:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatalf("expected string value: %v", err)
		}
		return text
	default:
		t.Fatalf("unexpected value type %d", valueType)
		return nil
	}
}

func TestValueCodecFixtures(t *testing.T) {
	cases := []struct {
		file      string
		valueType ValueType
		codecID   uint8
	}{
		{"codec/f64-gorilla.json", TypeFloat64, Float64CodecID},
		{"codec/f64-raw.json", TypeFloat64, RawCodecID},
		{"codec/i64-delta.json", TypeInt64, Int64CodecID},
		{"codec/bool-rle.json", TypeBool, BoolCodecID},
		{"codec/string-dictionary.json", TypeString, StringCodecID},
		{"codec/zlib-wrap.json", TypeFloat64, ZlibWrapCodecID},
	}

	for _, testCase := range cases {
		t.Run(testCase.file, func(t *testing.T) {
			var fixture codecFixture
			loadFixture(t, testCase.file, &fixture)

			if fixture.CodecID != testCase.codecID {
				t.Fatalf("fixture codecId = %d, want %d", fixture.CodecID, testCase.codecID)
			}
			if fixture.Count != len(fixture.ExpectedValues) {
				t.Fatalf("fixture count = %d, expectedValues = %d", fixture.Count, len(fixture.ExpectedValues))
			}
			payload := decodeHex(t, fixture.PayloadHex)
			decoded, err := DecodeValues(testCase.valueType, testCase.codecID, payload, fixture.Count)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}

			expected := make([]any, fixture.Count)
			for index, raw := range fixture.ExpectedValues {
				expected[index] = expectedValue(t, testCase.valueType, raw)
			}
			assertValuesEqual(t, testCase.valueType, decoded, expected)

			if fixture.DecodeOnly {
				return
			}
			encoded, err := EncodeValuesWithCodec(testCase.codecID, decoded)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got := hex.EncodeToString(encoded); got != fixture.PayloadHex {
				t.Fatalf("encoded payload differs from the fixture\n got: %s\nwant: %s", got, fixture.PayloadHex)
			}
		})
	}
}

func assertValuesEqual(t *testing.T, valueType ValueType, decoded Values, expected []any) {
	t.Helper()
	switch valueType {
	case TypeFloat64:
		if len(decoded.F64) != len(expected) {
			t.Fatalf("decoded %d values, want %d", len(decoded.F64), len(expected))
		}
		for index, want := range expected {
			if decoded.F64[index] != want.(float64) {
				t.Fatalf("value[%d] = %v, want %v", index, decoded.F64[index], want)
			}
		}
	case TypeInt64:
		if len(decoded.I64) != len(expected) {
			t.Fatalf("decoded %d values, want %d", len(decoded.I64), len(expected))
		}
		for index, want := range expected {
			if decoded.I64[index] != want.(int64) {
				t.Fatalf("value[%d] = %v, want %v", index, decoded.I64[index], want)
			}
		}
	case TypeBool:
		if len(decoded.Bool) != len(expected) {
			t.Fatalf("decoded %d values, want %d", len(decoded.Bool), len(expected))
		}
		for index, want := range expected {
			if decoded.Bool[index] != want.(bool) {
				t.Fatalf("value[%d] = %v, want %v", index, decoded.Bool[index], want)
			}
		}
	case TypeString:
		if len(decoded.Str) != len(expected) {
			t.Fatalf("decoded %d values, want %d", len(decoded.Str), len(expected))
		}
		for index, want := range expected {
			if decoded.Str[index] != want.(string) {
				t.Fatalf("value[%d] = %q, want %q", index, decoded.Str[index], want)
			}
		}
	default:
		t.Fatalf("unexpected value type %d", valueType)
	}
}

func TestTimestampCodecFixture(t *testing.T) {
	var fixture codecFixture
	loadFixture(t, "codec/timestamps-dod.json", &fixture)
	if fixture.CodecID != TimestampCodecID {
		t.Fatalf("fixture codecId = %d, want %d", fixture.CodecID, TimestampCodecID)
	}
	payload := decodeHex(t, fixture.PayloadHex)
	decoded, err := DecodeTimestamps(payload, len(fixture.ExpectedTimestamps))
	if err != nil {
		t.Fatalf("decode timestamps: %v", err)
	}
	if fmt.Sprint(decoded) != fmt.Sprint(fixture.ExpectedTimestamps) {
		t.Fatalf("timestamps = %v, want %v", decoded, fixture.ExpectedTimestamps)
	}
	encoded, err := EncodeTimestamps(decoded)
	if err != nil {
		t.Fatalf("encode timestamps: %v", err)
	}
	if got := hex.EncodeToString(encoded); got != fixture.PayloadHex {
		t.Fatalf("encoded timestamps differ from the fixture\n got: %s\nwant: %s", got, fixture.PayloadHex)
	}
}
