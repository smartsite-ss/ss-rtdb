// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"math"
	"sort"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/codec"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/index"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// Query order values (RangeOptions.Order).
const (
	orderAscending  = "asc"
	orderDescending = "desc"
)

// dayMs is one day in milliseconds; the geometric edge-neighbour search steps by whole days.
const dayMs int64 = 86_400_000

// Aggregate operators (AggregateOptions.Type).
const (
	AggregateAvg   = "avg"
	AggregateSum   = "sum"
	AggregateMin   = "min"
	AggregateMax   = "max"
	AggregateCount = "count"
	AggregateLast  = "last"
)

// Interpolation modes (AtOptions.Mode).
const (
	InterpolationStep   = "step"
	InterpolationLinear = "linear"
)

// validateQueryRange enforces start <= end.
func validateQueryRange(start int64, end int64) error {
	if start > end {
		return rtdberrors.New(rtdberrors.CodeInvalidRange, "Illegal query range: start=%d, end=%d", start, end)
	}
	return nil
}

/* ---------- Block map snapshot ---------- */

// snapshotEntry is a cached block map plus the writer generation it was built at. Blocks are
// append-only, so a snapshot stays valid until the writer commits a new block.
type snapshotEntry struct {
	snapshot   *index.Snapshot
	generation int64
}

// blockSnapshot returns the block map of a database, rebuilding it after new blocks were committed.
// The caller must hold writeMu, which also guards the snapshot map.
func (e *Engine) blockSnapshot(database string) (*index.Snapshot, error) {
	generation := int64(0)
	if context, ok := e.existingDatabase(database); ok {
		generation = context.writer.committedBlocks
	}
	if entry, ok := e.snapshots[database]; ok && entry.generation == generation {
		return entry.snapshot, nil
	}
	snapshot, err := index.Build(e.dataDir, database)
	if err != nil {
		return nil, err
	}
	e.snapshots[database] = &snapshotEntry{snapshot: snapshot, generation: generation}
	return snapshot, nil
}

// metricSnapshotEntry is the metric-name set used by Stats. Unlike the block map it stays valid
// while blocks are appended for metrics that are already known: Stats only needs the metric count.
type metricSnapshotEntry struct {
	metrics    []string
	generation int64
}

// metricSnapshot returns the metric names of one database. The caller must hold writeMu, which
// guards the cache. A new metric name or read-state invalidation rebuilds the set; additional
// blocks of an existing metric do not.
func (e *Engine) metricSnapshot(database string) ([]string, error) {
	generation := int64(0)
	if context, ok := e.existingDatabase(database); ok {
		generation = context.metricGeneration
	}
	if entry, ok := e.metricSnapshots[database]; ok && entry.generation == generation {
		return entry.metrics, nil
	}
	snapshot, err := index.Build(e.dataDir, database)
	if err != nil {
		return nil, err
	}
	metrics := snapshot.Metrics()
	e.metricSnapshots[database] = &metricSnapshotEntry{metrics: metrics, generation: generation}
	return metrics, nil
}

/* ---------- Block decoding ---------- */

// segmentKey identifies a segment inside one database.
type segmentKey struct {
	dateNumber uint32
	sequence   int
}

// blockSource decodes block payloads of one database. It resolves block references to segment files
// once per query and routes decoded blocks through the engine's LRU.
type blockSource struct {
	engine   *Engine
	database string
	segments map[segmentKey]store.SegmentDescriptor
}

func (e *Engine) newBlockSource(database string) (*blockSource, error) {
	segments, err := store.ListSegments(e.dataDir, database)
	if err != nil {
		return nil, err
	}
	byKey := make(map[segmentKey]store.SegmentDescriptor, len(segments))
	for _, descriptor := range segments {
		byKey[segmentKey{dateNumber: descriptor.DateNumber, sequence: descriptor.Sequence}] = descriptor
	}
	return &blockSource{engine: e, database: database, segments: byKey}, nil
}

// decode returns one decoded block, from the cache when possible.
func (s *blockSource) decode(reference store.BlockRef) (index.DecodedBlock, error) {
	key := index.BlockKey{
		Database:   reference.Database,
		DateNumber: reference.DateNumber,
		Sequence:   reference.Sequence,
		Offset:     reference.Offset,
	}
	if block, ok := s.engine.blockCache.Get(key); ok {
		return block, nil
	}
	descriptor, ok := s.segments[segmentKey{dateNumber: reference.DateNumber, sequence: reference.Sequence}]
	if !ok {
		return index.DecodedBlock{}, rtdberrors.New(rtdberrors.CodeCorruptSegment,
			"engine: segment %08d/%03d of %s is missing while its block is indexed",
			reference.DateNumber, reference.Sequence, s.database)
	}
	raw, err := store.ReadBlockBytes(descriptor, reference.Offset, reference.Length)
	if err != nil {
		return index.DecodedBlock{}, err
	}
	header, ok := format.TryParseBlockHeader(raw, 0, len(raw))
	if !ok {
		return index.DecodedBlock{}, rtdberrors.New(rtdberrors.CodeCorruptBlock,
			"engine: block at %s@%d is not a valid block header", descriptor.SegmentPath, reference.Offset)
	}
	timestamps, values, quality, err := format.DecodeBlock(raw, header)
	if err != nil {
		return index.DecodedBlock{}, rtdberrors.Wrap(rtdberrors.CodeCorruptBlock, err,
			"engine: decode block %s@%d (metric %s)", descriptor.SegmentPath, reference.Offset, reference.MetricName)
	}
	block := index.DecodedBlock{Timestamps: timestamps, Values: values, Quality: quality}
	if header.ReceivedMin != nil && header.ReceivedMax != nil {
		block.Received = &types.ReceivedWindow{Min: *header.ReceivedMin, Max: *header.ReceivedMax}
	}
	s.engine.blockCache.Put(key, block)
	return block, nil
}

