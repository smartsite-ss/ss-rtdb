// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"math"
	"sort"
	"time"
	"unicode/utf8"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/codec"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// writer is one database's data plane: validation, value type locking, the in-memory buffer, block
// formation and segment appends (Detailed Design §7). It is not safe for concurrent use; the engine
// serializes all calls with its write mutex.
type writer struct {
	database          string
	appender          *store.Appender
	blockTargetPoints int
	blockMinPoints    int
	maxBufferBytes    int64
	maxPendingPoints  int
	fsyncSegments     bool
	receivedTime      bool
	formatVersion     uint16

	// onBlockAppended is invoked once for every block appended to a segment with its point count
	// (engine observability for the block-size stats).
	onBlockAppended func(pointCount int)

	buffers          map[string]*metricBuffer
	lockedValueTypes map[string]types.ValueType
	appendedByMetric map[string]int64
	pendingPoints    int
	pendingBytes     int64
	blocksSinceSync  int
	committedBlocks  int64
	latestSeenDay    uint32
	// highWater tracks the highest accepted timestamp per metric (session-scoped). A point strictly
	// earlier than this mark is a backfilled point: its block sets BlockFlagBackfill and the segment
	// header sets SegmentFlagHasBackfillBlock.
	highWater map[string]int64

	// stagedBlocks and stagedTruncations hold one flush's encoded blocks and the buffer heads those
	// blocks consume. A flush encodes first and appends afterwards in data-day order (see flushStaged).
	stagedBlocks      []stagedBlock
	stagedTruncations []stagedTruncation
}

// stagedBlock is one encoded block waiting for its append slot.
type stagedBlock struct {
	day    uint32
	block  store.EncodedBlock
	points int
}

// stagedTruncation records the buffer head consumed by one metric's staged blocks. It is applied after
// every block of the flush has reached the segment, so a failed append leaves the points buffered.
type stagedTruncation struct {
	buffer   *metricBuffer
	points   int
	released int64
}

// metricBuffer is one metric's unblocked points as parallel columns (same layout as the reference
// writer: timestamps, per-type values and quality flags).
type metricBuffer struct {
	metric     string
	valueType  types.ValueType
	timestamps []int64
	f64        []float64
	i64        []int64
	bools      []bool
	strs       []string
	qualities  []uint8
	backfilled []bool
	bytes      int64

	receivedMin int64
	receivedMax int64
	hasReceived bool
}

func newWriter(database string, options Options, appender *store.Appender) *writer {
	return &writer{
		database:          database,
		appender:          appender,
		blockTargetPoints: options.BlockTargetPoints,
		blockMinPoints:    options.BlockMinPoints,
		maxBufferBytes:    options.MaxBufferBytes,
		maxPendingPoints:  options.MaxPendingPoints,
		fsyncSegments:     options.FsyncPolicy == FsyncPolicyWAL,
		receivedTime:      options.receivedTimeEnabled(),
		formatVersion:     options.FormatVersion,
		buffers:           make(map[string]*metricBuffer),
		lockedValueTypes:  make(map[string]types.ValueType),
		appendedByMetric:  make(map[string]int64),
		highWater:         make(map[string]int64),
	}
}

