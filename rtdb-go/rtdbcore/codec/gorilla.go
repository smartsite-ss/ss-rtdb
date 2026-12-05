// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import (
	"fmt"
	"math"
	"math/bits"
)

// Float64CodecID is the fixed codec id of the Gorilla XOR float encoding.
const Float64CodecID uint8 = 2

const (
	bitsPerValue          = 64
	leadingZeroBits       = 5
	significandLengthBits = 6
	leadingZeroUpLimit    = 31
)

func maskBits(bitCount int) uint64 {
	if bitCount >= 64 {
		return ^uint64(0)
	}
	return (uint64(1) << uint(bitCount)) - 1
}

// EncodeFloat64 encodes values with Gorilla XOR (MSB-first bit stream).
func EncodeFloat64(values []float64) ([]byte, error) {
	if len(values) == 0 {
		return []byte{}, nil
	}
	writer := newBitWriter(len(values)*2 + 16)
	previous := math.Float64bits(values[0])
	writer.writeBits(previous, bitsPerValue)

	windowLeading := -1
	windowTrailing := 0

	for index := 1; index < len(values); index++ {
		current := math.Float64bits(values[index])
		xor := previous ^ current
		previous = current

		if xor == 0 {
			writer.writeBit(0)
			continue
		}
		writer.writeBit(1)

		leading := bits.LeadingZeros64(xor)
		if leading > leadingZeroUpLimit {
			leading = leadingZeroUpLimit
		}
		trailing := bits.TrailingZeros64(xor)

		if windowLeading >= 0 && leading >= windowLeading && trailing >= windowTrailing {
			writer.writeBit(0)
			blockSize := bitsPerValue - windowLeading - windowTrailing
			writer.writeBits((xor>>uint(windowTrailing))&maskBits(blockSize), blockSize)
			continue
		}

		writer.writeBit(1)
		blockSize := bitsPerValue - leading - trailing
		if blockSize < 1 || blockSize > bitsPerValue {
			return nil, fmt.Errorf("codec: gorilla significand length is invalid: %d", blockSize)
		}
		writer.writeBits(uint64(leading), leadingZeroBits)
		writer.writeBits(uint64(blockSize-1), significandLengthBits)
		writer.writeBits((xor>>uint(trailing))&maskBits(blockSize), blockSize)
		windowLeading = leading
		windowTrailing = trailing
	}
	return writer.bytes(), nil
}

// DecodeFloat64 decodes count values produced by EncodeFloat64.
func DecodeFloat64(payload []byte, count int) ([]float64, error) {
	out := make([]float64, count)
	if count <= 0 {
		return out, nil
	}
	reader := newBitReader(payload)
	previous, err := reader.readBits(bitsPerValue)
	if err != nil {
		return nil, err
	}
	out[0] = math.Float64frombits(previous)

	windowLeading := -1
	windowTrailing := 0

	for index := 1; index < count; index++ {
		flag, err := reader.readBit()
		if err != nil {
			return nil, err
		}
		if flag == 0 {
			out[index] = math.Float64frombits(previous)
			continue
		}
		control, err := reader.readBit()
		if err != nil {
			return nil, err
		}
		var xor uint64
		if control == 0 {
			if windowLeading < 0 {
				return nil, fmt.Errorf("codec: gorilla stream references a window that has not been established")
			}
			blockSize := bitsPerValue - windowLeading - windowTrailing
			significand, err := reader.readBits(blockSize)
			if err != nil {
				return nil, err
			}
			xor = significand << uint(windowTrailing)
		} else {
			leading, err := reader.readBits(leadingZeroBits)
			if err != nil {
				return nil, err
			}
			lengthBits, err := reader.readBits(significandLengthBits)
			if err != nil {
				return nil, err
			}
			blockSize := int(lengthBits) + 1
			windowLeading = int(leading)
			windowTrailing = bitsPerValue - windowLeading - blockSize
			if windowTrailing < 0 {
				return nil, fmt.Errorf("codec: gorilla window is out of range (leading=%d, blockSize=%d)", windowLeading, blockSize)
			}
			significand, err := reader.readBits(blockSize)
			if err != nil {
				return nil, err
			}
			xor = significand << uint(windowTrailing)
		}
		previous ^= xor
		out[index] = math.Float64frombits(previous)
	}
	return out, nil
}
