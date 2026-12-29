// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/index"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/lock"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/recovery"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/wal"
)

const (
	// durabilityFlushIntervalMs bounds the ticker period used by the periodic fallback flush.
	durabilityFlushIntervalMs = 5_000

	// safePointStallSweeps is how many consecutive fallback sweeps a blocked metric may keep an unchanged
	// pending point count before the engine force-flushes it. At the default 5s cadence that is about one
	// minute: idle metrics still release the safe point promptly, while metrics that keep growing are left
	// alone so they can form normal blocks instead of tiny forced flushes.
	safePointStallSweeps = 12

	// safePointStallMaxAgeSweeps caps how long a growing metric may still hold the FIFO head without
	// reaching blockMinPoints. At the default 5s cadence that is about fifteen minutes: long enough for a
	// slow metric to reach blockMinPoints on its own (e.g. ~70+ points/minute), short enough to bound WAL
	// retention for very sparse metrics.
	safePointStallMaxAgeSweeps = 180
)

// WriteResult reports how many points entered the persistence chain.
type WriteResult struct {
	Accepted int
}

// Engine is the embedded Go engine. Query primitives (LIB-05..10) and the operational commands
// (LIB-15..23) are not part of this milestone yet; the write path, metadata and retention override
// are.
type Engine struct {
	options  Options
	warnings []ClampWarning
	dataDir  string
	lock     *lock.Lock

	mu        sync.RWMutex
	databases map[string]*database
	closed    bool

	writeMu sync.Mutex

	blockCache      *index.Cache
	snapshots       map[string]*snapshotEntry
	metricSnapshots map[string]*metricSnapshotEntry

	// metricCounts caches the distinct metric-name union per database for MetricCount. The map is
	// guarded by writeMu; metricCountScanMu serializes disk scans without blocking writers.
	metricCounts      map[string]*metricCountEntry
	metricCountScanMu sync.Mutex
	// metricMetadataVerified records databases whose database-level metric metadata has been verified
	// against the day sidecars in this session; metricMetadataEpoch is bumped on every invalidation so
	// a concurrent disk scan can detect that a write/structural change landed mid-scan. Both are
	// guarded by writeMu.
	metricMetadataVerified map[string]bool
	// writeLabelState tracks display labels supplied by WritePoint.Name. Guarded by writeMu.
	// known holds metrics whose metrics.json label is already non-empty; pending holds labels
	// awaiting a metrics.json record (brand-new database before first metadata refresh).
	writeLabelState map[string]*writeLabelState
	metricMetadataEpoch    map[string]int64

	// metricAliases caches each database's aliases.json map (loaded lazily; read-side only).
	aliasMu       sync.RWMutex
	metricAliases map[string]map[string]string

	// bytesTodayCache avoids re-statting every day directory on interleaved /status and /metrics
	// scrapes. The caller holds writeMu; writes and read-state invalidation clear it.
	bytesTodayCache struct {
		dateNumber uint32
		atMs       int64
		value      int64
		valid      bool
	}

	statsMu      sync.Mutex
	queryCount   int64
	querySamples []float64

	stopCh     chan struct{}
	doneCh     chan struct{}
	rollupDone chan struct{}

	openedAt             int64
	firstWriteEpochMs    int64
	acceptedPoints       int64
	duplicatePoints      int64
	backfilledPoints     int64
	qualityDroppedPoints int64
	// Block-size observability (incremented whenever a block is appended to a segment).
	blockAppendedCount int64
	blockPointSum      int64
	blockBucketCounts  []int64
}

// database is one database's write context plus the metric summaries visible to ListMetrics.
type database struct {
	name      string
	writer    *writer
	wal       *wal.Log
	summaries map[string]*types.MetricSummary

	// metricGeneration changes only when a metric name first appears. Stats uses it to cache the
	// metric-name set without rebuilding the full block map on every committed block.
	metricGeneration int64

	// retentionDays is the per-database override; hasRetentionOverride distinguishes "not configured"
	// (inherit the global default) from an explicit 0 (keep forever).
	retentionDays        int
	hasRetentionOverride bool

	// retentionPrefixes holds the metric-prefix rules read from retention.json (longest prefix wins).
	retentionPrefixes []retention.PrefixRule

	// qualityStore is the per-database `quality.json` override; empty means inherit the global policy.
	qualityStore       QualityStorePolicy
	hasQualityOverride bool

	// backfilledPoints counts out-of-order points accepted by the startup/WAL replay path of this database.
	backfilledPoints int64

	outstanding   []outstandingBatch
	acceptedTotal map[string]int64

	// stallStates tracks blocked metrics while the FIFO head is incomplete: how many sweeps their pending
	// buffer stayed unchanged (idle) and how old the buffered head is (age). Only idle or too-old metrics
	// are force-flushed; growing metrics keep accumulating toward blockMinPoints/blockTargetPoints.
	stallStates map[string]*metricStallState
}