// checkBatch validates a whole batch without changing any state: metric naming, value ranges,
// in-batch type consistency, the metric type locks and both backpressure watermarks.
func (w *writer) checkBatch(points []types.WritePoint) (map[string]types.ValueType, int64, error) {
	batchTypes := make(map[string]types.ValueType, 8)
	batchBytes := int64(0)
	for index := range points {
		point := &points[index]
		valueType, err := validateWritePoint(point, index)
		if err != nil {
			return nil, 0, err
		}
		batchBytes += pointCostBytes(valueType, point.Value)
		existing, ok := batchTypes[point.Metric]
		if !ok {
			batchTypes[point.Metric] = valueType
			continue
		}
		if existing != valueType {
			return nil, 0, rtdberrors.New(rtdberrors.CodeTypeMismatch,
				"metric %s has an inconsistent value type within the same batch: %s and %s (index=%d)",
				point.Metric, existing, valueType, index)
		}
	}
	for metric, valueType := range batchTypes {
		locked, ok := w.lockedValueTypes[metric]
		if ok && locked != valueType {
			return nil, 0, rtdberrors.New(rtdberrors.CodeTypeMismatch,
				"metric %s is locked on first write to %s, this write is %s", metric, locked, valueType)
		}
	}
	if projected := w.pendingPoints + len(points); projected > w.maxPendingPoints {
		return nil, 0, rtdberrors.New(rtdberrors.CodeRateLimited,
			"unflushed point count watermark exceeded: pending=%d, batch=%d, maxPendingPoints=%d",
			w.pendingPoints, len(points), w.maxPendingPoints)
	}
	if projected := w.pendingBytes + batchBytes; projected > w.maxBufferBytes {
		return nil, 0, rtdberrors.New(rtdberrors.CodeRateLimited,
			"unblocked point memory watermark exceeded: pendingBytes=%d, batchBytes=%d, maxBufferBytes=%d",
			w.pendingBytes, batchBytes, w.maxBufferBytes)
	}
	return batchTypes, batchBytes, nil
}

// append buffers a validated batch and forms blocks for the metrics it touched. Validation and
// backpressure run again so a direct call cannot skip them; a rejection leaves the buffer untouched.
// It returns the accepted point count and how many of those points were out-of-order backfill points.
func (w *writer) append(points []types.WritePoint) (int, int, error) {
	if len(points) == 0 {
		return 0, 0, nil
	}
	batchTypes, _, err := w.checkBatch(points)
	if err != nil {
		return 0, 0, err
	}

	firstDay := format.DateNumberFromTimestamp(points[0].Timestamp)
	lastDay := format.DateNumberFromTimestamp(points[len(points)-1].Timestamp)
	if w.latestSeenDay != 0 && firstDay > w.latestSeenDay {
		// Cross-day: the previous day's buffer must reach disk first so day directories stay intact.
		if _, err := w.flushAllLocked(); err != nil {
			return 0, 0, err
		}
	}
	if w.latestSeenDay == 0 || lastDay > w.latestSeenDay {
		w.latestSeenDay = lastDay
	}

	receivedAt := time.Now().UnixMilli()
	backfilledCount := 0
	for index := range points {
		point := &points[index]
		buffer, err := w.requireBuffer(point.Metric, batchTypes[point.Metric])
		if err != nil {
			return 0, 0, err
		}
		highWater, seen := w.highWater[point.Metric]
		backfilled := seen && point.Timestamp < highWater
		if backfilled {
			backfilledCount++
		}
		if !seen || point.Timestamp > highWater {
			w.highWater[point.Metric] = point.Timestamp
		}
		buffer.push(point, receivedAt, backfilled)
		w.pendingPoints++
		w.pendingBytes += pointCostBytes(buffer.valueType, point.Value)
	}
	for metric := range batchTypes {
		if buffer, ok := w.buffers[metric]; ok {
			if err := w.drainBuffer(buffer, false); err != nil {
				w.discardStaged()
				return 0, 0, err
			}
		}
	}
	if err := w.flushStaged(); err != nil {
		return 0, 0, err
	}
	if err := w.syncIfNeeded(); err != nil {
		return 0, 0, err
	}
	return len(points), backfilledCount, nil
}

// flushReady forms blocks for metrics that reached blockMinPoints (the periodic fallback trigger).
func (w *writer) flushReady() (int, error) {
	metrics := make([]string, 0, len(w.buffers))
	for metric, buffer := range w.buffers {
		if len(buffer.timestamps) >= w.blockMinPoints {
			metrics = append(metrics, metric)
		}
	}
	sort.Strings(metrics)
	flushed := 0
	for _, metric := range metrics {
		buffer, ok := w.buffers[metric]
		if !ok || len(buffer.timestamps) < w.blockMinPoints {
			continue
		}
		flushed += len(buffer.timestamps)
		if err := w.drainBuffer(buffer, true); err != nil {
			w.discardStaged()
			return flushed, err
		}
	}
	if err := w.flushStaged(); err != nil {
		return flushed, err
	}
	if err := w.syncIfNeeded(); err != nil {
		return flushed, err
	}
	return flushed, nil
}