/* ---------- Iterators ---------- */

// blockIterator walks the blocks of one metric in timestamp order, decoding one block at a time so
// memory is bounded by the largest block instead of the hit point count.
type blockIterator struct {
	source  *blockSource
	blocks  []store.BlockRef
	start   int64
	end     int64
	desc    bool
	visited int

	points     []types.Point
	pointIndex int

	valueType   types.ValueType
	received    types.ReceivedWindow
	hasReceived bool
}

func newBlockIterator(source *blockSource, blocks []store.BlockRef, start int64, end int64, desc bool) *blockIterator {
	return &blockIterator{source: source, blocks: blocks, start: start, end: end, desc: desc}
}

// next returns the next in-range point, loading blocks on demand.
func (it *blockIterator) next() (types.Point, bool, error) {
	for {
		if it.pointIndex < len(it.points) {
			point := it.points[it.pointIndex]
			it.pointIndex++
			return point, true, nil
		}
		if it.visited >= len(it.blocks) {
			return types.Point{}, false, nil
		}
		position := it.visited
		if it.desc {
			position = len(it.blocks) - 1 - it.visited
		}
		it.visited++
		if err := it.load(it.blocks[position]); err != nil {
			return types.Point{}, false, err
		}
	}
}

// load decodes one block and materializes its in-range points in iteration order.
func (it *blockIterator) load(reference store.BlockRef) error {
	block, err := it.source.decode(reference)
	if err != nil {
		return err
	}
	valueType := types.ValueType(block.Values.Type)
	if it.valueType == types.TypeInvalid {
		it.valueType = valueType
	} else if it.valueType != valueType {
		return rtdberrors.New(rtdberrors.CodeTypeMismatch,
			"engine: metric %s has an inconsistent value type: already decoded %s, but a hit block is %s",
			reference.MetricName, it.valueType, valueType)
	}
	if block.Received != nil {
		if !it.hasReceived {
			it.received = *block.Received
			it.hasReceived = true
		} else {
			if block.Received.Min < it.received.Min {
				it.received.Min = block.Received.Min
			}
			if block.Received.Max > it.received.Max {
				it.received.Max = block.Received.Max
			}
		}
	}
	count := len(block.Timestamps)
	points := make([]types.Point, 0, count)
	for step := 0; step < count; step++ {
		position := step
		if it.desc {
			position = count - 1 - step
		}
		timestamp := block.Timestamps[position]
		if !it.desc && timestamp < it.start {
			continue
		}
		if it.desc && timestamp > it.end {
			continue
		}
		if !it.desc && timestamp > it.end {
			break
		}
		if it.desc && timestamp < it.start {
			break
		}
		points = append(points, types.Point{
			Timestamp: timestamp,
			Value:     valueAt(block.Values, position),
			Quality:   qualityAt(block.Quality, position),
		})
	}
	it.points = points
	it.pointIndex = 0
	return nil
}

// valueAt extracts one value from a decoded block payload.
func valueAt(values codec.Values, position int) types.Value {
	switch values.Type {
	case codec.TypeFloat64:
		return types.Float64(values.F64[position])
	case codec.TypeInt64:
		return types.Int64(values.I64[position])
	case codec.TypeBool:
		return types.Bool(values.Bool[position])
	case codec.TypeString:
		return types.Text(values.Str[position])
	default:
		return types.Value{}
	}
}

// qualityAt extracts one quality flag; absent arrays mean every point is Good.
func qualityAt(quality []uint8, position int) uint8 {
	if position < len(quality) {
		return quality[position]
	}
	return qualityGood
}

// mergedIterator merges the segment stream with the unblocked buffered points. Segment points win
// on equal timestamps (Detailed Design §2.7); equal-timestamp duplicates are dropped.
type mergedIterator struct {
	segments *blockIterator

	segmentPoint types.Point
	hasSegment   bool
	segmentsDone bool

	buffered    []types.Point
	bufferIndex int

	desc    bool
	lastTs  int64
	hasLast bool
}

func (m *mergedIterator) advanceSegment() error {
	if m.hasSegment || m.segmentsDone {
		return nil
	}
	point, ok, err := m.segments.next()
	if err != nil {
		return err
	}
	if ok {
		m.segmentPoint = point
		m.hasSegment = true
		return nil
	}
	m.segmentsDone = true
	return nil
}

// next returns the next unique point in timestamp order.
func (m *mergedIterator) next() (types.Point, bool, error) {
	for {
		if err := m.advanceSegment(); err != nil {
			return types.Point{}, false, err
		}
		hasBuffer := m.bufferIndex < len(m.buffered)
		if !m.hasSegment && !hasBuffer {
			return types.Point{}, false, nil
		}
		var point types.Point
		fromSegment := false
		switch {
		case m.hasSegment && hasBuffer:
			buffered := m.buffered[m.bufferIndex]
			if m.desc {
				fromSegment = m.segmentPoint.Timestamp >= buffered.Timestamp
			} else {
				fromSegment = m.segmentPoint.Timestamp <= buffered.Timestamp
			}
		case m.hasSegment:
			fromSegment = true
		}
		if fromSegment {
			point = m.segmentPoint
			m.hasSegment = false
		} else {
			point = m.buffered[m.bufferIndex]
			m.bufferIndex++
		}
		if m.hasLast {
			if m.desc && point.Timestamp >= m.lastTs {
				continue
			}
			if !m.desc && point.Timestamp <= m.lastTs {
				continue
			}
		}
		m.lastTs = point.Timestamp
		m.hasLast = true
		return point, true, nil
	}
}

