// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package protocol

import (
	"bytes"
	"fmt"
	"testing"
)

// benchWriteBody renders a 20k-point WritePoint[] body in the exact shape the Node SDK sends
// (`{"metricName":…,"t":…,"v":…,"vt":1}` — the client always includes the vt marker).
func benchWriteBody(count int) []byte {
	const baseTimestamp = int64(1768435200000) // 2026-01-15T00:00:00Z
	var buffer bytes.Buffer
	buffer.WriteByte('[')
	for index := 0; index < count; index++ {
		if index > 0 {
			buffer.WriteByte(',')
		}
		fmt.Fprintf(&buffer, `{"metricName":"dual.m%03d","t":%d,"v":%g,"vt":1}`,
			index/167, baseTimestamp+int64(index%167)*1000, float64(index%97)*1.5)
	}
	buffer.WriteByte(']')
	return buffer.Bytes()
}

// BenchmarkDecodeWritePointBatch isolates the HTTP body JSON decode of one 20k-point batch.
func BenchmarkDecodeWritePointBatch(b *testing.B) {
	body := benchWriteBody(20_000)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		points, err := DecodeWritePointBatch(body)
		if err != nil {
			b.Fatalf("decode: %v", err)
		}
		if len(points) != 20_000 {
			b.Fatalf("decoded %d points, want 20000", len(points))
		}
	}
}