// flushMetricsForced drains the given metrics regardless of blockMinPoints. The engine uses it to break
// a stalled WAL safe point: a metric that stopped reporting keeps a tail below the block minimum, and
// that tail would otherwise pin the FIFO head (and every WAL byte written after it) forever.
func (w *writer) flushMetricsForced(metrics []string) (int, error) {
	flushed := 0
	for _, metric := range metrics {
		buffer, ok := w.buffers[metric]
		if !ok || len(buffer.timestamps) == 0 {
			continue
		}
		flushed += len(buffer.timestamps)
		if err := w.drainBuffer(buffer, true); err != nil {
			w.discardStaged()
			return flushed, err
		}
	}
	if err := w.flushStaged(); err != nil {
		return flushed, err
	}
	if err := w.syncIfNeeded(); err != nil {
		return flushed, err
	}
	return flushed, nil
}

// flushAll forms blocks for every buffered metric (cross-day, fallback and close paths).
func (w *writer) flushAll() (int, error) {
	return w.flushAllLocked()
}

func (w *writer) flushAllLocked() (int, error) {
	metrics := make([]string, 0, len(w.buffers))
	for metric := range w.buffers {
		metrics = append(metrics, metric)
	}
	sort.Strings(metrics)
	flushed := 0
	for _, metric := range metrics {
		buffer, ok := w.buffers[metric]
		if !ok {
			continue
		}
		flushed += len(buffer.timestamps)
		if err := w.drainBuffer(buffer, true); err != nil {
			w.discardStaged()
			return flushed, err
		}
	}
	if err := w.flushStaged(); err != nil {
		return flushed, err
	}
	if err := w.syncIfNeeded(); err != nil {
		return flushed, err
	}
	return flushed, nil
}

// close flushes every buffer and seals the active segment.
func (w *writer) close() error {
	if _, err := w.flushAllLocked(); err != nil {
		return err
	}
	return w.appender.Close()
}

func (w *writer) syncIfNeeded() error {
	if !w.fsyncSegments || w.blocksSinceSync == 0 {
		return nil
	}
	w.blocksSinceSync = 0
	return w.appender.Sync()
}

func (w *writer) requireBuffer(metric string, valueType types.ValueType) (*metricBuffer, error) {
	if buffer, ok := w.buffers[metric]; ok {
		return buffer, nil
	}
	if _, locked := w.lockedValueTypes[metric]; !locked {
		w.lockedValueTypes[metric] = valueType
	}
	buffer := &metricBuffer{metric: metric, valueType: valueType}
	w.buffers[metric] = buffer
	return buffer, nil
}

// drainBuffer stages blocks for the buffered head points. With drainAll=false only full target blocks
// are staged (primary trigger); with drainAll=true the buffer is emptied. The buffer head is truncated
// later, once every staged block of the flush reached the segment (see flushStaged).
func (w *writer) drainBuffer(buffer *metricBuffer, drainAll bool) error {
	total := len(buffer.timestamps)
	consumed := 0
	released := int64(0)
	for consumed < total {
		remaining := total - consumed
		if !drainAll && remaining < w.blockTargetPoints {
			break
		}
		count := w.blockTargetPoints
		if count > remaining {
			count = remaining
		}
		releasedForBlock, err := w.stageBlock(buffer, consumed, count)
		if err != nil {
			return err
		}
		consumed += count
		released += releasedForBlock
	}
	if consumed > 0 {
		w.stagedTruncations = append(w.stagedTruncations, stagedTruncation{
			buffer:   buffer,
			points:   consumed,
			released: released,
		})
	}
	return nil
}