// metricStallState is one blocked metric's progress between fallback sweeps.
type metricStallState struct {
	pendingPoints int
	idleSweeps    int
	ageSweeps     int
}

type outstandingBatch struct {
	batchID    int
	cumulative map[string]int64
}

// Open creates the data root, acquires the data-root lock, runs startup recovery, replays WAL
// entries back into the buffer and starts the periodic fallback flush (Detailed Design §5.5).
func Open(ctx context.Context, options Options) (*Engine, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, warnings, err := options.Normalize()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(normalized.DataDir, 0o755); err != nil {
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "engine: create the data root %s", normalized.DataDir)
	}
	dataLock, err := lock.New(normalized.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err := dataLock.Acquire(); err != nil {
		return nil, err
	}
	engine := &Engine{
		options:                normalized,
		warnings:               warnings,
		dataDir:                normalized.DataDir,
		lock:                   dataLock,
		databases:              make(map[string]*database),
		blockCache:             index.NewCache(int64(normalized.CacheBlocks) * 64 * 1024),
		snapshots:              make(map[string]*snapshotEntry),
		metricSnapshots:        make(map[string]*metricSnapshotEntry),
		metricCounts:           make(map[string]*metricCountEntry),
		metricMetadataVerified: make(map[string]bool),
		writeLabelState:        make(map[string]*writeLabelState),
		metricMetadataEpoch:    make(map[string]int64),
		metricAliases:          make(map[string]map[string]string),
		stopCh:                 make(chan struct{}),
		doneCh:                 make(chan struct{}),
		rollupDone:             make(chan struct{}),
		blockBucketCounts:      make([]int64, len(BlockPointBuckets)+1),
		openedAt:               time.Now().UnixMilli(),
	}
	if err := engine.restore(); err != nil {
		_ = dataLock.Release()
		return nil, err
	}
	go engine.flushLoop(time.Duration(normalized.FlushIntervalMs) * time.Millisecond)
	go engine.rollupLoop()
	return engine, nil
}

// restore runs recovery and rebuilds every database's write context and metric summaries.
func (e *Engine) restore() error {
	report, err := recovery.Recover(recovery.Options{DataDir: e.dataDir})
	if err != nil {
		return err
	}
	for index := range report.Databases {
		databaseReport := &report.Databases[index]
		databaseContext, err := e.openDatabase(databaseReport.Database)
		if err != nil {
			e.closeDatabases()
			return err
		}
		e.databases[databaseReport.Database] = databaseContext
		if err := databaseContext.replay(databaseReport.ReplayedEntries); err != nil {
			e.closeDatabases()
			return err
		}
		// Eagerly load/merge this database's metric metadata before releasing the WAL replay slice.
		e.preloadMetricMetadataFromRecovery(*databaseReport)
		// Release this database's WAL slice before replaying the next database; otherwise every
		// database's full WAL stays reachable until Open returns.
		databaseReport.ReplayedEntries = nil
	}
	return nil
}

// closeDatabases releases every context opened so far (startup failure path).
func (e *Engine) closeDatabases() {
	for _, databaseContext := range e.databases {
		_ = databaseContext.writer.close()
		_ = databaseContext.wal.Close()
	}
	e.databases = make(map[string]*database)
}

// closeDatabaseContext flushes, seals and closes one database's write context and forgets it; the
// next write recreates it. Restore uses this before the database directory is replaced.
func (e *Engine) closeDatabaseContext(name string) error {
	e.mu.Lock()
	context, ok := e.databases[name]
	delete(e.databases, name)
	e.mu.Unlock()
	if !ok {
		return nil
	}
	var firstErr error
	capture := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	capture(context.writer.close())
	capture(context.tryCompleteBatches())
	capture(context.wal.Close())
	return firstErr
}

