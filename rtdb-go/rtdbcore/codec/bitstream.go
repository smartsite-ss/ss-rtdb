// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import "fmt"

// bitWriter accumulates an MSB-first bit stream; the trailing bits of the last byte stay zero.
type bitWriter struct {
	buf   []byte
	nbits int
}

func newBitWriter(capacityBytes int) *bitWriter {
	if capacityBytes < 8 {
		capacityBytes = 8
	}
	return &bitWriter{buf: make([]byte, 0, capacityBytes)}
}

func (w *bitWriter) writeBit(bit uint64) {
	byteIndex := w.nbits >> 3
	if byteIndex >= len(w.buf) {
		w.buf = append(w.buf, 0)
	}
	if bit != 0 {
		w.buf[byteIndex] |= 1 << uint(7-(w.nbits&7))
	}
	w.nbits++
}

func (w *bitWriter) writeBits(value uint64, bitCount int) {
	for shift := bitCount - 1; shift >= 0; shift-- {
		w.writeBit((value >> uint(shift)) & 1)
	}
}

func (w *bitWriter) bytes() []byte {
	return w.buf
}

// bitReader reads an MSB-first bit stream.
type bitReader struct {
	buf []byte
	pos int
}

func newBitReader(buf []byte) *bitReader {
	return &bitReader{buf: buf}
}

func (r *bitReader) readBit() (uint64, error) {
	byteIndex := r.pos >> 3
	if byteIndex >= len(r.buf) {
		return 0, fmt.Errorf("codec: bit stream read past the end (bit=%d, bytes=%d)", r.pos, len(r.buf))
	}
	bit := (r.buf[byteIndex] >> uint(7-(r.pos&7))) & 1
	r.pos++
	return uint64(bit), nil
}

func (r *bitReader) readBits(bitCount int) (uint64, error) {
	var value uint64
	for index := 0; index < bitCount; index++ {
		bit, err := r.readBit()
		if err != nil {
			return 0, err
		}
		value = value<<1 | bit
	}
	return value, nil
}
