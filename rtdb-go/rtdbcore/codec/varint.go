// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package codec

import (
	"errors"
	"fmt"
	"math"
)

// ErrVarintTooLong reports a variable-length integer longer than the format allows.
var ErrVarintTooLong = errors.New("codec: variable-length integer exceeds the byte limit")

// byteReader is a bounds-checked cursor over a payload slice.
type byteReader struct {
	buf []byte
	off int
}

func newByteReader(buf []byte) *byteReader {
	return &byteReader{buf: buf}
}

func (r *byteReader) offset() int {
	return r.off
}

func (r *byteReader) remaining() int {
	return len(r.buf) - r.off
}

func (r *byteReader) readByte() (byte, error) {
	if r.off >= len(r.buf) {
		return 0, fmt.Errorf("codec: read past the end of the payload (offset=%d, length=%d)", r.off, len(r.buf))
	}
	value := r.buf[r.off]
	r.off++
	return value, nil
}

func (r *byteReader) readBytes(length int) ([]byte, error) {
	if length < 0 || r.off+length > len(r.buf) {
		return nil, fmt.Errorf("codec: read %d bytes past the end of the payload (offset=%d, length=%d)", length, r.off, len(r.buf))
	}
	value := r.buf[r.off : r.off+length]
	r.off += length
	return value, nil
}

// readUvarint decodes an unsigned LEB128 integer, rejecting encodings longer than maxBytes.
func (r *byteReader) readUvarint(maxBytes int) (uint64, error) {
	var result uint64
	var shift uint
	for index := 0; index < maxBytes; index++ {
		value, err := r.readByte()
		if err != nil {
			return 0, err
		}
		result |= uint64(value&0x7f) << shift
		if value&0x80 == 0 {
			return result, nil
		}
		shift += 7
	}
	return 0, ErrVarintTooLong
}

// readVarint decodes a ZigZag-mapped signed integer.
func (r *byteReader) readVarint(maxBytes int) (int64, error) {
	value, err := r.readUvarint(maxBytes)
	if err != nil {
		return 0, err
	}
	return int64(value>>1) ^ -int64(value&1), nil
}

func (r *byteReader) readFloat64() (float64, error) {
	raw, err := r.readBytes(8)
	if err != nil {
		return 0, err
	}
	bits := uint64(raw[0]) | uint64(raw[1])<<8 | uint64(raw[2])<<16 | uint64(raw[3])<<24 |
		uint64(raw[4])<<32 | uint64(raw[5])<<40 | uint64(raw[6])<<48 | uint64(raw[7])<<56
	return math.Float64frombits(bits), nil
}

// byteWriter appends the little-endian and varint primitives used by the codecs.
type byteWriter struct {
	buf []byte
}

func newByteWriter(capacity int) *byteWriter {
	if capacity < 32 {
		capacity = 32
	}
	return &byteWriter{buf: make([]byte, 0, capacity)}
}

func (w *byteWriter) writeByte(value byte) {
	w.buf = append(w.buf, value)
}

func (w *byteWriter) writeBytes(value []byte) {
	w.buf = append(w.buf, value...)
}

func (w *byteWriter) writeUvarint(value uint64) {
	for value >= 0x80 {
		w.buf = append(w.buf, byte(value&0x7f)|0x80)
		value >>= 7
	}
	w.buf = append(w.buf, byte(value))
}

func (w *byteWriter) writeVarint(value int64) {
	w.writeUvarint(uint64(value<<1) ^ uint64(value>>63))
}

func (w *byteWriter) writeFloat64(value float64) {
	bits := math.Float64bits(value)
	for shift := 0; shift < 64; shift += 8 {
		w.buf = append(w.buf, byte(bits>>shift))
	}
}

func (w *byteWriter) bytes() []byte {
	return w.buf
}