/* ---------- Engine query primitives ---------- */

// openMergedIterator builds the ascending/descending merge of the segment points and the buffered
// points of one metric. The caller must hold writeMu.
func (e *Engine) openMergedIterator(database string, metric string, start int64, end int64, order string) (*mergedIterator, error) {
	snapshot, err := e.blockSnapshot(database)
	if err != nil {
		return nil, err
	}
	blocks := snapshot.Locate(metric, start, end)
	desc := order == orderDescending
	// The block list stays ascending; the block iterator walks it backwards for a descending scan.
	source, err := e.newBlockSource(database)
	if err != nil {
		return nil, err
	}
	buffered := e.bufferedPointsInRange(database, metric, start, end)
	if desc {
		for left, right := 0, len(buffered)-1; left < right; left, right = left+1, right-1 {
			buffered[left], buffered[right] = buffered[right], buffered[left]
		}
	}
	return &mergedIterator{
		segments: newBlockIterator(source, blocks, start, end, desc),
		buffered: buffered,
		desc:     desc,
	}, nil
}

// bufferedPointsInRange returns a timestamp-ascending copy of a metric's unblocked points within
// the inclusive range.
func (e *Engine) bufferedPointsInRange(database string, metric string, start int64, end int64) []types.Point {
	context, ok := e.existingDatabase(database)
	if !ok {
		return nil
	}
	points := context.writer.bufferedPointsOf(metric)
	if len(points) == 0 {
		return nil
	}
	filtered := make([]types.Point, 0, len(points))
	for _, point := range points {
		if point.Timestamp < start || point.Timestamp > end {
			continue
		}
		filtered = append(filtered, point)
	}
	if len(filtered) == 0 {
		return nil
	}
	sort.SliceStable(filtered, func(left, right int) bool {
		return filtered[left].Timestamp < filtered[right].Timestamp
	})
	return filtered
}

// QueryRange reads a metric range with a count limit and an ascending or descending order. The
// series also carries the aggregated server receive-time window of the visited blocks plus buffered
// points (block/batch granularity).
func (e *Engine) QueryRange(ctx context.Context, database string, metric string, options types.RangeOptions) (types.Series, error) {
	if err := e.ready(ctx); err != nil {
		return types.Series{}, err
	}
	if err := validateQueryRange(options.Start, options.End); err != nil {
		return types.Series{}, err
	}
	limit := options.Limit
	if limit == 0 {
		limit = types.DefaultRangeLimit
	}
	if limit < 0 {
		return types.Series{}, rtdberrors.New(rtdberrors.CodeInvalidRange, "Illegal limit: %d", options.Limit)
	}
	order := options.Order
	if order == "" {
		order = orderAscending
	}
	if order != orderAscending && order != orderDescending {
		return types.Series{}, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"Illegal order: %q (want %q or %q)", options.Order, orderAscending, orderDescending)
	}

	resolved := e.ResolveMetricAlias(database, metric)
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	startedAt := time.Now()
	defer func() { e.recordQueryLatency(time.Since(startedAt)) }()
	iterator, err := e.openMergedIterator(database, resolved, options.Start, options.End, order)
	if err != nil {
		return types.Series{}, err
	}
	points := make([]types.Point, 0, 64)
	for len(points) < limit {
		point, ok, err := iterator.next()
		if err != nil {
			return types.Series{}, err
		}
		if !ok {
			break
		}
		points = append(points, point)
	}
	series := types.Series{Metric: metric, Points: points}
	if iterator.segments.hasReceived {
		window := iterator.segments.received
		series.Received = &window
	}
	if window := e.bufferedReceivedWindow(database, resolved); window != nil {
		if series.Received == nil {
			series.Received = window
		} else {
			if window.Min < series.Received.Min {
				series.Received.Min = window.Min
			}
			if window.Max > series.Received.Max {
				series.Received.Max = window.Max
			}
		}
	}
	return series, nil
}

// bufferedReceivedWindow returns the receive window of a metric's unblocked points.
func (e *Engine) bufferedReceivedWindow(database string, metric string) *types.ReceivedWindow {
	context, ok := e.existingDatabase(database)
	if !ok {
		return nil
	}
	return context.writer.bufferedReceivedWindowOf(metric)
}

// QueryLast returns the latest point at or before `options.Before` (nil = the latest overall).
func (e *Engine) QueryLast(ctx context.Context, database string, metric string, options types.LastOptions) (*types.Point, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	startedAt := time.Now()
	defer func() { e.recordQueryLatency(time.Since(startedAt)) }()
	before := int64(math.MaxInt64)
	if options.Before != nil {
		before = *options.Before
	}
	return e.latestPointAtOrBefore(database, e.ResolveMetricAlias(database, metric), before)
}