// flushStaged appends the blocks staged by one flush in data-day order, then truncates the buffer heads
// they cover and releases the corresponding watermark bytes.
//
// Ordering matters at a day boundary: a block never spans days, so a flush whose buffers hold both the
// ending and the new day produces one block per day and per metric. Appending them metric by metric
// seals the active segment on every single block — one tiny single-block segment per metric in each day
// directory, once per flush. Appending all older-day blocks first and all newer-day blocks last reduces
// that to one roll per day transition.
//
// Every block is encoded before the first append, so an encoding failure leaves all buffers untouched.
// A failed append leaves the remaining heads buffered (the WAL still covers them, so the next flush
// re-encodes them); the blocks already appended in the same call stay on disk, which can duplicate those
// points until the caller surfaces the I/O error.
func (w *writer) flushStaged() error {
	blocks := w.stagedBlocks
	truncations := w.stagedTruncations
	w.stagedBlocks, w.stagedTruncations = nil, nil
	if len(blocks) > 1 {
		sort.SliceStable(blocks, func(left, right int) bool { return blocks[left].day < blocks[right].day })
	}
	for _, item := range blocks {
		if _, err := w.appender.AppendBlock(item.block); err != nil {
			return err
		}
		w.blocksSinceSync++
		w.committedBlocks++
		w.appendedByMetric[item.block.Entry.MetricName] += int64(item.points)
		if w.onBlockAppended != nil {
			w.onBlockAppended(item.points)
		}
	}
	for _, truncation := range truncations {
		buffer := truncation.buffer
		buffer.bytes -= truncation.released
		w.pendingBytes -= truncation.released
		w.pendingPoints -= truncation.points
		buffer.truncateHead(truncation.points)
		if len(buffer.timestamps) == 0 {
			delete(w.buffers, buffer.metric)
		}
	}
	return nil
}

// discardStaged drops the blocks a flush staged before it failed to encode the rest. Nothing was
// appended and no buffer head was truncated, so every point stays buffered for the next flush.
func (w *writer) discardStaged() {
	w.stagedBlocks = nil
	w.stagedTruncations = nil
}

// stageBlock encodes the `count` points at `offset` (split by data day, stably sorted by timestamp) into
// staged blocks and reports the watermark bytes the points occupy.
func (w *writer) stageBlock(buffer *metricBuffer, offset int, count int) (int64, error) {
	end := offset + count
	timestamps := buffer.timestamps[offset:end]
	qualities := buffer.qualities[offset:end]
	f64 := buffer.f64
	i64 := buffer.i64
	bools := buffer.bools
	strs := buffer.strs
	switch buffer.valueType {
	case types.TypeFloat64:
		f64 = buffer.f64[offset:end]
	case types.TypeInt64:
		i64 = buffer.i64[offset:end]
	case types.TypeBool:
		bools = buffer.bools[offset:end]
	case types.TypeString:
		strs = buffer.strs[offset:end]
	}

	released := int64(0)
	for index := offset; index < end; index++ {
		released += pointCostAt(buffer, index)
	}

	groups := groupIndicesByDay(timestamps)
	for _, indices := range groups {
		dayTimestamps := make([]int64, len(indices))
		dayQualities := make([]uint8, len(indices))
		backfill := false
		for position, source := range indices {
			dayTimestamps[position] = timestamps[source]
			dayQualities[position] = qualities[source]
			if buffer.backfilled[offset+source] {
				backfill = true
			}
		}
		values := codecValuesAt(buffer.valueType, f64, i64, bools, strs, indices)

		ordered := sortIndicesByTimestamp(dayTimestamps)
		sortedTimestamps := make([]int64, len(ordered))
		sortedQualities := make([]uint8, len(ordered))
		for position, source := range ordered {
			sortedTimestamps[position] = dayTimestamps[source]
			sortedQualities[position] = dayQualities[source]
		}
		values = reorderCodecValues(values, ordered)

		var quality []uint8
		for _, value := range sortedQualities {
			if value != 0 {
				quality = sortedQualities
				break
			}
		}
		var receivedMinPtr, receivedMaxPtr *int64
		if w.receivedTime {
			receivedMin := buffer.receivedMin
			receivedMax := buffer.receivedMax
			receivedMinPtr = &receivedMin
			receivedMaxPtr = &receivedMax
		}
		encoded, err := store.EncodeBlockVersion(store.Block{
			MetricName:  buffer.metric,
			ValueType:   codecType(buffer.valueType),
			Timestamps:  sortedTimestamps,
			Values:      values,
			Quality:     quality,
			Backfill:    backfill,
			ReceivedMin: receivedMinPtr,
			ReceivedMax: receivedMaxPtr,
		}, w.formatVersion)
		if err != nil {
			return released, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: encode block for metric %s", buffer.metric)
		}
		w.stagedBlocks = append(w.stagedBlocks, stagedBlock{
			day:    format.DateNumberFromTimestamp(encoded.Entry.TimestampMin),
			block:  encoded,
			points: len(indices),
		})
	}
	return released, nil
}

