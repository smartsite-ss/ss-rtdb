// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"math"
	"runtime"
	"sort"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// queryLatencySampleWindow is the number of most recent query latencies kept for the percentiles.
const queryLatencySampleWindow = 1024

// statsCacheTTL bounds how long a today-directory measurement is reused by interleaved status scrapes.
const statsCacheTTL = 1000 * time.Millisecond

// invalidateBytesTodayCache marks the cached today-directory size stale. The caller must hold writeMu.
func (e *Engine) invalidateBytesTodayCache() {
	e.bytesTodayCache.valid = false
}

// DatabaseMetricStats is one metric's stored statistics inside a database.
type DatabaseMetricStats struct {
	Metric string
	// FirstTs / LastTs are 0 for a metric that only exists in the unflushed write buffer.
	FirstTs   int64
	LastTs    int64
	ValueType types.ValueType // TypeInvalid when no block could be probed (buffered-only metric)
	Points    int64
	Blocks    int
	Bytes     int64
}

// DatabaseStats is the per-database runtime snapshot used by the management console.
type DatabaseStats struct {
	Database string
	Metrics  []DatabaseMetricStats
	Points   int64
	FirstTs  int64
	LastTs   int64
	HasRange bool

	Segments int
	Sealed   int
	Active   int

	WALPendingBytes    int64
	OutstandingBatches int

	// RetentionDays is the per-database override (nil = inherit the global default).
	RetentionDays          *int
	EffectiveRetentionDays int
}

// EngineStats is the engine-wide runtime snapshot.
type EngineStats struct {
	UptimeMs  int64
	Databases int
	Metrics   int

	Write WriteStats
	WAL   WALStats

	SegmentsBytesToday int64

	Memory MemoryStats
	Cache  CacheStats
	Query  QueryStats
	Blocks BlockStats
}

// BlockPointBuckets are the upper bounds of the `rtdb_block_points` histogram (points per block
// appended to segment storage). The final `+Inf` bucket is implicit.
var BlockPointBuckets = []int{64, 256, 1024, 4096, 16384, 65536}

// BlockStats reports the sizes of blocks appended to segment storage since engine open.
type BlockStats struct {
	Count     int64
	SumPoints int64
	// Buckets holds cumulative block counts per BlockPointBuckets bound followed by the final
	// `+Inf` bucket (length = len(BlockPointBuckets) + 1; last element equals Count).
	Buckets []int64
	// AvgPoints is the average points per appended block (0 before the first block; 2-decimal rounding).
	AvgPoints float64
}

// WriteStats groups the write-path counters.
type WriteStats struct {
	AcceptedPoints   int64
	BufferedPoints   int64
	DuplicatePoints  int64
	BackfilledPoints int64
	QualityDropped   int64
	PointsPerSecond  float64
}

// WALStats groups the write-ahead-log counters.
type WALStats struct {
	PendingBytes       int64
	OutstandingBatches int
	PendingPoints      int64
	LastFsyncMs        int64
}

// MemoryStats groups the Go runtime memory figures.
type MemoryStats struct {
	HeapAllocBytes uint64
	HeapSysBytes   uint64
	SysBytes       uint64
	Goroutines     int
}

// CacheStats reports the decoded block cache.
type CacheStats struct {
	Bytes int64
}

// QueryStats reports the sampled query latencies (ms).
type QueryStats struct {
	Count int64
	P50Ms float64
	P95Ms float64
	P99Ms float64
	MaxMs float64
}

// recordQueryLatency keeps one successful query's latency in the ring window.
func (e *Engine) recordQueryLatency(duration time.Duration) {
	sample := float64(duration.Microseconds()) / 1000
	e.statsMu.Lock()
	e.queryCount++
	e.querySamples = append(e.querySamples, sample)
	if len(e.querySamples) > queryLatencySampleWindow {
		e.querySamples = e.querySamples[1:]
	}
	e.statsMu.Unlock()
}

