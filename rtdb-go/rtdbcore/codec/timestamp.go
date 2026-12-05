// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import "fmt"

// TimestampCodecID is the fixed codec id of the delta-of-delta timestamp encoding.
const TimestampCodecID uint8 = 1

// timestampVarintLimit mirrors the reference implementation: the number path accepts at most 8 bytes.
const timestampVarintLimit = 8

// EncodeTimestamps encodes non-decreasing millisecond timestamps:
// first value ZigZag varint, then the first-order delta, then ZigZag varint deltas of the delta.
func EncodeTimestamps(timestamps []int64) ([]byte, error) {
	writer := newByteWriter(len(timestamps)*2 + 16)
	if len(timestamps) == 0 {
		return writer.bytes(), nil
	}
	for index, value := range timestamps {
		if index > 0 && value < timestamps[index-1] {
			return nil, fmt.Errorf("codec: timestamps must be non-decreasing (index=%d, previous=%d, value=%d)", index, timestamps[index-1], value)
		}
	}

	writer.writeVarint(timestamps[0])
	if len(timestamps) == 1 {
		return writer.bytes(), nil
	}
	delta := timestamps[1] - timestamps[0]
	writer.writeVarint(delta)
	for index := 2; index < len(timestamps); index++ {
		next := timestamps[index] - timestamps[index-1]
		writer.writeVarint(next - delta)
		delta = next
	}
	return writer.bytes(), nil
}

// DecodeTimestamps decodes count timestamps produced by EncodeTimestamps.
func DecodeTimestamps(payload []byte, count int) ([]int64, error) {
	out := make([]int64, count)
	if count <= 0 {
		return out, nil
	}
	reader := newByteReader(payload)
	current, err := reader.readVarint(timestampVarintLimit)
	if err != nil {
		return nil, err
	}
	out[0] = current
	if count == 1 {
		return out, nil
	}
	delta, err := reader.readVarint(timestampVarintLimit)
	if err != nil {
		return nil, err
	}
	current += delta
	out[1] = current
	for index := 2; index < count; index++ {
		step, err := reader.readVarint(timestampVarintLimit)
		if err != nil {
			return nil, err
		}
		delta += step
		current += delta
		out[index] = current
	}
	return out, nil
}
