// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"fmt"
	"testing"
)

// benchPoints builds a deterministic 20k-point batch shaped like the dual-runtime workload.
func benchPoints(b *testing.B, count int) []Point {
	b.Helper()
	const baseTimestamp = int64(1768435200000) // 2026-01-15T00:00:00Z
	points := make([]Point, 0, count)
	for index := 0; index < count; index++ {
		metric := index / 167
		points = append(points, Point{
			MetricName: fmt.Sprintf("bench.m%03d", metric),
			Timestamp:  baseTimestamp + int64(index%167)*1000,
			Value:      float64(index%97) * 1.5,
		})
	}
	return points
}

// BenchmarkEncodeLine isolates the JSONL encoding of one point (no I/O).
func BenchmarkEncodeLine(b *testing.B) {
	points := benchPoints(b, 20_000)
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		point := points[index%len(points)]
		if _, err := encodeLine(point); err != nil {
			b.Fatalf("encode line: %v", err)
		}
	}
}

// BenchmarkAppend measures one 20k-point WAL append with and without the group fsync.
func BenchmarkAppend(b *testing.B) {
	for _, fsyncNone := range []bool{false, true} {
		name := "fsync"
		if fsyncNone {
			name = "nofsync"
		}
		b.Run(name, func(b *testing.B) {
			points := benchPoints(b, 20_000)
			b.ReportAllocs()
			b.ResetTimer()
			for index := 0; index < b.N; index++ {
				b.StopTimer()
				log, err := Open(Options{DataDir: b.TempDir(), Database: "bench", FsyncNone: fsyncNone})
				if err != nil {
					b.Fatalf("open wal: %v", err)
				}
				b.StartTimer()
				if _, err := log.Append(points); err != nil {
					b.Fatalf("append: %v", err)
				}
				b.StopTimer()
				if err := log.Close(); err != nil {
					b.Fatalf("close wal: %v", err)
				}
			}
		})
	}
}