// QueryLastMany returns one latest point per metric in request order. A metric without points maps
// to a nil entry instead of failing the whole batch.
func (e *Engine) QueryLastMany(ctx context.Context, database string, metrics []string, options types.LastOptions) ([]types.LastResult, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	if len(metrics) == 0 {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidRange, "QueryLastMany requires at least one metric name")
	}
	if len(metrics) > types.MaxQueryLastMetrics {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"QueryLastMany accepts at most %d metric names per call (got %d)", types.MaxQueryLastMetrics, len(metrics))
	}
	before := int64(math.MaxInt64)
	if options.Before != nil {
		before = *options.Before
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	startedAt := time.Now()
	defer func() { e.recordQueryLatency(time.Since(startedAt)) }()
	results := make([]types.LastResult, len(metrics))
	for index, metric := range metrics {
		point, err := e.latestPointAtOrBefore(database, e.ResolveMetricAlias(database, metric), before)
		if err != nil {
			return nil, err
		}
		results[index] = types.LastResult{Metric: metric, Point: point}
	}
	return results, nil
}

// QueryCount counts the points in a range. Without Exact it sums the indexed point counts of the
// hit blocks plus the buffered points, which is O(blocks); Exact walks the merged cursor.
func (e *Engine) QueryCount(ctx context.Context, database string, metric string, options types.CountOptions) (int64, error) {
	if err := e.ready(ctx); err != nil {
		return 0, err
	}
	if err := validateQueryRange(options.Start, options.End); err != nil {
		return 0, err
	}
	resolved := e.ResolveMetricAlias(database, metric)
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	startedAt := time.Now()
	defer func() { e.recordQueryLatency(time.Since(startedAt)) }()
	if options.Exact {
		iterator, err := e.openMergedIterator(database, resolved, options.Start, options.End, orderAscending)
		if err != nil {
			return 0, err
		}
		count := int64(0)
		for {
			_, ok, err := iterator.next()
			if err != nil {
				return 0, err
			}
			if !ok {
				break
			}
			count++
		}
		return count, nil
	}
	snapshot, err := e.blockSnapshot(database)
	if err != nil {
		return 0, err
	}
	var estimate int64
	for _, block := range snapshot.Locate(resolved, options.Start, options.End) {
		estimate += int64(block.PointCount)
	}
	estimate += int64(len(e.bufferedPointsInRange(database, resolved, options.Start, options.End)))
	return estimate, nil
}

// QueryAggregate computes one aggregate per window `[start + k*windowMs, start + (k+1)*windowMs)`;
// the trailing window is backfilled to its full width. `avg` is the time-weighted average.
func (e *Engine) QueryAggregate(ctx context.Context, database string, metric string, options types.AggregateOptions) ([]types.AggregateWindow, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	if err := validateQueryRange(options.Start, options.End); err != nil {
		return nil, err
	}
	if !validAggregateOperator(options.Type) {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"Unknown aggregate operator: %q (want avg|sum|min|max|count|last)", options.Type)
	}
	if options.WindowMs <= 0 {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"Illegal aggregate window width: windowMs=%d", options.WindowMs)
	}
	windowCount := (options.End-options.Start)/options.WindowMs + 1
	if windowCount > int64(types.MaxAggregateWindows) {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"Aggregate window count exceeds the limit: %d > %d (windowMs=%d)", windowCount, types.MaxAggregateWindows, options.WindowMs)
	}
	lastWindowEnd := options.Start + windowCount*options.WindowMs
	resolved := e.ResolveMetricAlias(database, metric)

	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	startedAt := time.Now()
	defer func() { e.recordQueryLatency(time.Since(startedAt)) }()
	aggregator := newStreamingAggregator(options.Type, metric, options.Start, options.WindowMs, int(windowCount))
	if options.Type == AggregateAvg {
		before, err := e.latestPointAtOrBefore(database, resolved, options.Start-1)
		if err != nil {
			return nil, err
		}
		if before != nil {
			if err := aggregator.feed(*before, false); err != nil {
				return nil, err
			}
		}
	}
	interiorCount := 0
	iterator, err := e.openMergedIterator(database, resolved, options.Start, lastWindowEnd-1, orderAscending)
	if err != nil {
		return nil, err
	}
	for {
		point, ok, err := iterator.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		if err := aggregator.feed(point, true); err != nil {
			return nil, err
		}
		interiorCount++
	}
	if options.Type == AggregateAvg {
		after, err := e.earliestPointAtOrAfter(database, resolved, lastWindowEnd)
		if err != nil {
			return nil, err
		}
		if after != nil {
			if err := aggregator.feed(*after, false); err != nil {
				return nil, err
			}
		}
	} else if interiorCount == 0 {
		// A metric with points outside the range still yields every window (all empty).
		before, err := e.latestPointAtOrBefore(database, resolved, options.Start-1)
		if err != nil {
			return nil, err
		}
		if before != nil {
			if err := aggregator.feed(*before, false); err != nil {
				return nil, err
			}
		}
		if !aggregator.hasPoints() {
			after, err := e.earliestPointAtOrAfter(database, resolved, lastWindowEnd)
			if err != nil {
				return nil, err
			}
			if after != nil {
				if err := aggregator.feed(*after, false); err != nil {
					return nil, err
				}
			}
		}
	}
	if !aggregator.hasPoints() {
		return []types.AggregateWindow{}, nil
	}
	return aggregator.finish(), nil
}