// invalidateReadState drops the cached block map, metric names, metric counts and decoded blocks of
// one database (after retention deleted days or restore replaced the directory). The caller must hold
// writeMu.
func (e *Engine) invalidateReadState(database string) {
	delete(e.snapshots, database)
	delete(e.metricSnapshots, database)
	delete(e.metricCounts, database)
	delete(e.metricMetadataVerified, database)
	delete(e.writeLabelState, database)
	e.metricMetadataEpoch[database]++
	e.blockCache.InvalidateDatabase(database)
	e.invalidateBytesTodayCache()
}

// openDatabase builds the writer, WAL and metric summaries of one database.
func (e *Engine) openDatabase(name string) (*database, error) {
	log, err := wal.Open(wal.Options{
		DataDir:   e.dataDir,
		Database:  name,
		Disabled:  e.options.WALDisabled,
		FsyncNone: e.options.FsyncPolicy == FsyncPolicyNone,
	})
	if err != nil {
		return nil, err
	}
	appender, err := store.OpenAppender(store.AppenderOptions{
		DataDir:           e.dataDir,
		Database:          name,
		MaxBytes:          e.options.SegmentMaxBytes,
		MaxSegmentsPerDay: e.options.SegmentMaxPerDay,
		FormatVersion:     e.options.FormatVersion,
	})
	if err != nil {
		_ = log.Close()
		return nil, err
	}
	writer := newWriter(name, e.options, appender)
	writer.onBlockAppended = e.recordBlockAppended
	context := &database{
		name:          name,
		wal:           log,
		writer:        writer,
		summaries:     make(map[string]*types.MetricSummary),
		acceptedTotal: make(map[string]int64),
	}
	if err := context.loadMetricSummaries(e.dataDir); err != nil {
		_ = log.Close()
		_ = appender.Close()
		return nil, err
	}
	if policy, ok, policyErr := retention.ReadRetentionPolicy(filepath.Join(e.dataDir, name)); policyErr != nil {
		_ = log.Close()
		_ = appender.Close()
		return nil, policyErr
	} else if ok {
		if policy.RetentionDays != nil {
			context.retentionDays = *policy.RetentionDays
			context.hasRetentionOverride = true
		}
		context.retentionPrefixes = policy.Prefixes
	}
	if store, ok, err := retention.ReadQualityStore(e.dataDir, name); err != nil {
		_ = log.Close()
		_ = appender.Close()
		return nil, err
	} else if ok {
		context.qualityStore = QualityStorePolicy(store)
		context.hasQualityOverride = true
	}
	return context, nil
}

// loadMetricSummaries aggregates the on-disk block index into per-metric summaries.
func (d *database) loadMetricSummaries(dataDir string) error {
	refs, err := store.ScanBlockRefs(dataDir, d.name)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		d.recordMetricSummary(ref.MetricName, ref.TimestampMin, ref.TimestampMax, types.ValueType(ref.ValueType))
	}
	return nil
}

// reloadMetricSummaries rebuilds the in-memory summaries from the remaining segment files plus any
// buffered points. Retention calls it after deleting day directories so ListMetrics and HasMetric stop
// reporting metrics that only existed in the removed days (matching the Node runtime, which scans the
// current segment list on every call).
func (d *database) reloadMetricSummaries(dataDir string) error {
	refs, err := store.ScanBlockRefs(dataDir, d.name)
	if err != nil {
		return err
	}
	d.summaries = make(map[string]*types.MetricSummary)
	for _, ref := range refs {
		d.recordMetricSummary(ref.MetricName, ref.TimestampMin, ref.TimestampMax, types.ValueType(ref.ValueType))
	}
	for _, metric := range d.writer.bufferedMetricNames() {
		for _, point := range d.writer.bufferedPointsOf(metric) {
			d.recordMetricSummary(metric, point.Timestamp, point.Timestamp, point.Value.Type())
		}
	}
	return nil
}

// recordMetricSummary extends a metric's first/last timestamp and fills its value type once known.
func (d *database) recordMetricSummary(metric string, timestampMin int64, timestampMax int64, valueType types.ValueType) {
	summary, ok := d.summaries[metric]
	if !ok {
		summary = &types.MetricSummary{Metric: metric, FirstTs: timestampMin, LastTs: timestampMax, ValueType: valueType}
		d.summaries[metric] = summary
		d.metricGeneration++
		return
	}
	if timestampMin < summary.FirstTs {
		summary.FirstTs = timestampMin
	}
	if timestampMax > summary.LastTs {
		summary.LastTs = timestampMax
	}
	if summary.ValueType == types.TypeInvalid && valueType.Valid() {
		summary.ValueType = valueType
	}
}

