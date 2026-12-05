// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
)

// RawCodecID is the fixed codec id of the uncompressed fallback encoding.
const RawCodecID uint8 = 0

// ZlibWrapCodecID is the fixed codec id of the whole-block zlib wrapper.
const ZlibWrapCodecID uint8 = 4

// ValueType is the on-disk value type code stored in a block header.
type ValueType uint8

// Value type codes (fixed by format version 1).
const (
	TypeFloat64 ValueType = 1
	TypeInt64   ValueType = 2
	TypeBool    ValueType = 3
	TypeString  ValueType = 4
)

// Values is a tagged container for one decoded block payload.
type Values struct {
	Type ValueType
	F64  []float64
	I64  []int64
	Bool []bool
	Str  []string
}

// UnwrapZlib splits a codecId 4 payload into its inner codec id and the inflated bytes.
func UnwrapZlib(payload []byte) (uint8, []byte, error) {
	if len(payload) < 2 {
		return 0, nil, fmt.Errorf("codec: zlib payload is too short (%d bytes)", len(payload))
	}
	inner := payload[0]
	reader, err := zlib.NewReader(bytes.NewReader(payload[1:]))
	if err != nil {
		return 0, nil, fmt.Errorf("codec: zlib header is invalid: %w", err)
	}
	defer func() { _ = reader.Close() }()
	inflated, err := io.ReadAll(reader)
	if err != nil {
		return 0, nil, fmt.Errorf("codec: zlib stream is invalid: %w", err)
	}
	return inner, inflated, nil
}

// DecodeValues dispatches on the value type and codec id, unwrapping zlib first.
func DecodeValues(valueType ValueType, codecID uint8, payload []byte, count int) (Values, error) {
	if codecID == ZlibWrapCodecID {
		inner, inflated, err := UnwrapZlib(payload)
		if err != nil {
			return Values{}, err
		}
		return DecodeValues(valueType, inner, inflated, count)
	}

	out := Values{Type: valueType}
	switch valueType {
	case TypeFloat64:
		switch codecID {
		case Float64CodecID:
			values, err := DecodeFloat64(payload, count)
			if err != nil {
				return Values{}, err
			}
			out.F64 = values
		case RawCodecID:
			values, err := decodeRawFloat64(payload, count)
			if err != nil {
				return Values{}, err
			}
			out.F64 = values
		default:
			return Values{}, fmt.Errorf("codec: f64 block has an invalid codec id: %d", codecID)
		}
	case TypeInt64:
		switch codecID {
		case Int64CodecID:
			values, err := DecodeInt64(payload, count)
			if err != nil {
				return Values{}, err
			}
			out.I64 = values
		case RawCodecID:
			values, err := decodeRawInt64(payload, count)
			if err != nil {
				return Values{}, err
			}
			out.I64 = values
		default:
			return Values{}, fmt.Errorf("codec: i64 block has an invalid codec id: %d", codecID)
		}
	case TypeBool:
		switch codecID {
		case BoolCodecID:
			values, err := DecodeBool(payload, count)
			if err != nil {
				return Values{}, err
			}
			out.Bool = values
		case RawCodecID:
			if len(payload) < count {
				return Values{}, fmt.Errorf("codec: raw bool payload is too short (%d < %d)", len(payload), count)
			}
			values := make([]bool, count)
			for index := 0; index < count; index++ {
				values[index] = payload[index] != 0
			}
			out.Bool = values
		default:
			return Values{}, fmt.Errorf("codec: bool block has an invalid codec id: %d", codecID)
		}
	case TypeString:
		if codecID != StringCodecID && codecID != RawCodecID {
			return Values{}, fmt.Errorf("codec: string block has an invalid codec id: %d", codecID)
		}
		values, err := DecodeString(payload, count)
		if err != nil {
			return Values{}, err
		}
		out.Str = values
	default:
		return Values{}, fmt.Errorf("codec: unknown value type: %d", valueType)
	}
	return out, nil
}

// EncodeValuesWithCodec encodes values with an explicit codec id.
// Codec id 4 (zlib) is decode-only in this prototype: the compressed bytes depend on the zlib build
// and only round-trip equality is part of the contract.
func EncodeValuesWithCodec(codecID uint8, values Values) ([]byte, error) {
	switch values.Type {
	case TypeFloat64:
		switch codecID {
		case Float64CodecID:
			return EncodeFloat64(values.F64)
		case RawCodecID:
			return encodeRawFloat64(values.F64), nil
		}
	case TypeInt64:
		switch codecID {
		case Int64CodecID:
			return EncodeInt64(values.I64)
		case RawCodecID:
			return encodeRawInt64(values.I64), nil
		}
	case TypeBool:
		switch codecID {
		case BoolCodecID:
			return EncodeBool(values.Bool)
		case RawCodecID:
			out := make([]byte, len(values.Bool))
			for index, value := range values.Bool {
				if value {
					out[index] = 1
				}
			}
			return out, nil
		}
	case TypeString:
		if codecID == StringCodecID || codecID == RawCodecID {
			return EncodeString(values.Str)
		}
	}
	return nil, fmt.Errorf("codec: cannot encode value type %d with codec id %d", values.Type, codecID)
}

func decodeRawFloat64(payload []byte, count int) ([]float64, error) {
	out := make([]float64, count)
	reader := newByteReader(payload)
	for index := 0; index < count; index++ {
		value, err := reader.readFloat64()
		if err != nil {
			return nil, err
		}
		out[index] = value
	}
	return out, nil
}

func decodeRawInt64(payload []byte, count int) ([]int64, error) {
	out := make([]int64, count)
	reader := newByteReader(payload)
	for index := 0; index < count; index++ {
		raw, err := reader.readBytes(8)
		if err != nil {
			return nil, err
		}
		var bits uint64
		for shift := 0; shift < 64; shift += 8 {
			bits |= uint64(raw[shift/8]) << uint(shift)
		}
		out[index] = int64(bits)
	}
	return out, nil
}

func encodeRawFloat64(values []float64) []byte {
	writer := newByteWriter(len(values)*8 + 8)
	for _, value := range values {
		writer.writeFloat64(value)
	}
	return writer.bytes()
}

func encodeRawInt64(values []int64) []byte {
	writer := newByteWriter(len(values)*8 + 8)
	for _, value := range values {
		bits := uint64(value)
		for shift := 0; shift < 64; shift += 8 {
			writer.writeByte(byte(bits >> uint(shift)))
		}
	}
	return writer.bytes()
}