// QueryAt evaluates the value at each requested timestamp. `step` holds the previous value; `linear`
// interpolates between the two real neighbours (f64/i64 only) and extrapolates flat at the edges.
func (e *Engine) QueryAt(ctx context.Context, database string, metric string, options types.AtOptions) ([]types.AtPoint, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	mode := options.Mode
	if mode == "" {
		mode = InterpolationStep
	}
	if mode != InterpolationStep && mode != InterpolationLinear {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidPoint, "Illegal interpolation mode: %q", options.Mode)
	}
	if len(options.Timestamps) == 0 {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidPoint, "QueryAt requires a non-empty timestamps array")
	}
	if len(options.Timestamps) > types.MaxQueryAtTimestamps {
		return nil, rtdberrors.New(rtdberrors.CodeInvalidPoint,
			"QueryAt accepts at most %d timestamps per call (got %d)", types.MaxQueryAtTimestamps, len(options.Timestamps))
	}

	order := make([]int, len(options.Timestamps))
	for index := range order {
		order[index] = index
	}
	sort.SliceStable(order, func(left, right int) bool {
		return options.Timestamps[order[left]] < options.Timestamps[order[right]]
	})
	minTimestamp := options.Timestamps[order[0]]
	maxTimestamp := options.Timestamps[order[len(order)-1]]

	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	startedAt := time.Now()
	defer func() { e.recordQueryLatency(time.Since(startedAt)) }()
	resolved := e.ResolveMetricAlias(database, metric)
	results := make([]types.AtPoint, len(options.Timestamps))
	iterator, err := e.openMergedIterator(database, resolved, minTimestamp, maxTimestamp, orderAscending)
	if err != nil {
		return nil, err
	}
	var nextPoint types.Point
	hasNext := false
	var left *types.Point
	var beforeFirst *types.Point
	beforeFirstFetched := false
	var afterLast *types.Point
	afterLastFetched := false
	valueTypeGateDone := mode != InterpolationLinear

	gate := func(point types.Point) error {
		if valueTypeGateDone {
			return nil
		}
		valueTypeGateDone = true
		valueType := point.Value.Type()
		if valueType != types.TypeFloat64 && valueType != types.TypeInt64 {
			return rtdberrors.New(rtdberrors.CodeTypeMismatch,
				"Interpolation mode 'linear' only supports f64/i64; metric %s is %s", metric, valueType)
		}
		return nil
	}

	for _, request := range order {
		timestamp := options.Timestamps[request]
		for {
			if !hasNext {
				point, ok, err := iterator.next()
				if err != nil {
					return nil, err
				}
				if !ok {
					break
				}
				nextPoint = point
				hasNext = true
			}
			if nextPoint.Timestamp > timestamp {
				break
			}
			if err := gate(nextPoint); err != nil {
				return nil, err
			}
			consumed := nextPoint
			left = &consumed
			hasNext = false
		}
		var right *types.Point
		if hasNext {
			if err := gate(nextPoint); err != nil {
				return nil, err
			}
			rightPoint := nextPoint
			right = &rightPoint
		}
		if left == nil && !beforeFirstFetched {
			beforeFirstFetched = true
			point, err := e.latestPointAtOrBefore(database, resolved, minTimestamp)
			if err != nil {
				return nil, err
			}
			beforeFirst = point
			if point != nil {
				if err := gate(*point); err != nil {
					return nil, err
				}
			}
		}
		if mode == InterpolationLinear && right == nil && !afterLastFetched {
			afterLastFetched = true
			point, err := e.earliestPointAtOrAfter(database, resolved, maxTimestamp)
			if err != nil {
				return nil, err
			}
			afterLast = point
			if point != nil {
				if err := gate(*point); err != nil {
					return nil, err
				}
			}
		}
		result, err := evaluateQueryAtPoint(mode, timestamp, left, right, beforeFirst, afterLast)
		if err != nil {
			return nil, err
		}
		results[request] = result
	}
	return results, nil
}

/* ---------- Edge neighbour lookup ---------- */

// latestPointAtOrBefore returns the latest point at or before `before`, taking the newer of the
// buffered and in-segment points. The segment search expands geometrically over day directories
// instead of scanning the whole history.
func (e *Engine) latestPointAtOrBefore(database string, metric string, before int64) (*types.Point, error) {
	var best *types.Point
	consider := func(point types.Point) {
		if point.Timestamp > before {
			return
		}
		if best == nil || point.Timestamp > best.Timestamp {
			candidate := point
			best = &candidate
		}
	}
	if context, ok := e.existingDatabase(database); ok {
		for _, point := range context.writer.bufferedPointsOf(metric) {
			consider(point)
		}
	}
	days, err := store.ListDayDirectories(e.dataDir, database)
	if err != nil {
		return nil, err
	}
	if len(days) == 0 {
		return best, nil
	}
	earliestDayStart, err := format.TimestampFromDateNumber(days[0])
	if err != nil {
		return nil, err
	}
	latestDayEnd, err := format.NextDayTimestampFromDateNumber(days[len(days)-1])
	if err != nil {
		return nil, err
	}
	latestDayEnd--
	upper := before
	if upper > latestDayEnd {
		upper = latestDayEnd
	}
	if upper < earliestDayStart {
		return best, nil
	}
	snapshot, err := e.blockSnapshot(database)
	if err != nil {
		return nil, err
	}
	spanDays := int64(1)
	for {
		windowStart := upper - spanDays*dayMs
		if windowStart < earliestDayStart {
			windowStart = earliestDayStart
		}
		blocks := snapshot.Locate(metric, windowStart, upper)
		if len(blocks) > 0 {
			minTimestamp := int64(math.MaxInt64)
			for _, block := range blocks {
				if block.TimestampMin < minTimestamp {
					minTimestamp = block.TimestampMin
				}
			}
			point, ok, err := e.firstPointInRange(database, metric, minTimestamp, upper, orderDescending)
			if err != nil {
				return nil, err
			}
			if ok {
				consider(point)
			}
			return best, nil
		}
		if windowStart == earliestDayStart {
			return best, nil
		}
		spanDays *= 8
	}
}