// push appends one point to the buffer columns.
func (b *metricBuffer) push(point *types.WritePoint, receivedAt int64, backfilled bool) {
	b.timestamps = append(b.timestamps, point.Timestamp)
	b.qualities = append(b.qualities, point.Quality)
	b.backfilled = append(b.backfilled, backfilled)
	switch b.valueType {
	case types.TypeFloat64:
		value, _ := point.Value.AsFloat64()
		b.f64 = append(b.f64, value)
	case types.TypeInt64:
		value, _ := point.Value.AsInt64()
		b.i64 = append(b.i64, value)
	case types.TypeBool:
		value, _ := point.Value.AsBool()
		b.bools = append(b.bools, value)
	case types.TypeString:
		value, _ := point.Value.AsString()
		b.strs = append(b.strs, value)
	}
	b.bytes += pointCostBytes(b.valueType, point.Value)
	if !b.hasReceived {
		b.receivedMin = receivedAt
		b.hasReceived = true
	}
	b.receivedMax = receivedAt
}

// truncateHead drops the first count points from every column.
func (b *metricBuffer) truncateHead(count int) {
	b.timestamps = b.timestamps[count:]
	b.qualities = b.qualities[count:]
	b.backfilled = b.backfilled[count:]
	switch b.valueType {
	case types.TypeFloat64:
		b.f64 = b.f64[count:]
	case types.TypeInt64:
		b.i64 = b.i64[count:]
	case types.TypeBool:
		b.bools = b.bools[count:]
	case types.TypeString:
		b.strs = b.strs[count:]
	}
}

// pendingPointsOf reports how many of a metric's points are still buffered.
func (w *writer) pendingPointsOf(metric string) int {
	if buffer, ok := w.buffers[metric]; ok {
		return len(buffer.timestamps)
	}
	return 0
}

// appendedByMetricOf reports the cumulative number of points of a metric that reached a segment.
func (w *writer) appendedByMetricOf(metric string) int64 {
	return w.appendedByMetric[metric]
}

// hasBuffered reports whether a metric has unblocked points (used by HasMetric).
func (w *writer) hasBuffered(metric string) bool {
	buffer, ok := w.buffers[metric]
	return ok && len(buffer.timestamps) > 0
}

// bufferedPointsOf returns a copy of a metric's unblocked points in insertion order.
func (w *writer) bufferedPointsOf(metric string) []types.Point {
	buffer, ok := w.buffers[metric]
	if !ok || len(buffer.timestamps) == 0 {
		return nil
	}
	points := make([]types.Point, len(buffer.timestamps))
	for index := range buffer.timestamps {
		points[index] = buffer.pointAt(index)
	}
	return points
}

// bufferedReceivedWindowOf returns the receive-time window of a metric's unblocked points.
func (w *writer) bufferedReceivedWindowOf(metric string) *types.ReceivedWindow {
	buffer, ok := w.buffers[metric]
	if !ok || !buffer.hasReceived {
		return nil
	}
	return &types.ReceivedWindow{Min: buffer.receivedMin, Max: buffer.receivedMax}
}

