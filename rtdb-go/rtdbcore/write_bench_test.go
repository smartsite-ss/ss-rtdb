// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"fmt"
	"testing"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// benchBatchPoints builds a deterministic batch shaped like the dual-runtime workload: metricCount
// metrics, each with pointsPerMetric float64 points one second apart on the same day.
func benchBatchPoints(metricCount int, pointsPerMetric int) []types.WritePoint {
	const baseTimestamp = int64(1768435200000) // 2026-01-15T00:00:00Z
	points := make([]types.WritePoint, 0, metricCount*pointsPerMetric)
	for metric := 0; metric < metricCount; metric++ {
		name := fmt.Sprintf("bench.m%03d", metric)
		for index := 0; index < pointsPerMetric; index++ {
			points = append(points, types.WritePoint{
				Metric: name,
				Point: types.Point{
					Timestamp: baseTimestamp + int64(index)*1000,
					Value:     types.Float64(float64(index%97) * 1.5),
				},
			})
		}
	}
	return points
}

// BenchmarkEngineWriteBatch measures the full engine write path (validation, dedupe, WAL append,
// buffer, block formation) for a 20k-point batch, with the WAL group fsync both on and off. The
// difference between the two sub-benchmarks is the fsync share; `go test -bench` with `-cpuprofile`
// attributes the rest to JSON/WAL encoding, WAL writes and segment appends.
func BenchmarkEngineWriteBatch(b *testing.B) {
	points := benchBatchPoints(120, 167)
	for _, policy := range []FsyncPolicy{FsyncPolicyWAL, FsyncPolicyNone} {
		b.Run(string(policy), func(b *testing.B) {
			options := DefaultOptions(b.TempDir())
			options.FsyncPolicy = policy
			// One benchmark iteration appends a full 20k batch; raise the backpressure watermark so the
			// profile shows the write path instead of the rate limiter.
			options.MaxPendingPoints = 10_000_000
			engine, err := Open(context.Background(), options)
			if err != nil {
				b.Fatalf("open engine: %v", err)
			}
			b.Cleanup(func() {
				if err := engine.Close(context.Background()); err != nil {
					b.Fatalf("close engine: %v", err)
				}
			})
			b.ReportAllocs()
			b.SetBytes(int64(len(points)))
			b.ResetTimer()
			for index := 0; index < b.N; index++ {
				if _, err := engine.WriteBatch(context.Background(), "bench", points); err != nil {
					b.Fatalf("write batch: %v", err)
				}
			}
		})
	}
}