// earliestPointAtOrAfter returns the earliest point at or after `after` (geometric day search, see
// latestPointAtOrBefore).
func (e *Engine) earliestPointAtOrAfter(database string, metric string, after int64) (*types.Point, error) {
	var best *types.Point
	consider := func(point types.Point) {
		if point.Timestamp < after {
			return
		}
		if best == nil || point.Timestamp < best.Timestamp {
			candidate := point
			best = &candidate
		}
	}
	if context, ok := e.existingDatabase(database); ok {
		for _, point := range context.writer.bufferedPointsOf(metric) {
			consider(point)
		}
	}
	days, err := store.ListDayDirectories(e.dataDir, database)
	if err != nil {
		return nil, err
	}
	if len(days) == 0 {
		return best, nil
	}
	earliestDayStart, err := format.TimestampFromDateNumber(days[0])
	if err != nil {
		return nil, err
	}
	latestDayEnd, err := format.NextDayTimestampFromDateNumber(days[len(days)-1])
	if err != nil {
		return nil, err
	}
	latestDayEnd--
	lower := after
	if lower < earliestDayStart {
		lower = earliestDayStart
	}
	if lower > latestDayEnd {
		return best, nil
	}
	snapshot, err := e.blockSnapshot(database)
	if err != nil {
		return nil, err
	}
	spanDays := int64(1)
	for {
		windowEnd := lower + spanDays*dayMs
		if windowEnd > latestDayEnd {
			windowEnd = latestDayEnd
		}
		blocks := snapshot.Locate(metric, lower, windowEnd)
		if len(blocks) > 0 {
			maxTimestamp := int64(math.MinInt64)
			for _, block := range blocks {
				if block.TimestampMax > maxTimestamp {
					maxTimestamp = block.TimestampMax
				}
			}
			if maxTimestamp >= lower {
				point, ok, err := e.firstPointInRange(database, metric, lower, maxTimestamp, orderAscending)
				if err != nil {
					return nil, err
				}
				if ok {
					consider(point)
				}
			}
			return best, nil
		}
		if windowEnd == latestDayEnd {
			return best, nil
		}
		spanDays *= 8
	}
}

// firstPointInRange returns the first point of an ordered scan of [start, end].
func (e *Engine) firstPointInRange(database string, metric string, start int64, end int64, order string) (types.Point, bool, error) {
	iterator, err := e.openMergedIterator(database, metric, start, end, order)
	if err != nil {
		return types.Point{}, false, err
	}
	return iterator.next()
}

/* ---------- Aggregation ---------- */

func validAggregateOperator(operator string) bool {
	switch operator {
	case AggregateAvg, AggregateSum, AggregateMin, AggregateMax, AggregateCount, AggregateLast:
		return true
	default:
		return false
	}
}

// valueToNumber maps a value to a float64 (bool → 0/1; strings are rejected before the call).
func valueToNumber(value types.Value) float64 {
	if f64, ok := value.AsFloat64(); ok {
		return f64
	}
	if i64, ok := value.AsInt64(); ok {
		return float64(i64)
	}
	if boolean, ok := value.AsBool(); ok {
		if boolean {
			return 1
		}
		return 0
	}
	return math.NaN()
}

// compareAggregateValues orders two values of the same metric value type (bool: false < true).
func compareAggregateValues(left types.Value, right types.Value) int {
	leftBool, leftIsBool := left.AsBool()
	rightBool, rightIsBool := right.AsBool()
	if leftIsBool && rightIsBool {
		switch {
		case leftBool == rightBool:
			return 0
		case !leftBool:
			return -1
		default:
			return 1
		}
	}
	leftI64, leftIsI64 := left.AsInt64()
	rightI64, rightIsI64 := right.AsInt64()
	if leftIsI64 && rightIsI64 {
		switch {
		case leftI64 < rightI64:
			return -1
		case leftI64 > rightI64:
			return 1
		default:
			return 0
		}
	}
	leftNumber := valueToNumber(left)
	rightNumber := valueToNumber(right)
	switch {
	case leftNumber < rightNumber:
		return -1
	case leftNumber > rightNumber:
		return 1
	default:
		return 0
	}
}

// assertAggregateSupported enforces the operator x value type matrix (§2.2).
func assertAggregateSupported(operator string, valueType types.ValueType, metric string) error {
	switch operator {
	case AggregateAvg, AggregateSum:
		if valueType != types.TypeFloat64 && valueType != types.TypeInt64 {
			return rtdberrors.New(rtdberrors.CodeTypeMismatch,
				"Aggregate %s only supports f64/i64; metric %s is %s", operator, metric, valueType)
		}
	case AggregateMin, AggregateMax:
		if valueType == types.TypeString {
			return rtdberrors.New(rtdberrors.CodeTypeMismatch,
				"Aggregate %s does not support string; metric %s", operator, metric)
		}
	}
	return nil
}

// windowAccumulator is the running state of one aggregation window.
type windowAccumulator struct {
	count    int
	sum      float64
	min      types.Value
	max      types.Value
	last     types.Value
	hasValue bool
	area     float64
}