// replay feeds recovered WAL entries back through the write path, then completes the adopted batch
// so the safe point can truncate the WAL. Entries are replayed in bounded chunks instead of one
// giant slice: a large crash window (tens of millions of points) would otherwise allocate a second
// full copy of the WAL in memory and can push a small host into swap thrash before the first block
// is written. The adopted batch is completed once, after every chunk is durable.
const replayChunkPoints = 64 * 1024

func (d *database) replay(entries []wal.Entry) error {
	if len(entries) == 0 {
		return nil
	}
	for start := 0; start < len(entries); start += replayChunkPoints {
		end := start + replayChunkPoints
		if end > len(entries) {
			end = len(entries)
		}
		points := make([]types.WritePoint, 0, end-start)
		for _, entry := range entries[start:end] {
			value, err := valueFromWAL(entry)
			if err != nil {
				return err
			}
			points = append(points, types.WritePoint{
				Metric: entry.MetricName,
				Point:  types.Point{Timestamp: entry.Timestamp, Value: value, Quality: entry.Quality},
			})
		}
		if _, _, err := d.writer.checkBatch(points); err != nil {
			return err
		}
		_, backfilled, err := d.writer.append(points)
		if err != nil {
			return err
		}
		d.backfilledPoints += int64(backfilled)
		d.recordMetrics(points)
	}
	if _, err := d.writer.flushAll(); err != nil {
		return err
	}
	d.wal.CompleteBatch(wal.AdoptedBatchID)
	if _, err := d.wal.CommitSafePoint(); err != nil {
		return err
	}
	return nil
}

func valueFromWAL(entry wal.Entry) (types.Value, error) {
	switch value := entry.Value.(type) {
	case float64:
		return types.Float64(value), nil
	case int64:
		return types.Int64(value), nil
	case bool:
		return types.Bool(value), nil
	case string:
		return types.Text(value), nil
	default:
		return types.Value{}, rtdberrors.New(rtdberrors.CodeCorruptSegment,
			"engine: WAL entry for metric %q has an unsupported value type %T", entry.MetricName, entry.Value)
	}
}

// Close stops the fallback timer, flushes every buffer, seals active segments, completes the
// remaining WAL batches, closes the WAL and releases the data-root lock. It is idempotent and
// returns the first cleanup error after all steps ran.
func (e *Engine) Close(ctx context.Context) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	close(e.stopCh)
	databases := make([]*database, 0, len(e.databases))
	for _, databaseContext := range e.databases {
		databases = append(databases, databaseContext)
	}
	e.mu.Unlock()

	<-e.doneCh
	<-e.rollupDone
	e.writeMu.Lock()
	defer e.writeMu.Unlock()

	var firstErr error
	capture := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	sort.Slice(databases, func(left, right int) bool { return databases[left].name < databases[right].name })
	for _, databaseContext := range databases {
		capture(databaseContext.writer.close())
		capture(databaseContext.tryCompleteBatches())
		capture(databaseContext.wal.Close())
	}
	capture(e.lock.Release())
	return firstErr
}

// flushLoop runs the periodic fallback flush (blockMinPoints threshold) for every database.
func (e *Engine) flushLoop(interval time.Duration) {
	defer close(e.doneCh)
	if interval <= 0 {
		interval = durabilityFlushIntervalMs * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-e.stopCh:
			return
		case <-ticker.C:
			_ = e.sweep()
		}
	}
}

// sweep runs one periodic fallback pass over every database: form blocks for the metrics that reached
// blockMinPoints, advance the WAL safe point, then break a stall that survived safePointStallSweeps.
func (e *Engine) sweep() error {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if e.isClosed() {
		return nil
	}
	var firstErr error
	capture := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, databaseContext := range e.databaseSnapshot() {
		if _, err := databaseContext.writer.flushReady(); err != nil {
			capture(err)
			continue
		}
		if err := databaseContext.tryCompleteBatches(); err != nil {
			capture(err)
			continue
		}
		capture(databaseContext.breakSafePointStall())
		e.invalidateBytesTodayCache()
	}
	return firstErr
}