// bufferedMetricNames returns the metrics that still hold unblocked points, ascending.
func (w *writer) bufferedMetricNames() []string {
	names := make([]string, 0, len(w.buffers))
	for metric, buffer := range w.buffers {
		if len(buffer.timestamps) > 0 {
			names = append(names, metric)
		}
	}
	sort.Strings(names)
	return names
}

// pointAt rebuilds one point from the parallel columns.
func (b *metricBuffer) pointAt(index int) types.Point {
	point := types.Point{Timestamp: b.timestamps[index], Quality: b.qualities[index]}
	switch b.valueType {
	case types.TypeFloat64:
		point.Value = types.Float64(b.f64[index])
	case types.TypeInt64:
		point.Value = types.Int64(b.i64[index])
	case types.TypeBool:
		point.Value = types.Bool(b.bools[index])
	case types.TypeString:
		point.Value = types.Text(b.strs[index])
	}
	return point
}

// validateWritePoint enforces the write contract and returns the point's value type.
func validateWritePoint(point *types.WritePoint, index int) (types.ValueType, error) {
	if point.Metric == "" {
		return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeBadMetricName, "the metric name cannot be empty: index=%d", index)
	}
	if containsForbiddenMetricByte(point.Metric) {
		return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeBadMetricName,
			"the metric name must not contain newlines or NUL characters: index=%d, metric=%q", index, point.Metric)
	}
	if bytes := len(point.Metric); bytes > types.MetricNameMaxBytes {
		return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeBadMetricName,
			"the metric name exceeds the %dB UTF-8 limit: index=%d, actual %dB", types.MetricNameMaxBytes, index, bytes)
	}

	valueType := point.Value.Type()
	switch valueType {
	case types.TypeFloat64:
		value, _ := point.Value.AsFloat64()
		if isNotFinite(value) {
			return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeInvalidPoint,
				"f64 values must be finite numbers (NaN/Infinity are not supported): index=%d", index)
		}
	case types.TypeInt64:
		value, _ := point.Value.AsInt64()
		if value > types.Int64MaxSafeInteger || value < -types.Int64MaxSafeInteger {
			return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeInvalidPoint,
				"i64 value exceeds +/-2^53 (to keep SDK numbers exact): index=%d, value=%d", index, value)
		}
	case types.TypeString:
		value, _ := point.Value.AsString()
		if bytes := len(value); bytes > types.StringValueMaxBytes {
			return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeInvalidPoint,
				"string value exceeds the %dB UTF-8 limit: index=%d, actual %dB", types.StringValueMaxBytes, index, bytes)
		}
	case types.TypeBool:
	default:
		return types.TypeInvalid, rtdberrors.New(rtdberrors.CodeInvalidPoint,
			"unsupported value type (only f64/i64/bool/string): index=%d", index)
	}
	return valueType, nil
}

func containsForbiddenMetricByte(metric string) bool {
	for index := 0; index < len(metric); index++ {
		if metric[index] == '\n' || metric[index] == 0 {
			return true
		}
	}
	return false
}

func isNotFinite(value float64) bool {
	return math.IsNaN(value) || math.IsInf(value, 0)
}

// pointCostBytes estimates the memory footprint of one buffered point (watermark arithmetic only).
func pointCostBytes(valueType types.ValueType, value types.Value) int64 {
	switch valueType {
	case types.TypeFloat64, types.TypeInt64:
		return 8 + 1 + 8
	case types.TypeBool:
		return 8 + 1 + 1
	case types.TypeString:
		text, _ := value.AsString()
		// The reference implementation counts UTF-16 code units; Go strings are UTF-8, so the estimate
		// uses the decoded rune count, which keeps both runtimes on the same watermark scale.
		return 8 + 1 + 16 + int64(utf8.RuneCountInString(text))*2
	default:
		return 8 + 1 + 8
	}
}

// pointCostAt estimates one column entry's cost (used to release buffer bytes).
func pointCostAt(buffer *metricBuffer, index int) int64 {
	switch buffer.valueType {
	case types.TypeFloat64, types.TypeInt64:
		return 17
	case types.TypeBool:
		return 10
	case types.TypeString:
		return 25 + int64(utf8.RuneCountInString(buffer.strs[index]))*2
	default:
		return 17
	}
}

