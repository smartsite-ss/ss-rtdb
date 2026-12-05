// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import "fmt"

// Int64CodecID is the fixed codec id of the int64 delta encoding.
const Int64CodecID uint8 = 5

// int64VarintLimit mirrors the reference implementation: the int64 path uses at most 10 bytes.
const int64VarintLimit = 10

// EncodeInt64 encodes values as a first value ZigZag varint followed by ZigZag varint deltas.
func EncodeInt64(values []int64) ([]byte, error) {
	writer := newByteWriter(len(values)*2 + 16)
	if len(values) == 0 {
		return writer.bytes(), nil
	}
	previous := values[0]
	writer.writeVarint(previous)
	for index := 1; index < len(values); index++ {
		writer.writeVarint(values[index] - previous)
		previous = values[index]
	}
	return writer.bytes(), nil
}

// DecodeInt64 decodes count values produced by EncodeInt64.
func DecodeInt64(payload []byte, count int) ([]int64, error) {
	out := make([]int64, count)
	if count <= 0 {
		return out, nil
	}
	reader := newByteReader(payload)
	current, err := reader.readVarint(int64VarintLimit)
	if err != nil {
		return nil, err
	}
	out[0] = current
	for index := 1; index < count; index++ {
		delta, err := reader.readVarint(int64VarintLimit)
		if err != nil {
			return nil, err
		}
		current += delta
		out[index] = current
	}
	return out, nil
}

// BoolCodecID is the fixed codec id of the boolean run-length encoding.
const BoolCodecID uint8 = 6

// EncodeBool encodes booleans as one first-value byte followed by alternating run lengths.
func EncodeBool(values []bool) ([]byte, error) {
	writer := newByteWriter(len(values)/4 + 16)
	if len(values) == 0 {
		return writer.bytes(), nil
	}
	runValue := byte(0)
	if values[0] {
		runValue = 1
	}
	writer.writeByte(runValue)

	runLength := 0
	for _, value := range values {
		bit := byte(0)
		if value {
			bit = 1
		}
		if bit == runValue {
			runLength++
			continue
		}
		writer.writeUvarint(uint64(runLength))
		runValue = bit
		runLength = 1
	}
	writer.writeUvarint(uint64(runLength))
	return writer.bytes(), nil
}

// DecodeBool decodes count booleans produced by EncodeBool.
func DecodeBool(payload []byte, count int) ([]bool, error) {
	out := make([]bool, count)
	if count <= 0 {
		return out, nil
	}
	reader := newByteReader(payload)
	first, err := reader.readByte()
	if err != nil {
		return nil, err
	}
	runValue := first != 0
	cursor := 0
	for cursor < count {
		runLength, err := reader.readUvarint(8)
		if err != nil {
			return nil, err
		}
		if runLength == 0 || cursor+int(runLength) > count {
			return nil, fmt.Errorf("codec: bool run is invalid (runLength=%d, cursor=%d, count=%d)", runLength, cursor, count)
		}
		for index := 0; index < int(runLength); index++ {
			out[cursor+index] = runValue
		}
		cursor += int(runLength)
		runValue = !runValue
	}
	return out, nil
}