// WriteBatch validates the whole batch, applies the quality policy, deduplicates `(metric, timestamp)`
// pairs, appends the WAL (consistency point), buffers the points, forms blocks, then advances the WAL
// safe point when the affected batches are durable.
func (e *Engine) WriteBatch(ctx context.Context, database string, points []types.WritePoint) (WriteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return WriteResult{}, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: write canceled")
	}
	if len(points) == 0 {
		return WriteResult{}, nil
	}
	if !store.ValidateDatabaseName(database) {
		return WriteResult{}, rtdberrors.New(rtdberrors.CodeInternal, "engine: invalid database name %q", database)
	}

	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if e.isClosed() {
		return WriteResult{}, rtdberrors.New(rtdberrors.CodeInternal, "engine: write after close")
	}
	// Disk low-watermark guard: reject before any state change or WAL append while free space is low.
	if err := e.assertFreeDiskSpace(); err != nil {
		return WriteResult{}, err
	}
	context, err := e.database(database)
	if err != nil {
		return WriteResult{}, err
	}
	if _, _, err := context.writer.checkBatch(points); err != nil {
		return WriteResult{}, err
	}
	stored, dropped, err := e.applyQualityPolicy(database, points)
	if err != nil {
		return WriteResult{}, err
	}
	e.qualityDroppedPoints += int64(dropped)
	if len(stored) == 0 {
		return WriteResult{}, nil
	}
	deduped, duplicates := dedupeBatch(stored)
	e.duplicatePoints += int64(duplicates)

	receipt, err := context.wal.Append(toWALPoints(deduped))
	if err != nil {
		return WriteResult{}, err
	}
	accepted, backfilled, err := context.writer.append(deduped)
	if err != nil {
		return WriteResult{}, err
	}
	context.recordBatch(receipt.BatchID, deduped)
	context.recordMetrics(deduped)
	e.acceptedPoints += int64(accepted)
	e.backfilledPoints += int64(backfilled)
	e.invalidateBytesTodayCache()
	e.markMetricMetadataDirtyForNonTodayWrite(database, deduped)
	e.applyWritePointLabels(database, deduped)
	if e.firstWriteEpochMs == 0 {
		e.firstWriteEpochMs = time.Now().UnixMilli()
	}
	if err := context.tryCompleteBatches(); err != nil {
		return WriteResult{Accepted: accepted}, err
	}
	return WriteResult{Accepted: accepted}, nil
}

// markMetricMetadataDirtyForNonTodayWrite marks the database's metric metadata unverified when a
// batch writes points into a day other than today (the caller holds writeMu).
func (e *Engine) markMetricMetadataDirtyForNonTodayWrite(database string, points []types.WritePoint) {
	if !e.metricMetadataVerified[database] {
		return
	}
	today := format.DateNumberFromTimestamp(time.Now().UnixMilli())
	todayStart, startErr := format.TimestampFromDateNumber(today)
	tomorrowStart, endErr := format.NextDayTimestampFromDateNumber(today)
	if startErr != nil || endErr != nil {
		delete(e.metricMetadataVerified, database)
		e.metricMetadataEpoch[database]++
		return
	}
	for index := range points {
		timestamp := points[index].Timestamp
		if timestamp < todayStart || timestamp >= tomorrowStart {
			delete(e.metricMetadataVerified, database)
			e.metricMetadataEpoch[database]++
			return
		}
	}
}

