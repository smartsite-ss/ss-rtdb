// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import (
	"bytes"
	"compress/zlib"
	"fmt"
)

// EncodedValues is one encoded payload plus the codec id that must go into the block header.
type EncodedValues struct {
	CodecID          uint8
	Payload          []byte
	UncompressedSize int
}

type codecCandidate struct {
	codecID uint8
	payload []byte
}

// specializedCodecID returns the compression codec used before the raw fallback.
func specializedCodecID(valueType ValueType) (uint8, error) {
	switch valueType {
	case TypeFloat64:
		return Float64CodecID, nil
	case TypeInt64:
		return Int64CodecID, nil
	case TypeBool:
		return BoolCodecID, nil
	case TypeString:
		return StringCodecID, nil
	default:
		return 0, fmt.Errorf("codec: unknown value type: %d", valueType)
	}
}

// selectionRank mirrors the reference implementation: specialized < zlib < raw on a size tie.
func selectionRank(codecID uint8) int {
	switch codecID {
	case RawCodecID:
		return 2
	case ZlibWrapCodecID:
		return 1
	default:
		return 0
	}
}

func wrapZlib(inner codecCandidate) (codecCandidate, error) {
	var buffer bytes.Buffer
	writer := zlib.NewWriter(&buffer)
	if _, err := writer.Write(inner.payload); err != nil {
		return codecCandidate{}, fmt.Errorf("codec: zlib compress: %w", err)
	}
	if err := writer.Close(); err != nil {
		return codecCandidate{}, fmt.Errorf("codec: zlib compress: %w", err)
	}
	payload := make([]byte, 1, 1+buffer.Len())
	payload[0] = inner.codecID
	payload = append(payload, buffer.Bytes()...)
	return codecCandidate{codecID: ZlibWrapCodecID, payload: payload}, nil
}

// EncodeValuesAuto picks the smallest encoding among the specialized codec, its zlib wrapper and
// the raw fallback (ties favor the specialized codec, then zlib, then raw).
func EncodeValuesAuto(values Values) (EncodedValues, error) {
	rawCodec, err := EncodeValuesWithCodec(RawCodecID, values)
	if err != nil {
		return EncodedValues{}, err
	}
	specializedID, err := specializedCodecID(values.Type)
	if err != nil {
		return EncodedValues{}, err
	}
	specialized, err := EncodeValuesWithCodec(specializedID, values)
	if err != nil {
		return EncodedValues{}, err
	}

	candidates := []codecCandidate{{codecID: specializedID, payload: specialized}}
	if specializedID != RawCodecID {
		candidates = append(candidates, codecCandidate{codecID: RawCodecID, payload: rawCodec})
	}

	base := make([]codecCandidate, len(candidates))
	copy(base, candidates)
	for _, candidate := range base {
		wrapped, err := wrapZlib(candidate)
		if err != nil {
			return EncodedValues{}, err
		}
		if len(wrapped.payload) < len(candidate.payload) {
			candidates = append(candidates, wrapped)
		}
	}

	best := candidates[0]
	for _, candidate := range candidates[1:] {
		if len(candidate.payload) < len(best.payload) {
			best = candidate
			continue
		}
		if len(candidate.payload) == len(best.payload) && selectionRank(candidate.codecID) < selectionRank(best.codecID) {
			best = candidate
		}
	}
	return EncodedValues{
		CodecID:          best.codecID,
		Payload:          best.payload,
		UncompressedSize: len(rawCodec),
	}, nil
}