func (a *windowAccumulator) addPoint(point types.Point) {
	if !a.hasValue {
		a.min = point.Value
		a.max = point.Value
		a.hasValue = true
	} else {
		if compareAggregateValues(point.Value, a.min) < 0 {
			a.min = point.Value
		}
		if compareAggregateValues(point.Value, a.max) > 0 {
			a.max = point.Value
		}
	}
	a.count++
	a.sum += valueToNumber(point.Value)
	a.last = point.Value
}

// addPairArea adds the trapezoid of one point pair clipped to `[windowStart, windowEnd)`.
func (a *windowAccumulator) addPairArea(left types.Point, right types.Point, windowStart int64, windowEnd int64) {
	segmentStart := left.Timestamp
	if windowStart > segmentStart {
		segmentStart = windowStart
	}
	segmentEnd := right.Timestamp
	if windowEnd < segmentEnd {
		segmentEnd = windowEnd
	}
	if segmentEnd <= segmentStart {
		return
	}
	leftValue := valueToNumber(left.Value)
	rightValue := valueToNumber(right.Value)
	span := right.Timestamp - left.Timestamp
	if span <= 0 {
		a.area += leftValue * float64(segmentEnd-segmentStart)
		return
	}
	ratioStart := float64(segmentStart-left.Timestamp) / float64(span)
	ratioEnd := float64(segmentEnd-left.Timestamp) / float64(span)
	startValue := leftValue + (rightValue-leftValue)*ratioStart
	endValue := leftValue + (rightValue-leftValue)*ratioEnd
	a.area += (startValue + endValue) / 2 * float64(segmentEnd-segmentStart)
}

// streamingAggregator drives one aggregation: points are fed once in ascending order and every
// window is finalized as soon as the first point at or after its end arrives.
type streamingAggregator struct {
	operator     string
	metric       string
	start        int64
	windowMs     int64
	windowCount  int
	accumulators []windowAccumulator
	current      int
	prevPoint    types.Point
	hasPrev      bool
	firstPoint   types.Point
	hasFirst     bool
	lastPoint    types.Point
	hasLast      bool
	fedCount     int
	windows      []types.AggregateWindow
}

func newStreamingAggregator(operator string, metric string, start int64, windowMs int64, windowCount int) *streamingAggregator {
	return &streamingAggregator{
		operator:     operator,
		metric:       metric,
		start:        start,
		windowMs:     windowMs,
		windowCount:  windowCount,
		accumulators: make([]windowAccumulator, windowCount),
		windows:      make([]types.AggregateWindow, 0, windowCount),
	}
}

func (a *streamingAggregator) hasPoints() bool { return a.hasFirst }

// feed consumes one point; `countsAsInterior` is false for the before/after edge neighbours.
func (a *streamingAggregator) feed(point types.Point, countsAsInterior bool) error {
	if !a.hasFirst {
		a.firstPoint = point
		a.hasFirst = true
		if err := assertAggregateSupported(a.operator, point.Value.Type(), a.metric); err != nil {
			return err
		}
	}
	if countsAsInterior {
		index := (point.Timestamp - a.start) / a.windowMs
		if index < 0 {
			index = 0
		}
		if index > int64(a.windowCount-1) {
			index = int64(a.windowCount - 1)
		}
		a.accumulators[index].addPoint(point)
	}
	if a.hasPrev {
		a.distributePair(a.prevPoint, point)
	}
	a.lastPoint = point
	a.hasLast = true
	a.prevPoint = point
	a.hasPrev = true
	a.fedCount++
	a.finalizeUpTo(point.Timestamp)
	return nil
}

// finish finalizes the windows that were never triggered by a later point.
func (a *streamingAggregator) finish() []types.AggregateWindow {
	for a.current < a.windowCount {
		a.finalizeWindow(a.current, false)
		a.current++
	}
	return a.windows
}

func (a *streamingAggregator) distributePair(left types.Point, right types.Point) {
	firstIndex := (left.Timestamp - a.start) / a.windowMs
	if firstIndex < int64(a.current) {
		firstIndex = int64(a.current)
	}
	lastIndex := (right.Timestamp - a.start) / a.windowMs
	if lastIndex > int64(a.windowCount-1) {
		lastIndex = int64(a.windowCount - 1)
	}
	for index := firstIndex; index <= lastIndex; index++ {
		a.accumulators[index].addPairArea(
			left,
			right,
			a.start+index*a.windowMs,
			a.start+(index+1)*a.windowMs,
		)
	}
}

func (a *streamingAggregator) finalizeUpTo(timestamp int64) {
	for a.current < a.windowCount {
		windowEnd := a.start + int64(a.current+1)*a.windowMs
		if windowEnd > timestamp {
			return
		}
		a.finalizeWindow(a.current, true)
		a.current++
	}
}

func (a *streamingAggregator) finalizeWindow(index int, triggeredByPoint bool) {
	accumulator := &a.accumulators[index]
	windowStart := a.start + int64(index)*a.windowMs
	windowEnd := windowStart + a.windowMs
	var value types.Value
	switch a.operator {
	case AggregateCount:
		value = types.Float64(float64(accumulator.count))
	case AggregateAvg:
		value = types.Float64(a.finalizeAvg(accumulator, windowStart, windowEnd, triggeredByPoint))
	case AggregateSum:
		value = types.Float64(accumulator.sum)
	case AggregateMin:
		if accumulator.hasValue {
			value = accumulator.min
		} else {
			value = types.Float64(math.NaN())
		}
	case AggregateMax:
		if accumulator.hasValue {
			value = accumulator.max
		} else {
			value = types.Float64(math.NaN())
		}
	case AggregateLast:
		if accumulator.hasValue {
			value = accumulator.last
		} else {
			value = types.Float64(math.NaN())
		}
	}
	a.windows = append(a.windows, types.AggregateWindow{
		Start: windowStart,
		End:   windowEnd,
		Value: value,
		Count: accumulator.count,
	})
}