// ListDatabases returns the database directories under the data root, ascending.
func (e *Engine) ListDatabases(ctx context.Context) ([]string, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(e.dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "engine: read the data root %s", e.dataDir)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && store.ValidateDatabaseName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// ListMetrics returns the metric summaries of a database (segment index plus accepted-but-buffered
// points). An unknown database yields an empty list, matching the reference implementation.
func (e *Engine) ListMetrics(ctx context.Context, database string) ([]types.MetricSummary, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	context, ok := e.existingDatabase(database)
	if !ok {
		return []types.MetricSummary{}, nil
	}
	metrics := make([]types.MetricSummary, 0, len(context.summaries))
	for _, summary := range context.summaries {
		metrics = append(metrics, *summary)
	}
	sort.Slice(metrics, func(left, right int) bool { return metrics[left].Metric < metrics[right].Metric })
	return metrics, nil
}

// HasMetric reports whether a metric exists (index or buffer) without decoding blocks.
func (e *Engine) HasMetric(ctx context.Context, database string, metric string) (bool, error) {
	if err := e.ready(ctx); err != nil {
		return false, err
	}
	resolved := e.ResolveMetricAlias(database, metric)
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	context, ok := e.existingDatabase(database)
	if !ok {
		return false, nil
	}
	if _, found := context.summaries[resolved]; found {
		return true, nil
	}
	return context.writer.hasBuffered(resolved), nil
}

// ResolveMetricAlias follows the database's aliases.json mapping (transitively, hop-limited; an
// unknown name, cycle or over-long chain returns the requested name unchanged). Read-side only.
func (e *Engine) ResolveMetricAlias(database string, metric string) string {
	return store.ResolveMetricAlias(e.loadMetricAliases(database), metric)
}

// loadMetricAliases loads (and caches) the database's alias map; missing/invalid file yields an empty map.
func (e *Engine) loadMetricAliases(database string) map[string]string {
	e.aliasMu.RLock()
	cached, ok := e.metricAliases[database]
	e.aliasMu.RUnlock()
	if ok {
		return cached
	}
	aliases := map[string]string{}
	if record, valid := store.ReadMetricAliases(filepath.Join(e.dataDir, database), database); valid {
		aliases = record.Aliases
	}
	e.aliasMu.Lock()
	e.metricAliases[database] = aliases
	e.aliasMu.Unlock()
	return aliases
}

// ListMetricNamesByTags returns the metric names matching all (key, value) metadata tag pairs (AND),
// sorted by UTF-8 bytes. Uses the derived tag-index.json cache, rebuilding it from metrics.json when
// stale or missing.
func (e *Engine) ListMetricNamesByTags(ctx context.Context, database string, filter [][2]string) ([]string, error) {
	if err := e.ready(ctx); err != nil {
		return nil, err
	}
	directory := filepath.Join(e.dataDir, database)
	record, ok := store.ReadValidDatabaseMetricsFile(directory, database)
	if !ok {
		metadata, err := e.ListMetricMetadata(ctx, database)
		if err != nil {
			return nil, err
		}
		record, ok = store.ReadValidDatabaseMetricsFile(directory, database)
		if !ok {
			matches := make([]string, 0)
			for _, entry := range metadata {
				matched := true
				for _, pair := range filter {
					if entry.Tags[pair[0]] != pair[1] {
						matched = false
						break
					}
				}
				if matched {
					matches = append(matches, entry.Name)
				}
			}
			sort.Strings(matches)
			return matches, nil
		}
	}
	return store.QueryTagIndex(directory, record, filter), nil
}

// SetRetention writes the per-database retention override (clamped to 0..3650; 0 = keep forever).
func (e *Engine) SetRetention(ctx context.Context, database string, days int) error {
	if err := e.ready(ctx); err != nil {
		return err
	}
	if !store.ValidateDatabaseName(database) {
		return rtdberrors.New(rtdberrors.CodeInternal, "engine: invalid database name %q", database)
	}
	clamped := days
	if clamped < 0 {
		clamped = 0
	}
	if clamped > 3650 {
		clamped = 3650
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	databaseDirectory := filepath.Join(e.dataDir, database)
	if err := os.MkdirAll(databaseDirectory, 0o755); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "engine: create the database directory %s", databaseDirectory)
	}
	policy, _, policyErr := retention.ReadRetentionPolicy(databaseDirectory)
	if policyErr != nil {
		return policyErr
	}
	if err := retention.WriteRetentionPolicyFile(databaseDirectory, clamped, policy.Prefixes); err != nil {
		return err
	}
	if context, ok := e.existingDatabase(database); ok {
		context.retentionDays = clamped
		context.hasRetentionOverride = true
		context.retentionPrefixes = policy.Prefixes
	}
	return nil
}

// Warnings returns the clamp warnings produced while normalizing the options.
func (e *Engine) Warnings() []ClampWarning {
	return append([]ClampWarning(nil), e.warnings...)
}

// Options returns the effective options.
func (e *Engine) Options() Options {
	return e.options
}

// OpenedAt returns the open timestamp (ms epoch).
func (e *Engine) OpenedAt() int64 {
	return e.openedAt
}

// database returns the context for a database, creating it lazily (writes auto-create databases).
func (e *Engine) database(name string) (*database, error) {
	e.mu.RLock()
	context, ok := e.databases[name]
	e.mu.RUnlock()
	if ok {
		return context, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, rtdberrors.New(rtdberrors.CodeInternal, "engine: write after close")
	}
	if context, ok := e.databases[name]; ok {
		return context, nil
	}
	context, err := e.openDatabase(name)
	if err != nil {
		return nil, err
	}
	e.databases[name] = context
	return context, nil
}