// DatabaseStats returns the index/WAL/retention snapshot of one database. No block payload is
// decoded (the value type comes from the header probe), so the cost is O(segments + blocks).
func (e *Engine) DatabaseStats(ctx context.Context, database string) (DatabaseStats, error) {
	if err := e.ready(ctx); err != nil {
		return DatabaseStats{}, err
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()

	snapshot, err := e.blockSnapshot(database)
	if err != nil {
		return DatabaseStats{}, err
	}
	stats := DatabaseStats{Database: database, Metrics: make([]DatabaseMetricStats, 0, 16)}
	byMetric := make(map[string]*DatabaseMetricStats, 16)
	for _, metric := range snapshot.Metrics() {
		blocks := snapshot.BlocksOf(metric)
		entry := DatabaseMetricStats{
			Metric:    metric,
			FirstTs:   blocks[0].TimestampMin,
			LastTs:    blocks[0].TimestampMax,
			ValueType: types.ValueType(blocks[0].ValueType),
		}
		for _, block := range blocks {
			entry.Points += int64(block.PointCount)
			entry.Blocks++
			entry.Bytes += int64(block.Length)
			if block.TimestampMin < entry.FirstTs {
				entry.FirstTs = block.TimestampMin
			}
			if block.TimestampMax > entry.LastTs {
				entry.LastTs = block.TimestampMax
			}
		}
		byMetric[metric] = &entry
	}
	// A metric that is written but not flushed yet has no block; still list it so the console does
	// not lose it for a few seconds (counts stay 0 until the block lands).
	bufferedNames := make([]string, 0, 8)
	if context, ok := e.existingDatabase(database); ok {
		bufferedNames = context.writer.bufferedMetricNames()
	}
	for _, metric := range bufferedNames {
		if _, ok := byMetric[metric]; ok {
			continue
		}
		byMetric[metric] = &DatabaseMetricStats{Metric: metric, ValueType: types.TypeInvalid}
	}
	names := make([]string, 0, len(byMetric))
	for metric := range byMetric {
		names = append(names, metric)
	}
	sort.Strings(names)
	for _, metric := range names {
		entry := *byMetric[metric]
		stats.Metrics = append(stats.Metrics, entry)
		stats.Points += entry.Points
		if entry.Points == 0 {
			continue
		}
		if !stats.HasRange || entry.FirstTs < stats.FirstTs {
			stats.FirstTs = entry.FirstTs
		}
		if !stats.HasRange || entry.LastTs > stats.LastTs {
			stats.LastTs = entry.LastTs
		}
		stats.HasRange = true
	}

	segments, err := e.segmentCounts(database)
	if err != nil {
		return DatabaseStats{}, err
	}
	stats.Segments = segments.total
	stats.Sealed = segments.sealed
	stats.Active = segments.total - segments.sealed
	if context, ok := e.existingDatabase(database); ok {
		stats.WALPendingBytes = context.wal.PendingBytes()
		stats.OutstandingBatches = len(context.wal.OutstandingBatchIDs())
		if context.hasRetentionOverride {
			override := context.retentionDays
			stats.RetentionDays = &override
		}
		stats.EffectiveRetentionDays = e.effectiveRetentionDays(context)
	} else {
		stats.EffectiveRetentionDays = e.options.RetentionDays
	}
	return stats, nil
}

// segmentCount reports how many segment files a database holds and how many are sealed.
type segmentCount struct {
	total  int
	sealed int
}

func (e *Engine) segmentCounts(database string) (segmentCount, error) {
	segments, err := store.ListSegments(e.dataDir, database)
	if err != nil {
		return segmentCount{}, err
	}
	count := segmentCount{total: len(segments)}
	for _, segment := range segments {
		if segment.Sealed {
			count.sealed++
		}
	}
	return count, nil
}

// Stats returns the engine-wide runtime snapshot (counters, WAL state, cache, memory and query
// percentiles).
func (e *Engine) Stats(ctx context.Context) (EngineStats, error) {
	if err := e.ready(ctx); err != nil {
		return EngineStats{}, err
	}
	databases, err := e.ListDatabases(ctx)
	if err != nil {
		return EngineStats{}, err
	}
	stats := EngineStats{Databases: len(databases)}

	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	metrics := 0
	var bufferedPoints int64
	var walPendingBytes int64
	var outstandingBatches int
	var walLastFsyncMs int64
	var replayedBackfilled int64
	for _, database := range databases {
		metricNames, err := e.metricSnapshot(database)
		if err != nil {
			return EngineStats{}, err
		}
		seen := make(map[string]struct{}, len(metricNames)+8)
		for _, metric := range metricNames {
			seen[metric] = struct{}{}
		}
		metrics += len(metricNames)
		if context, ok := e.existingDatabase(database); ok {
			for _, metric := range context.writer.bufferedMetricNames() {
				if _, ok := seen[metric]; ok {
					continue
				}
				metrics++
			}
			bufferedPoints += int64(context.writer.pendingPoints)
			replayedBackfilled += context.backfilledPoints
			walPendingBytes += context.wal.PendingBytes()
			outstandingBatches += len(context.wal.OutstandingBatchIDs())
			if fsyncMs := context.wal.LastFsyncMs(); fsyncMs > walLastFsyncMs {
				walLastFsyncMs = fsyncMs
			}
		}
	}

	nowMs := time.Now().UnixMilli()
	today := format.DateNumberFromTimestamp(nowMs)
	cache := &e.bytesTodayCache
	if !cache.valid || cache.dateNumber != today || nowMs-cache.atMs > int64(statsCacheTTL/time.Millisecond) {
		var bytesToday int64
		for _, database := range databases {
			measured, err := retention.MeasureDirectory(retention.DayDirectoryPath(e.dataDir, database, today))
			if err != nil {
				return EngineStats{}, err
			}
			bytesToday += measured.TotalBytes
		}
		cache.dateNumber = today
		cache.atMs = nowMs
		cache.value = bytesToday
		cache.valid = true
	}
	bytesToday := cache.value

	stats.Metrics = metrics
	stats.Write = WriteStats{
		AcceptedPoints:   e.acceptedPoints,
		BufferedPoints:   bufferedPoints,
		DuplicatePoints:  e.duplicatePoints,
		BackfilledPoints: e.backfilledPoints + replayedBackfilled,
		QualityDropped:   e.qualityDroppedPoints,
		PointsPerSecond:  e.sessionPointsPerSecond(),
	}
	stats.WAL = WALStats{
		PendingBytes:       walPendingBytes,
		OutstandingBatches: outstandingBatches,
		PendingPoints:      bufferedPoints,
		LastFsyncMs:        walLastFsyncMs,
	}
	stats.SegmentsBytesToday = bytesToday

	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	stats.Memory = MemoryStats{
		HeapAllocBytes: memory.HeapAlloc,
		HeapSysBytes:   memory.HeapSys,
		SysBytes:       memory.Sys,
		Goroutines:     runtime.NumGoroutine(),
	}
	stats.Cache = CacheStats{Bytes: e.blockCache.Bytes()}
	stats.Query = e.queryStats()
	stats.Blocks = e.blockStats()
	stats.UptimeMs = time.Now().UnixMilli() - e.openedAt
	return stats, nil
}

// recordBlockAppended records one block appended to a segment for the block-size stats. The caller
// holds writeMu.
func (e *Engine) recordBlockAppended(pointCount int) {
	e.blockAppendedCount++
	e.blockPointSum += int64(pointCount)
	bucket := len(BlockPointBuckets)
	for index, bound := range BlockPointBuckets {
		if pointCount <= bound {
			bucket = index
			break
		}
	}
	if len(e.blockBucketCounts) != len(BlockPointBuckets)+1 {
		e.blockBucketCounts = make([]int64, len(BlockPointBuckets)+1)
	}
	e.blockBucketCounts[bucket]++
}

// blockStats builds the cumulative block-size snapshot. The caller holds writeMu.
func (e *Engine) blockStats() BlockStats {
	buckets := make([]int64, len(BlockPointBuckets)+1)
	running := int64(0)
	for index := range buckets {
		if index < len(e.blockBucketCounts) {
			running += e.blockBucketCounts[index]
		}
		buckets[index] = running
	}
	avgPoints := 0.0
	if e.blockAppendedCount > 0 {
		avgPoints = math.Round(float64(e.blockPointSum)/float64(e.blockAppendedCount)*100) / 100
	}
	return BlockStats{
		Count:     e.blockAppendedCount,
		SumPoints: e.blockPointSum,
		Buckets:   buckets,
		AvgPoints: avgPoints,
	}
}

// queryStats reports the sampled latency percentiles.
func (e *Engine) queryStats() QueryStats {
	e.statsMu.Lock()
	samples := make([]float64, len(e.querySamples))
	copy(samples, e.querySamples)
	count := e.queryCount
	e.statsMu.Unlock()
	sort.Float64s(samples)
	stats := QueryStats{Count: count}
	if len(samples) == 0 {
		return stats
	}
	stats.P50Ms = quantileOfSorted(samples, 0.5)
	stats.P95Ms = quantileOfSorted(samples, 0.95)
	stats.P99Ms = quantileOfSorted(samples, 0.99)
	stats.MaxMs = samples[len(samples)-1]
	return stats
}

// quantileOfSorted returns the nearest-rank quantile of an ascending slice.
func quantileOfSorted(sorted []float64, quantile float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := math.Ceil(quantile * float64(len(sorted)))
	index := int(rank) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

// sessionPointsPerSecond is the average accepted points per second since the first write.
func (e *Engine) sessionPointsPerSecond() float64 {
	if e.firstWriteEpochMs == 0 {
		return 0
	}
	elapsedMs := time.Now().UnixMilli() - e.firstWriteEpochMs
	if elapsedMs <= 0 {
		return 0
	}
	return float64(math.Round(float64(e.acceptedPoints) / float64(elapsedMs) * 1000))
}