// finalizeAvg computes the time-weighted average of one window (NaN when the window has no coverage).
func (a *streamingAggregator) finalizeAvg(accumulator *windowAccumulator, windowStart int64, windowEnd int64, triggeredByPoint bool) float64 {
	if !a.hasFirst || !a.hasLast {
		return math.NaN()
	}
	if windowEnd <= a.firstPoint.Timestamp || windowStart > a.lastPoint.Timestamp {
		return math.NaN()
	}
	if a.fedCount == 1 {
		return valueToNumber(a.firstPoint.Value)
	}
	area := accumulator.area
	// Leading-edge flat extrapolation.
	if windowStart < a.firstPoint.Timestamp {
		edgeEnd := windowEnd
		if a.firstPoint.Timestamp < edgeEnd {
			edgeEnd = a.firstPoint.Timestamp
		}
		if edgeEnd > windowStart {
			area += valueToNumber(a.firstPoint.Value) * float64(edgeEnd-windowStart)
		}
	}
	// Trailing-edge flat extrapolation (suppressed by a trigger point at or after the window end).
	if !triggeredByPoint && windowEnd > a.lastPoint.Timestamp {
		edgeStart := windowStart
		if a.lastPoint.Timestamp > edgeStart {
			edgeStart = a.lastPoint.Timestamp
		}
		if windowEnd > edgeStart {
			area += valueToNumber(a.lastPoint.Value) * float64(windowEnd-edgeStart)
		}
	}
	return area / float64(windowEnd-windowStart)
}

/* ---------- Interpolation ---------- */

// evaluateQueryAtPoint resolves one queryAt request (Interpolation Design §3).
func evaluateQueryAtPoint(mode string, timestamp int64, left *types.Point, right *types.Point, beforeFirst *types.Point, afterLast *types.Point) (types.AtPoint, error) {
	if left != nil && left.Timestamp == timestamp {
		return atPointWithQuality(types.AtPoint{Timestamp: timestamp, Value: left.Value, State: types.AtExact}, left), nil
	}
	if mode == InterpolationStep {
		source := left
		if source == nil {
			source = beforeFirst
		}
		if source == nil {
			return types.AtPoint{Timestamp: timestamp, State: types.AtNoData}, nil
		}
		return atPointWithQuality(types.AtPoint{Timestamp: timestamp, Value: source.Value, State: types.AtExact}, source), nil
	}
	leftNeighbor := left
	if leftNeighbor == nil {
		leftNeighbor = beforeFirst
	}
	rightNeighbor := right
	if rightNeighbor == nil {
		rightNeighbor = afterLast
	}
	if leftNeighbor != nil && rightNeighbor != nil &&
		leftNeighbor.Timestamp < timestamp && timestamp < rightNeighbor.Timestamp {
		leftSeverity := effectiveQualitySeverity(leftNeighbor.Quality)
		rightSeverity := effectiveQualitySeverity(rightNeighbor.Quality)
		reasonSource := leftNeighbor
		if rightSeverity > leftSeverity {
			reasonSource = rightNeighbor
		}
		severity := leftSeverity
		if rightSeverity > severity {
			severity = rightSeverity
		}
		return types.AtPoint{
			Timestamp: timestamp,
			Value:     interpolateQueryAtValue(*leftNeighbor, *rightNeighbor, timestamp),
			State:     types.AtInterpolated,
			Quality:   composeQuality(severity, qualitySourceInterpolated, qualityReasonOf(reasonSource.Quality)),
		}, nil
	}
	if leftNeighbor != nil {
		return atPointWithQuality(types.AtPoint{Timestamp: timestamp, Value: leftNeighbor.Value, State: types.AtExtrapolated}, leftNeighbor), nil
	}
	if rightNeighbor != nil {
		return atPointWithQuality(types.AtPoint{Timestamp: timestamp, Value: rightNeighbor.Value, State: types.AtExtrapolated}, rightNeighbor), nil
	}
	return types.AtPoint{Timestamp: timestamp, State: types.AtNoData}, nil
}

// atPointWithQuality attaches the stored quality unless it is Good (0x00 stays implicit).
func atPointWithQuality(result types.AtPoint, point *types.Point) types.AtPoint {
	if point.Quality != qualityGood {
		result.Quality = point.Quality
	}
	return result
}

// interpolateQueryAtValue linearly interpolates between two real points (i64 stays i64).
// i64 results are rounded half away from zero (math.Round), matching the Node runtime's roundHalfAwayFromZero.
func interpolateQueryAtValue(left types.Point, right types.Point, timestamp int64) types.Value {
	leftValue := valueToNumber(left.Value)
	rightValue := valueToNumber(right.Value)
	span := right.Timestamp - left.Timestamp
	ratio := 0.0
	if span > 0 {
		ratio = float64(timestamp-left.Timestamp) / float64(span)
	}
	value := leftValue + (rightValue-leftValue)*ratio
	_, leftIsI64 := left.Value.AsInt64()
	_, rightIsI64 := right.Value.AsInt64()
	if leftIsI64 && rightIsI64 {
		return types.Int64(int64(math.Round(value)))
	}
	return types.Float64(value)
}