// existingDatabase returns the context only when the database has been opened in this session.
func (e *Engine) existingDatabase(name string) (*database, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	context, ok := e.databases[name]
	return context, ok
}

func (e *Engine) databaseSnapshot() []*database {
	e.mu.RLock()
	defer e.mu.RUnlock()
	databases := make([]*database, 0, len(e.databases))
	for _, context := range e.databases {
		databases = append(databases, context)
	}
	return databases
}

func (e *Engine) isClosed() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.closed
}

func (e *Engine) ready(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: request canceled")
		}
	}
	if e.isClosed() {
		return rtdberrors.New(rtdberrors.CodeInternal, "engine: request after close")
	}
	return nil
}

// applyQualityPolicy filters a validated batch by the effective store threshold of one database
// (the per-database `quality.json` override wins over the global option).
func (e *Engine) applyQualityPolicy(database string, points []types.WritePoint) ([]types.WritePoint, int, error) {
	policy := e.qualityStoreOf(database)
	if policy == QualityStoreAll {
		return points, 0, nil
	}
	kept := make([]types.WritePoint, 0, len(points))
	dropped := 0
	for index := range points {
		point := &points[index]
		if qualityStored(point.Quality, policy) {
			kept = append(kept, *point)
			continue
		}
		if e.options.QualityOnReject == QualityReject {
			return nil, 0, rtdberrors.New(rtdberrors.CodeQualityRejected,
				"quality 0x%02x (severity=%d) is below the store policy %q: index=%d, metric=%q",
				point.Quality, point.Quality>>6, policy, index, point.Metric)
		}
		dropped++
	}
	return kept, dropped, nil
}

// qualityStoreOf returns the effective store policy of a database.
func (e *Engine) qualityStoreOf(database string) QualityStorePolicy {
	if context, ok := e.existingDatabase(database); ok && context.hasQualityOverride {
		return context.qualityStore
	}
	return e.options.QualityStore
}

// effectiveRetentionDays returns the retention days that apply to a database.
func (e *Engine) effectiveRetentionDays(context *database) int {
	if context != nil && context.hasRetentionOverride {
		return context.retentionDays
	}
	return e.options.RetentionDays
}

// qualityStored reports whether a quality flag passes the store threshold.
func qualityStored(quality uint8, policy QualityStorePolicy) bool {
	if policy == QualityStoreAll {
		return true
	}
	severity := quality >> 6
	if policy == QualityStoreGoodUncertain {
		return severity <= 1
	}
	return severity == 0
}

// dedupeBatch keeps the first occurrence of every `(metric, timestamp)` pair.
func dedupeBatch(points []types.WritePoint) ([]types.WritePoint, int) {
	type key struct {
		metric    string
		timestamp int64
	}
	seen := make(map[key]struct{}, len(points))
	deduped := make([]types.WritePoint, 0, len(points))
	duplicates := 0
	for _, point := range points {
		identity := key{metric: point.Metric, timestamp: point.Timestamp}
		if _, ok := seen[identity]; ok {
			duplicates++
			continue
		}
		seen[identity] = struct{}{}
		deduped = append(deduped, point)
	}
	return deduped, duplicates
}

func toWALPoints(points []types.WritePoint) []wal.Point {
	entries := make([]wal.Point, len(points))
	for index, point := range points {
		entries[index] = wal.Point{
			MetricName: point.Metric,
			Timestamp:  point.Timestamp,
			Value:      walValue(point.Value),
			Quality:    point.Quality,
		}
	}
	return entries
}

func walValue(value types.Value) any {
	switch value.Type() {
	case types.TypeFloat64:
		converted, _ := value.AsFloat64()
		return converted
	case types.TypeInt64:
		converted, _ := value.AsInt64()
		return converted
	case types.TypeBool:
		converted, _ := value.AsBool()
		return converted
	default:
		converted, _ := value.AsString()
		return converted
	}
}