// groupIndicesByDay splits point indexes by local data day, days ascending (blocks never span days).
func groupIndicesByDay(timestamps []int64) [][]int {
	count := len(timestamps)
	if count == 0 {
		return nil
	}
	minTimestamp, maxTimestamp := timestamps[0], timestamps[0]
	for _, timestamp := range timestamps[1:] {
		if timestamp < minTimestamp {
			minTimestamp = timestamp
		}
		if timestamp > maxTimestamp {
			maxTimestamp = timestamp
		}
	}
	if format.DateNumberFromTimestamp(minTimestamp) == format.DateNumberFromTimestamp(maxTimestamp) {
		indices := make([]int, count)
		for index := range indices {
			indices[index] = index
		}
		return [][]int{indices}
	}
	byDay := make(map[uint32][]int, 2)
	for index, timestamp := range timestamps {
		day := format.DateNumberFromTimestamp(timestamp)
		byDay[day] = append(byDay[day], index)
	}
	days := make([]uint32, 0, len(byDay))
	for day := range byDay {
		days = append(days, day)
	}
	sort.Slice(days, func(left, right int) bool { return days[left] < days[right] })
	groups := make([][]int, 0, len(days))
	for _, day := range days {
		groups = append(groups, byDay[day])
	}
	return groups
}

// sortIndicesByTimestamp returns the indexes of timestamps stably sorted ascending.
func sortIndicesByTimestamp(timestamps []int64) []int {
	order := make([]int, len(timestamps))
	for index := range order {
		order[index] = index
	}
	// Client batches are normally written in ascending timestamp order; the identity order is already
	// the stable result, so skip the merge sort in that common case.
	sorted := true
	for index := 1; index < len(timestamps); index++ {
		if timestamps[index] < timestamps[index-1] {
			sorted = false
			break
		}
	}
	if sorted {
		return order
	}
	sort.SliceStable(order, func(left, right int) bool {
		return timestamps[order[left]] < timestamps[order[right]]
	})
	return order
}

// codecValuesAt copies one day group's values into the encoder container.
func codecValuesAt(valueType types.ValueType, f64 []float64, i64 []int64, bools []bool, strs []string, indices []int) codec.Values {
	switch valueType {
	case types.TypeFloat64:
		out := make([]float64, len(indices))
		for position, source := range indices {
			out[position] = f64[source]
		}
		return codec.Values{Type: codec.ValueType(valueType), F64: out}
	case types.TypeInt64:
		out := make([]int64, len(indices))
		for position, source := range indices {
			out[position] = i64[source]
		}
		return codec.Values{Type: codec.ValueType(valueType), I64: out}
	case types.TypeBool:
		out := make([]bool, len(indices))
		for position, source := range indices {
			out[position] = bools[source]
		}
		return codec.Values{Type: codec.ValueType(valueType), Bool: out}
	default:
		out := make([]string, len(indices))
		for position, source := range indices {
			out[position] = strs[source]
		}
		return codec.Values{Type: codec.ValueType(valueType), Str: out}
	}
}

// reorderCodecValues applies a stable timestamp ordering to a column container.
func reorderCodecValues(values codec.Values, order []int) codec.Values {
	switch values.Type {
	case codec.TypeFloat64:
		out := make([]float64, len(order))
		for position, source := range order {
			out[position] = values.F64[source]
		}
		values.F64 = out
	case codec.TypeInt64:
		out := make([]int64, len(order))
		for position, source := range order {
			out[position] = values.I64[source]
		}
		values.I64 = out
	case codec.TypeBool:
		out := make([]bool, len(order))
		for position, source := range order {
			out[position] = values.Bool[source]
		}
		values.Bool = out
	default:
		out := make([]string, len(order))
		for position, source := range order {
			out[position] = values.Str[source]
		}
		values.Str = out
	}
	return values
}

func codecType(valueType types.ValueType) codec.ValueType {
	return codec.ValueType(valueType)
}
