// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
)

// fixturePoint is one point of spec/fixtures/segment/basic.json#expectedPoints.
type fixturePoint struct {
	Timestamp int64           `json:"t"`
	Value     json.RawMessage `json:"v"`
	Quality   *uint8          `json:"q"`
}

type segmentFixture struct {
	Blocks []struct {
		MetricName   string `json:"metricName"`
		ValueType    uint8  `json:"valueType"`
		ValueCodecID uint8  `json:"valueCodecId"`
		Quality      []byte `json:"quality"`
	} `json:"blocks"`
	ExpectedPoints []struct {
		MetricName string         `json:"metricName"`
		ValueType  uint8          `json:"valueType"`
		Points     []fixturePoint `json:"points"`
	} `json:"expectedPoints"`
}

func fixtureValues(t *testing.T, valueType ValueType, points []fixturePoint) Values {
	t.Helper()
	values := Values{Type: valueType}
	for index, point := range points {
		switch valueType {
		case TypeFloat64:
			var number float64
			if err := json.Unmarshal(point.Value, &number); err != nil {
				t.Fatalf("point %d: f64 value: %v", index, err)
			}
			values.F64 = append(values.F64, number)
		case TypeInt64:
			// i64 values travel as decimal strings so the JSON layer cannot lose precision.
			var text string
			if err := json.Unmarshal(point.Value, &text); err != nil {
				t.Fatalf("point %d: i64 value: %v", index, err)
			}
			number, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				t.Fatalf("point %d: i64 literal %q: %v", index, text, err)
			}
			values.I64 = append(values.I64, number)
		case TypeBool:
			var flag bool
			if err := json.Unmarshal(point.Value, &flag); err != nil {
				t.Fatalf("point %d: bool value: %v", index, err)
			}
			values.Bool = append(values.Bool, flag)
		case TypeString:
			var text string
			if err := json.Unmarshal(point.Value, &text); err != nil {
				t.Fatalf("point %d: string value: %v", index, err)
			}
			values.Str = append(values.Str, text)
		default:
			t.Fatalf("point %d: unknown value type %d", index, valueType)
		}
	}
	return values
}

func TestEncodeValuesAutoMatchesReferenceSelection(t *testing.T) {
	var fixture segmentFixture
	loadFixture(t, "segment/basic.json", &fixture)
	if len(fixture.Blocks) != len(fixture.ExpectedPoints) {
		t.Fatalf("fixture blocks=%d points=%d", len(fixture.Blocks), len(fixture.ExpectedPoints))
	}

	for index, block := range fixture.Blocks {
		points := fixture.ExpectedPoints[index]
		values := fixtureValues(t, ValueType(block.ValueType), points.Points)
		encoded, err := EncodeValuesAuto(values)
		if err != nil {
			t.Fatalf("block %d (%s): %v", index, block.MetricName, err)
		}
		// Codec selection is writer-local: it compares payload sizes, and the exact compressed size of a
		// tiny block depends on the deflate implementation. Only the inner codec of a zlib wrapper is a
		// contract (readers must accept both the direct and the wrapped form).
		if block.ValueCodecID == ZlibWrapCodecID {
			if encoded.CodecID == ZlibWrapCodecID {
				innerID, _, err := UnwrapZlib(encoded.Payload)
				if err != nil {
					t.Fatalf("block %d (%s): unwrap zlib: %v", index, block.MetricName, err)
				}
				if innerID != specializedID(t, values.Type) {
					t.Errorf("block %d (%s): inner codec id = %d, want %d", index, block.MetricName, innerID, specializedID(t, values.Type))
				}
			}
		} else if encoded.CodecID != block.ValueCodecID {
			t.Errorf("block %d (%s): codec id = %d, want %d", index, block.MetricName, encoded.CodecID, block.ValueCodecID)
		}
		decoded, err := DecodeValues(values.Type, encoded.CodecID, encoded.Payload, len(points.Points))
		if err != nil {
			t.Fatalf("block %d (%s): decode: %v", index, block.MetricName, err)
		}
		if !reflect.DeepEqual(decoded, values) {
			t.Errorf("block %d (%s): round trip mismatch", index, block.MetricName)
		}
	}
}

func TestSelectionRankPrefersSpecializedThenZlibThenRaw(t *testing.T) {
	specialized, err := specializedCodecID(TypeFloat64)
	if err != nil {
		t.Fatalf("specialized codec id: %v", err)
	}
	if selectionRank(specialized) >= selectionRank(ZlibWrapCodecID) {
		t.Fatalf("specialized rank %d must beat zlib %d", selectionRank(specialized), selectionRank(ZlibWrapCodecID))
	}
	if selectionRank(ZlibWrapCodecID) >= selectionRank(RawCodecID) {
		t.Fatalf("zlib rank %d must beat raw %d", selectionRank(ZlibWrapCodecID), selectionRank(RawCodecID))
	}
}

func TestEncodeValuesAutoZlibPayloadStartsWithInnerCodec(t *testing.T) {
	values := Values{Type: TypeInt64, I64: []int64{9007199254740991, -9007199254740991, 0}}
	inner, err := EncodeValuesWithCodec(Int64CodecID, values)
	if err != nil {
		t.Fatalf("encode i64 direct: %v", err)
	}
	wrapped, err := wrapZlib(codecCandidate{codecID: Int64CodecID, payload: inner})
	if err != nil {
		t.Fatalf("wrap zlib: %v", err)
	}
	if wrapped.codecID != ZlibWrapCodecID {
		t.Fatalf("codec id = %d, want %d", wrapped.codecID, ZlibWrapCodecID)
	}
	innerID, inflated, err := UnwrapZlib(wrapped.payload)
	if err != nil {
		t.Fatalf("unwrap zlib: %v", err)
	}
	if innerID != Int64CodecID {
		t.Fatalf("inner codec id = %d, want %d", innerID, Int64CodecID)
	}
	if !reflect.DeepEqual(inflated, inner) {
		t.Fatalf("inflated zlib payload differs from the direct int64 encoding")
	}
	decoded, err := DecodeValues(TypeInt64, ZlibWrapCodecID, wrapped.payload, len(values.I64))
	if err != nil {
		t.Fatalf("decode wrapped payload: %v", err)
	}
	if !reflect.DeepEqual(decoded, values) {
		t.Fatalf("wrapped round trip mismatch")
	}
}

func TestEncodeValuesAutoRejectsUnknownType(t *testing.T) {
	if _, err := EncodeValuesAuto(Values{Type: ValueType(9)}); err == nil {
		t.Fatal("expected an error for an unknown value type")
	}
}

func specializedID(t *testing.T, valueType ValueType) uint8 {
	t.Helper()
	codecID, err := specializedCodecID(valueType)
	if err != nil {
		t.Fatalf("specialized codec id for value type %d: %v", valueType, err)
	}
	return codecID
}