// recordBatch registers a batch's cumulative accepted counts in the completion ledger.
func (d *database) recordBatch(batchID int, points []types.WritePoint) {
	counts := make(map[string]int64, 8)
	for _, point := range points {
		counts[point.Metric]++
	}
	cumulative := make(map[string]int64, len(counts))
	for metric, count := range counts {
		d.acceptedTotal[metric] += count
		cumulative[metric] = d.acceptedTotal[metric]
	}
	d.outstanding = append(d.outstanding, outstandingBatch{batchID: batchID, cumulative: cumulative})
}

// recordMetrics updates the metric summaries visible to ListMetrics.
func (d *database) recordMetrics(points []types.WritePoint) {
	for _, point := range points {
		d.recordMetricSummary(point.Metric, point.Timestamp, point.Timestamp, point.Value.Type())
	}
}

// tryCompleteBatches advances the WAL safe point while the FIFO head batch is fully on disk.
func (d *database) tryCompleteBatches() error {
	completed := false
	for len(d.outstanding) > 0 {
		head := d.outstanding[0]
		if d.batchBlocked(head) {
			break
		}
		d.wal.CompleteBatch(head.batchID)
		d.outstanding = d.outstanding[1:]
		completed = true
	}
	if completed {
		if _, err := d.wal.CommitSafePoint(); err != nil {
			return err
		}
	}
	return nil
}

// batchBlocked reports whether one metric of the batch has not reached the batch's cumulative append
// count yet, i.e. the batch still has points buffered.
func (d *database) batchBlocked(batch outstandingBatch) bool {
	for metric, cumulative := range batch.cumulative {
		if d.writer.appendedByMetricOf(metric) < cumulative {
			return true
		}
	}
	return false
}

// breakSafePointStall releases a WAL safe point pinned by metrics that stopped reporting.
//
// The safe point only moves past a batch once every metric in that batch reached a segment. A metric
// that stops reporting keeps fewer than blockMinPoints buffered, so the fallback flush never drains it,
// the FIFO head never completes, and every WAL byte written after that batch is retained forever (the
// WAL reached 1 GB within a day on the public demo). The fix must not force-flush actively growing
// metrics too: doing so every sweep threshold would shatter blocks into ~minute-sized fragments and
// degrade compression. Instead, only blocking metrics that are idle (pending count unchanged for
// safePointStallSweeps sweeps) or whose buffered head is older than safePointStallMaxAgeSweeps are
// drained below blockMinPoints; growing metrics stay buffered so the normal fallback/target triggers
// form full blocks and advance the safe point.
func (d *database) breakSafePointStall() error {
	if len(d.outstanding) == 0 || !d.batchBlocked(d.outstanding[0]) {
		d.stallStates = nil
		return nil
	}
	blocked := d.blockedMetrics()
	if len(blocked) == 0 {
		d.stallStates = nil
		return nil
	}
	states := make(map[string]*metricStallState, len(blocked))
	force := make([]string, 0)
	for _, metric := range blocked {
		pending := d.writer.pendingPointsOf(metric)
		if pending == 0 {
			continue
		}
		previous, seen := d.stallStates[metric]
		state := &metricStallState{pendingPoints: pending}
		if !seen {
			state.idleSweeps = 1
			state.ageSweeps = 1
		} else {
			state.idleSweeps = previous.idleSweeps
			state.ageSweeps = previous.ageSweeps
			if pending == previous.pendingPoints {
				state.idleSweeps++
			} else {
				state.idleSweeps = 0
				if pending < previous.pendingPoints {
					// A full-target block drain consumed the old head; the remainder is a new wait cycle.
					state.ageSweeps = 0
				}
			}
			state.ageSweeps++
		}
		states[metric] = state
		if state.idleSweeps >= safePointStallSweeps || state.ageSweeps >= safePointStallMaxAgeSweeps {
			force = append(force, metric)
		}
	}
	d.stallStates = states
	if len(force) == 0 {
		return nil
	}
	if _, err := d.writer.flushMetricsForced(force); err != nil {
		return err
	}
	return d.tryCompleteBatches()
}

// blockedMetrics returns, ascending, the metrics that keep at least one outstanding batch incomplete.
func (d *database) blockedMetrics() []string {
	seen := make(map[string]struct{}, 8)
	for _, batch := range d.outstanding {
		for metric, cumulative := range batch.cumulative {
			if d.writer.appendedByMetricOf(metric) < cumulative {
				seen[metric] = struct{}{}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	metrics := make([]string, 0, len(seen))
	for metric := range seen {
		metrics = append(metrics, metric)
	}
	sort.Strings(metrics)
	return metrics
}
