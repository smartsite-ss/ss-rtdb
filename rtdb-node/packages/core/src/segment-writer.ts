// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Segment writer: per-metric memory buffer -> encode into blocks -> segment append (aligned with Detailed
 * Design v1.8 §2.6)
 *
 * Responsibility boundary: this file only handles the **data plane** (buffering, validation, value type
 * locking, block triggering, block encoding, backpressure); the lifecycle of files and segments (directory,
 * segment sequence, rolling, block append, Footer seal, `.idx` mirror) is all delegated to `SegmentStore`.
 *
 * Block triggers (four, mapped one by one to the design):
 *   1. `blockTargetPoints` (primary): once the buffered point count reaches the target block size after an
 *      append, blocks are formed continuously, with the remainder left for next time
 *   2. 5s fallback (the engine calls `flush()` on a timer): only forms blocks for metrics that have reached
 *      `blockMinPoints` (preventing sparse high-frequency fragmented blocks)
 *   3. Cross-day: when the first point of this batch enters a new day, **first** flush all of the old day's
 *      buffer to disk, then accept the new points (day directory boundary integrity)
 *   4. `close()`: full flush + seal the current day's segment
 *
 * Out-of-order backfill: every drained slice is split by **data day** (`stageBlock`), so yesterday's late points
 * and today's points never share a block or a day directory. Sealed segments stay immutable — a late day is
 * appended as a new capacity segment under that day's directory rather than rewriting history. A flush stages
 * all of its blocks before appending them in day order, which keeps a day boundary to one segment roll instead
 * of one per metric.
 *
 * Validation scope: **reject the whole batch** — any illegal point throws E_INVALID_POINT (with the in-batch
 * index) and does not modify any buffer state; metric first-write locking (value type mismatch throws
 * E_TYPE_MISMATCH), the lock table is kept for the lifetime of this writer.
 *
 * Backpressure scope (**whichever of two watermarks comes first**, aligned with §2.6 / §6.2.3): after the
 * whole-batch validation and before buffering and cross-day flushing, test
 *   `pendingBytes + this batch's estimated bytes > maxBufferBytes` **or**
 *   `pendingPointCount + this batch's point count > maxPendingPoints`
 *   -> throw `E_RATE_LIMITED` and **reject the whole batch, leaving state unchanged** (no buffering, no type
 *   locking, no flushing).
 *   Testing before the cross-day flush is deliberately conservative: the watermark is a memory safety gate
 *   and is not relaxed just because "this batch happens to flush to disk".
 *
 * Value type inference (the single scope of the write entry point, see the Point comment in `types.ts`):
 *   `number` -> f64 (must be finite) / `bigint` -> i64 (|v| <= 2^53) / `boolean` -> bool / `string` -> string
 *   (<= 256B UTF-8)
 *
 * IO scope: consistent with the store, it uses `node:fs` synchronous primitives to write segment files; the
 * index is registered only after the block write via `store.appendBlock` succeeds, naturally satisfying
 * "the index is visible only after the block is written" (the read side never sees a half block).
 *
 * Memory scope: block bytes are borrowed from `BufferPool` in power-of-two size classes and returned
 * immediately after `appendBlock` completes (the store only registers index metadata and does not hold the
 * block bytes, so returning is safe); when a pool is injected, the caller is responsible for `dispose`, and
 * if not injected this writer creates its own and releases it via `dispose()` (`close()` only finishes the
 * data plane and does not release the pool).
 */

import {
  CODEC_ID,
  encodeTimestamps,
  encodeValues,
  TIMESTAMP_CODEC_ID,
} from './encoder/registry.ts';
import type { EncodableValues } from './encoder/registry.ts';
import { ERROR_CODE, RtdbError } from './errors.ts';
import {
  BLOCK_FLAG,
  BLOCK_RECEIVED_WINDOW_SIZE,
  SEGMENT_HEADER_FLAG,
  blockDataCrc32Full,
  dateNumberFromTimestamp,
  encodeBlockHeader,
  encodeBlockQualitySection,
} from './format.ts';
import { BufferPool } from './pool.ts';
import { QUALITY, requireQualityValue } from './quality.ts';
import type { SealedSegment, SegmentStore } from './segment-store.ts';
import { ENGINE_DEFAULTS, VALUE_TYPE_NAME, ValueType, WRITE_LIMITS, clampEngineOption } from './types.ts';
import type { Point, WritePoint } from './types.ts';

/* ---------- Public types ---------- */

export interface SegmentWriterOptions {
  /** Segment store (file and segment lifecycle are all delegated to it) */
  store: SegmentStore;
  /** Target database name (writes auto-create databases) */
  database: string;
  /** Target block size (the primary block trigger), default 16384, clamped 4096~65536 */
  blockTargetPoints?: number;
  /** Point count lower bound for the 5s fallback block trigger, default 1024, clamped 64~65536 and not exceeding `blockTargetPoints` */
  blockMinPoints?: number;
  /** Memory watermark (bytes) for unblocked points, default 256MB, clamps see `ENGINE_CLAMPS.maxBufferBytes` */
  maxBufferBytes?: number;
  /** Point count watermark for unflushed points, default 2_000_000, clamps see `ENGINE_CLAMPS.maxPendingPoints` */
  maxPendingPoints?: number;
  /** Block byte buffer pool; if not provided the writer creates its own and releases it in `close()` (if provided, its lifetime belongs to the caller) */
  bufferPool?: BufferPool;
  /**
   * `fsync` the active segment after committed blocks, before the caller may release those points from the
   * WAL. Default true: the WAL safe point (engine) is only allowed to truncate once the segment's copy is on
   * stable storage. Set false only together with `fsyncPolicy='none'` (reloadable scenarios).
   */
  fsyncSegments?: boolean;
  /** Persist the per-block receive-time window (16B, flag bit3); default true for v1, false for v2 */
  receivedTime?: boolean;
  /**
   * Segment format version to write: 1 (default) or 2. Defaults to the store's configured version so
   * the block layout and the segment index dictionary stay consistent.
   */
  formatVersion?: number;
  /** Called once for every block appended to a segment, with its point count (engine observability) */
  onBlockAppended?: (pointCount: number) => void;
}

/** The result of one flush action (shared by `append` / `flush` / `flushAll` / `close`) */
export interface WriterFlushResult {
  /** Blocks produced by this flush */
  blockCount: number;
  /** Points within the blocks produced by this flush (= points moved out of the buffer) */
  pointCount: number;
  /** Segments auto-sealed during this flush (rolling / cross-day / `close` seal) */
  sealedSegments: SealedSegment[];
}

export interface WriteResult extends WriterFlushResult {
  /** Points of this batch accepted (buffered); a validation failure throws and never reaches here */
  accepted: number;
  /** Accepted points of this batch whose timestamp was earlier than the metric's high-water mark */
  backfilled: number;
}

/** Single-metric buffer: timestamps and values as parallel arrays; `bytes` is the memory usage estimate (used by the watermark getters, not for rejection) */
interface MetricBuffer {
  metricName: string;
  valueType: ValueType;
  timestamps: number[];
  values: Array<Point['value']>;
  /** u8 quality flags parallel to `timestamps` / `values` (0 = Good) */
  qualities: number[];
  /** Per-point backfill marker (1 = timestamp earlier than the metric's high-water mark when accepted) */
  backfilled: number[];
  bytes: number;
  /**
   * Server receive-time window of the points currently buffered (ms epoch; null = no points tracked
   * since the last drain). O(1) per batch — block-granularity arrival traceability without per-point cost.
   */
  receivedMin: number | null;
  receivedMax: number | null;
}

/* ---------- Constants ---------- */

/** Base point memory usage estimate (timestamp number slot) */
const TIMESTAMP_COST_BYTES = 8;
/** Quality flag slot per buffered point (u8; also the on-disk cost when the block carries a quality array) */
const QUALITY_COST_BYTES = 1;
/** string value memory baseline (rough overhead of the object header + length field, etc.) */
const STRING_BASE_COST_BYTES = 16;
/** Bytes per UTF-16 code unit (a JS string is measured internally at 2 bytes/unit) */
const UTF16_BYTES_PER_CODE_UNIT = 2;

/* ---------- Writer ---------- */

export class SegmentWriter {
  private readonly store: SegmentStore;
  readonly database: string;
  /** Effective target block size (already clamped) */
  readonly blockTargetPoints: number;
  /** Effective fallback block lower bound (already clamped and not exceeding `blockTargetPoints`) */
  readonly blockMinPoints: number;
  /** Effective memory watermark (bytes) for unblocked points (already clamped) */
  readonly maxBufferBytes: number;
  /** Effective point count watermark for unflushed points (already clamped) */
  readonly maxPendingPoints: number;
  /** Block byte buffer pool (if injected, its lifetime belongs to the caller; if self-created, released by `close()`) */
  readonly bufferPool: BufferPool;

  /** Whether the buffer pool is self-created (decides whether `close()` disposes it) */
  private readonly ownsBufferPool: boolean;
  /** `fsync` the active segment after committed blocks (see `SegmentWriterOptions.fsyncSegments`) */
  private readonly fsyncSegments: boolean;
  /** Persist the per-block receive-time window (see `SegmentWriterOptions.receivedTime`) */
  private readonly receivedTime: boolean;
  /** Segment format version written for new blocks (1 or 2) */
  readonly formatVersion: 1 | 2;
  /** Optional per-block callback invoked after a block has been appended to the segment */
  private readonly onBlockAppended: ((pointCount: number) => void) | undefined;
  /** Blocks committed since the last segment `fsync` (drives the end-of-operation sync) */
  private blocksSinceSegmentFsync = 0;
  /** Per-metric unblocked buffer (the entry is removed once the buffer is emptied, avoiding memory growth on long runs) */
  private readonly buffers = new Map<string, MetricBuffer>();
  /** Value type locked on the metric's first write (persists for the writer's lifetime; cross-process locking awaits the S4 recovery flow) */
  private readonly lockedValueTypes = new Map<string, ValueType>();
  /** Incremented when a metric name is seen for the first time; Stats caches metric names by this generation */
  private metricGeneration = 0;
  /** The most recently seen date number, used for the cross-day test (null = not written yet) */
  private latestSeenDateNumber: number | null = null;
  /**
   * Per-metric highest accepted timestamp (session high-water mark). A point whose timestamp is strictly
   * earlier than this mark is a backfilled (out-of-order) point: its block gets `BLOCK_FLAG.backfill` and
   * its segment header `SEGMENT_HEADER_FLAG.hasBackfillBlock`.
   */
  private readonly highWaterTimestamps = new Map<string, number>();

  constructor(options: SegmentWriterOptions) {
    this.store = options.store;
    this.database = options.database;
    const requestedVersion = options.formatVersion ?? options.store.formatVersion ?? 1;
    if (requestedVersion !== 1 && requestedVersion !== 2) {
      throw new RtdbError(
        ERROR_CODE.Internal,
        `Unsupported segment format version (supported: 1, 2): ${String(requestedVersion)}`,
      );
    }
    this.formatVersion = requestedVersion as 1 | 2;
    this.fsyncSegments = options.fsyncSegments ?? true;
    this.receivedTime = options.receivedTime ?? this.formatVersion !== 2;
    this.onBlockAppended = options.onBlockAppended;
    const blockTargetPoints = clampEngineOption(
      'blockTargetPoints',
      options.blockTargetPoints ?? ENGINE_DEFAULTS.blockTargetPoints,
    );
    this.blockTargetPoints = blockTargetPoints;
    this.blockMinPoints = Math.min(
      clampEngineOption('blockMinPoints', options.blockMinPoints ?? ENGINE_DEFAULTS.blockMinPoints),
      blockTargetPoints,
    );
    this.maxBufferBytes = clampEngineOption(
      'maxBufferBytes',
      options.maxBufferBytes ?? ENGINE_DEFAULTS.maxBufferBytes,
    );
    this.maxPendingPoints = clampEngineOption(
      'maxPendingPoints',
      options.maxPendingPoints ?? ENGINE_DEFAULTS.maxPendingPoints,
    );

    this.ownsBufferPool = options.bufferPool === undefined;
    this.bufferPool = options.bufferPool ?? new BufferPool();
  }

  /* ---------- Write entry points ---------- */

  /**
   * Dry-run validation (**zero state change**): used by the upper layer (engine) to decide whether a batch can
   * be accepted **before** writing it to the WAL.
   *
   * Order is exactly the same as `append`: empty batch returns immediately -> `validateBatch` (naming/ts/value
   * range/type locking) -> `enforceBackpressure` (two-watermark projection).
   * A rejected batch produces no state change (no buffering, no value type locking, no flushing), so the caller
   * can safely drop it before the WAL append, fundamentally avoiding "rejected points still entering the WAL"
   * causing ghost data on replay after restart.
   */
  checkBatch(points: readonly WritePoint[]): void {
    if (points.length === 0) return;
    const { bytes } = this.validateBatch(points);
    this.enforceBackpressure(points.length, bytes);
  }

  /**
   * Append a batch of points: whole-batch validation -> two-watermark backpressure -> cross-day flushes the old
   * day's buffer first -> buffer -> primary trigger continuous block formation.
   *
   * Any rejection along the way (`E_INVALID_POINT` / `E_TYPE_MISMATCH` / `E_RATE_LIMITED`) does not modify any
   * buffer state.
   */
  append(points: readonly WritePoint[]): WriteResult {
    const result: WriterFlushResult = { blockCount: 0, pointCount: 0, sealedSegments: [] };
    if (points.length === 0) return { ...result, accepted: 0, backfilled: 0 };

    const { valueTypes: batchValueTypes, bytes: batchBytes } = this.validateBatch(points);
    this.enforceBackpressure(points.length, batchBytes);

    const firstDateNumber = dateNumberFromTimestamp(points[0].timestamp);
    const lastDateNumber = dateNumberFromTimestamp(points[points.length - 1].timestamp);
    if (this.latestSeenDateNumber !== null && firstDateNumber > this.latestSeenDateNumber) {
      // Cross-day: the old day's buffer must be flushed first (the active segment is still the old day's segment at this point), then write the new day's data to trigger day directory rotation
      const flushed = this.flushAll();
      result.blockCount += flushed.blockCount;
      result.pointCount += flushed.pointCount;
      result.sealedSegments.push(...flushed.sealedSegments);
    }
    this.latestSeenDateNumber =
      this.latestSeenDateNumber === null
        ? lastDateNumber
        : Math.max(this.latestSeenDateNumber, lastDateNumber);

    const receivedAt = Date.now();
    let batchBackfilled = 0;
    for (const point of points) {
      const buffer = this.requireBuffer(point.metricName, batchValueTypes);
      const highWater = this.highWaterTimestamps.get(point.metricName);
      const backfilled = highWater !== undefined && point.timestamp < highWater ? 1 : 0;
      if (backfilled === 1) batchBackfilled += 1;
      if (highWater === undefined || point.timestamp > highWater) {
        this.highWaterTimestamps.set(point.metricName, point.timestamp);
      }
      buffer.timestamps.push(point.timestamp);
      buffer.values.push(point.value);
      buffer.qualities.push(point.quality ?? QUALITY.good);
      buffer.backfilled.push(backfilled);
      buffer.bytes += pointCostBytes(buffer.valueType, point.value);
      if (buffer.receivedMin === null) buffer.receivedMin = receivedAt;
      buffer.receivedMax = receivedAt;
    }

    const staged: StagedBlock[] = [];
    const truncations: StagedTruncation[] = [];
    try {
      for (const metricName of batchValueTypes.keys()) {
        const buffer = this.buffers.get(metricName);
        if (buffer !== undefined) this.drainBuffer(buffer, false, staged, truncations);
      }
      this.appendStaged(staged, truncations, result);
    } finally {
      this.releaseStaged(staged);
    }
    // Blocks appended inside this append may already complete a WAL batch on the caller's side, so the
    // segment must be durable before `append()` returns (engine: append -> safe point).
    this.syncSegmentsIfNeeded();
    return { ...result, accepted: points.length, backfilled: batchBackfilled };
  }

  /**
   * 5s fallback block formation: only flushes metrics that have reached `blockMinPoints` (prevents sparse
   * high-frequency measurement points from producing many fragmented blocks)
   */
  flush(): WriterFlushResult {
    return this.flushMetrics(this.readyMetricNames());
  }

  /**
   * Metric names whose buffer reached `blockMinPoints` (fallback-flush candidates, in map order).
   *
   * Exposed so the periodic flush can be **sliced**: encoding a block is CPU work on the caller's thread, and
   * flushing every ready metric at once blocked the event loop for hundreds of milliseconds at high write rates
   * (44 metrics x ~2 300 points measured as a ~270ms stall every 5s). The engine snapshots this list and flushes
   * it a few metrics per event-loop turn instead.
   */
  readyMetricNames(): string[] {
    const names: string[] = [];
    for (const buffer of this.buffers.values()) {
      if (buffer.timestamps.length >= this.blockMinPoints) names.push(buffer.metricName);
    }
    return names;
  }

  /**
   * Flush the given metrics only (a slice of `readyMetricNames()`); unknown/emptied names are skipped, so a slice
   * taken before a concurrent append stays valid.
   *
   * Blocks appended by the call are made durable at the end unless `syncSegments` is false — a sliced sweep passes
   * false for every slice but the last, so one `fsync` covers the whole sweep instead of one per slice.
   */
  flushMetrics(metricNames: readonly string[], syncSegments = true): WriterFlushResult {
    const result: WriterFlushResult = { blockCount: 0, pointCount: 0, sealedSegments: [] };
    const staged: StagedBlock[] = [];
    const truncations: StagedTruncation[] = [];
    try {
      for (const metricName of metricNames) {
        const buffer = this.buffers.get(metricName);
        if (buffer === undefined || buffer.timestamps.length < this.blockMinPoints) continue;
        this.drainBuffer(buffer, true, staged, truncations);
      }
      this.appendStaged(staged, truncations, result);
    } finally {
      this.releaseStaged(staged);
    }
    if (syncSegments) this.syncSegmentsIfNeeded();
    return result;
  }

  /**
   * Drain the given metrics regardless of `blockMinPoints`.
   *
   * The engine calls this to break a stalled WAL safe point: a metric that stopped reporting keeps fewer than
   * `blockMinPoints` buffered, so the fallback flush never drains it, the FIFO head batch never completes, and
   * every WAL byte written after that batch stays retained forever.
   */
  forceFlushMetrics(metricNames: readonly string[]): WriterFlushResult {
    const result: WriterFlushResult = { blockCount: 0, pointCount: 0, sealedSegments: [] };
    const staged: StagedBlock[] = [];
    const truncations: StagedTruncation[] = [];
    try {
      for (const metricName of metricNames) {
        const buffer = this.buffers.get(metricName);
        if (buffer === undefined || buffer.timestamps.length === 0) continue;
        this.drainBuffer(buffer, true, staged, truncations);
      }
      this.appendStaged(staged, truncations, result);
    } finally {
      this.releaseStaged(staged);
    }
    this.syncSegmentsIfNeeded();
    return result;
  }

  /** Full flush: all buffers (regardless of whether the point count reaches the lower bound) form blocks; used for cross-day, `close()` and tests */
  flushAll(): WriterFlushResult {
    const result: WriterFlushResult = { blockCount: 0, pointCount: 0, sealedSegments: [] };
    const staged: StagedBlock[] = [];
    const truncations: StagedTruncation[] = [];
    try {
      for (const buffer of [...this.buffers.values()]) this.drainBuffer(buffer, true, staged, truncations);
      this.appendStaged(staged, truncations, result);
    } finally {
      this.releaseStaged(staged);
    }
    this.syncSegmentsIfNeeded();
    return result;
  }

  /**
   * Make the blocks appended since the last sync durable. Called once per write/flush operation (not per
   * block): one `fsync` amortized over all the blocks of a drain keeps the overhead at the WAL's own group
   * commit level, and the WAL safe point may only be advanced after this returns.
   */
  private syncSegmentsIfNeeded(): void {
    if (!this.fsyncSegments || this.blocksSinceSegmentFsync === 0) return;
    this.blocksSinceSegmentFsync = 0;
    this.store.fsyncActiveSegment(this.database);
  }

  /**
   * Close: full flush + seal the current active segment (idempotent; `close()` only finishes the data plane;
   * new segments can still be written afterwards)
   *
   * Releasing the buffer pool is **not done here** (see `dispose()`): after `close()` the writer can still be
   * used for the next day/segment; disposing the buffer pool along the way would make continued writes fail
   * because the pool has been released.
   */
  close(): WriterFlushResult {
    const result = this.flushAll();
    const sealed = this.store.sealActiveSegment(this.database);
    if (sealed !== null) result.sealedSegments.push(sealed);
    return result;
  }

  /**
   * Release the self-created buffer pool (idempotent; returns whether it was actually released). When a pool is
   * injected it is not disposed on the caller's behalf, and its lifetime still belongs to the caller.
   *
   * After this call the writer **can no longer write** (the pool has been released); the shutdown path (engine)
   * should call this method after the data `close()`.
   */
  dispose(): boolean {
    if (!this.ownsBufferPool) return false;
    return this.bufferPool.dispose();
  }

  /* ---------- Watermarks and state ---------- */

  /** Unblocked point count (one of the two-watermark backpressure criteria) */
  get pendingPointCount(): number {
    let total = 0;
    for (const buffer of this.buffers.values()) total += buffer.timestamps.length;
    return total;
  }

  /** Memory usage estimate for unblocked points (bytes, one of the two-watermark backpressure criteria) */
  get pendingBytes(): number {
    let total = 0;
    for (const buffer of this.buffers.values()) total += buffer.bytes;
    return total;
  }

  /** Number of metrics that still have an unblocked buffer */
  get bufferedMetricCount(): number {
    return this.buffers.size;
  }

  /** Unblocked point count of a metric */
  pendingPointsOf(metricName: string): number {
    return this.buffers.get(metricName)?.timestamps.length ?? 0;
  }

  /** Value type of a metric (including metrics that are locked but currently unbuffered); returns null if unknown */
  valueTypeOf(metricName: string): ValueType | null {
    return this.lockedValueTypes.get(metricName) ?? null;
  }

  /** Generation that changes only when a new metric name first appears (used by stats caching) */
  get metricNameGeneration(): number {
    return this.metricGeneration;
  }

  /** Names of metrics that currently still have an unblocked buffer (ascending; for queries to merge "accepted but not yet flushed" points) */
  bufferedMetricNames(): string[] {
    return [...this.buffers.keys()].sort((left, right) => (left < right ? -1 : left > right ? 1 : 0));
  }

  /**
   * Get a **copy** of a metric's currently unblocked buffered points (ascending by timestamp; equal timestamps
   * keep write order)
   *
   * Purpose: the query path merges "accepted but not yet flushed" points, making them visible immediately after
   * `writeBatch` (real-time database semantics); returns a new array and new point objects, so caller
   * modifications do not affect the internal buffer.
   */
  bufferedPointsOf(metricName: string): Point[] {
    const buffer = this.buffers.get(metricName);
    if (buffer === undefined) return [];
    const points: Point[] = new Array(buffer.timestamps.length);
    for (let index = 0; index < buffer.timestamps.length; index += 1) {
      const quality = buffer.qualities[index] ?? QUALITY.good;
      points[index] =
        quality === QUALITY.good
          ? { timestamp: buffer.timestamps[index], value: buffer.values[index] }
          : { timestamp: buffer.timestamps[index], value: buffer.values[index], quality };
    }
    points.sort((left, right) => left.timestamp - right.timestamp);
    return points;
  }

  /**
   * Server receive-time window of a metric's currently unblocked buffered points (ms epoch;
   * null = the buffer is empty or tracks no arrival window). O(1); used by the query path to
   * merge the window of "accepted but not yet flushed" points into the range response.
   */
  bufferedReceivedWindowOf(metricName: string): { min: number; max: number } | null {
    const buffer = this.buffers.get(metricName);
    if (buffer === undefined || buffer.receivedMin === null || buffer.receivedMax === null) return null;
    return { min: buffer.receivedMin, max: buffer.receivedMax };
  }

  /* ---------- Internals: validation and backpressure ---------- */

  /**
   * Whole-batch validation: returns this batch's metric -> value type (including in-batch consistency and
   * comparison with existing locks) and this batch's memory usage estimate; any illegal point throws (the
   * validation phase does not modify any state).
   */
  private validateBatch(points: readonly WritePoint[]): {
    valueTypes: Map<string, ValueType>;
    bytes: number;
  } {
    const batchValueTypes = new Map<string, ValueType>();
    let batchBytes = 0;
    for (let index = 0; index < points.length; index += 1) {
      const point = points[index];
      const valueType = validateWritePoint(point, index);
      batchBytes += pointCostBytes(valueType, point.value);
      const existing = batchValueTypes.get(point.metricName);
      if (existing === undefined) {
        batchValueTypes.set(point.metricName, valueType);
        continue;
      }
      if (existing !== valueType) {
        throw new RtdbError(
          ERROR_CODE.TypeMismatch,
          `metric ${point.metricName} has an inconsistent value type within the same batch: ${VALUE_TYPE_NAME[existing]} and ${VALUE_TYPE_NAME[valueType]} (index=${index})`,
        );
      }
    }
    for (const [metricName, valueType] of batchValueTypes) {
      const locked = this.lockedValueTypes.get(metricName);
      if (locked !== undefined && locked !== valueType) {
        throw new RtdbError(
          ERROR_CODE.TypeMismatch,
          `metric ${metricName} is locked on first write to ${VALUE_TYPE_NAME[locked]}, this write is ${VALUE_TYPE_NAME[valueType]}`,
        );
      }
    }
    return { valueTypes: batchValueTypes, bytes: batchBytes };
  }

  /**
   * Two-watermark backpressure (whichever comes first): if this batch makes "buffered amount + this batch"
   * exceed either watermark, reject the whole batch.
   *
   * The watermark test uses **projected values** (already buffered + this batch) rather than "buffer first,
   * then test" — this way rejection produces no state change and also avoids "blow up memory then roll back".
   * The single-batch limit (server layer `E_BATCH_TOO_LARGE` = 1,000,000 points) is always smaller than the
   * default point watermark (2,000,000), so a legal single batch is never wrongly rejected by the projection
   * scope.
   */
  private enforceBackpressure(batchPointCount: number, batchBytes: number): void {
    const projectedPointCount = this.pendingPointCount + batchPointCount;
    if (projectedPointCount > this.maxPendingPoints) {
      throw new RtdbError(
        ERROR_CODE.RateLimited,
        `Unflushed point count watermark exceeded: pending=${this.pendingPointCount}, batch=${batchPointCount}, maxPendingPoints=${this.maxPendingPoints}`,
      );
    }
    const projectedBytes = this.pendingBytes + batchBytes;
    if (projectedBytes > this.maxBufferBytes) {
      throw new RtdbError(
        ERROR_CODE.RateLimited,
        `Unblocked point memory watermark exceeded: pendingBytes=${this.pendingBytes}, batchBytes=${batchBytes}, maxBufferBytes=${this.maxBufferBytes}`,
      );
    }
  }

  /** Get (creating and locking if necessary) a metric's buffer */
  private requireBuffer(
    metricName: string,
    batchValueTypes: ReadonlyMap<string, ValueType>,
  ): MetricBuffer {
    const valueType = batchValueTypes.get(metricName);
    if (valueType === undefined) {
      throw new RtdbError(ERROR_CODE.Internal, `The batch is missing the value type for metric ${metricName}; cannot buffer`);
    }
    const existing = this.buffers.get(metricName);
    if (existing !== undefined) return existing;

    if (!this.lockedValueTypes.has(metricName)) {
      this.lockedValueTypes.set(metricName, valueType);
      this.metricGeneration += 1;
    }
    const buffer: MetricBuffer = {
      metricName,
      valueType,
      timestamps: [],
      values: [],
      qualities: [],
      backfilled: [],
      bytes: 0,
      receivedMin: null,
      receivedMax: null,
    };
    this.buffers.set(metricName, buffer);
    return buffer;
  }

  /* ---------- Internals: block formation ---------- */

  /**
   * Stage blocks for the buffered head points.
   *
   * `drainAll=false` (primary trigger): forms a block only when the remaining point count reaches one full
   * target block, leaving the remainder for next time;
   * `drainAll=true` (fallback / full flush): forms a block even when the remaining point count is below the
   * target block, until the buffer is emptied.
   *
   * The buffer head is truncated later, once every staged block of the flush reached the segment
   * (`appendStaged`), so an encoding failure leaves the buffers untouched.
   */
  private drainBuffer(
    buffer: MetricBuffer,
    drainAll: boolean,
    staged: StagedBlock[],
    truncations: StagedTruncation[],
  ): void {
    const total = buffer.timestamps.length;
    let consumed = 0;
    let releasedBytes = 0;
    while (consumed < total) {
      const remaining = total - consumed;
      if (!drainAll && remaining < this.blockTargetPoints) break;
      const count = Math.min(this.blockTargetPoints, remaining);
      releasedBytes += this.stageBlock(buffer, consumed, count, staged);
      consumed += count;
    }
    if (consumed > 0) truncations.push({ buffer, points: consumed, releasedBytes });
  }

  /**
   * Append the blocks staged by one flush in data-day order, then truncate the buffer heads they cover.
   *
   * Ordering matters at a day boundary: a block never spans days, so a flush whose buffers hold both the ending
   * and the new day produces one block per day and per metric. Appending them metric by metric seals the active
   * segment on every single block — one tiny single-block segment per metric in each day directory, once per
   * flush. Appending all older-day blocks first and all newer-day blocks last reduces that to one roll per day
   * transition.
   *
   * The caller releases the pooled block bytes afterwards (`releaseStaged`), so an append failure still returns
   * every borrowed buffer. A failed append leaves the heads buffered (the WAL still covers those points); the
   * blocks already appended in the same call stay on disk, which can duplicate those points until the caller
   * surfaces the I/O error.
   */
  private appendStaged(
    staged: StagedBlock[],
    truncations: StagedTruncation[],
    result: WriterFlushResult,
  ): void {
    if (staged.length > 1) staged.sort((left, right) => left.day - right.day);
    for (const item of staged) {
      // Every block now lives on a single day, so timestampMin picks the correct day directory.
      const opened = this.store.openActiveSegment(
        this.database,
        item.block.timestampMin,
        item.block.blockBytes.length,
      );
      if (opened.sealed !== null) result.sealedSegments.push(opened.sealed);

      // Set the segment header flag when the block has zlib whole-block wrapping (must be done before sealing, otherwise the in-memory header covered by the Footer CRC does not match the actual one)
      if (item.block.valueCodecId === CODEC_ID.zlibWrap) {
        this.store.setSegmentHeaderFlag(this.database, SEGMENT_HEADER_FLAG.zlibBlock);
      }
      if (item.block.backfilled) {
        this.store.setSegmentHeaderFlag(this.database, SEGMENT_HEADER_FLAG.hasBackfillBlock);
      }

      this.store.appendBlock(this.database, item.block.blockBytes, {
        metricName: item.metricName,
        pointCount: item.block.pointCount,
        timestampMin: item.block.timestampMin,
        timestampMax: item.block.timestampMax,
      });
      this.blocksSinceSegmentFsync += 1;
      result.blockCount += 1;
      result.pointCount += item.block.pointCount;
      this.onBlockAppended?.(item.block.pointCount);
    }
    for (const truncation of truncations) {
      const buffer = truncation.buffer;
      buffer.timestamps.splice(0, truncation.points);
      buffer.values.splice(0, truncation.points);
      buffer.qualities.splice(0, truncation.points);
      buffer.backfilled.splice(0, truncation.points);
      buffer.bytes -= truncation.releasedBytes;
      if (buffer.timestamps.length === 0) this.buffers.delete(buffer.metricName);
    }
  }

  /** Return every staged block's borrowed bytes to the pool (the store copies the bytes while appending) */
  private releaseStaged(staged: readonly StagedBlock[]): void {
    for (const item of staged) this.bufferPool.release(item.block.blockBytes);
  }

  /**
   * Encode the `count` points at `offset` (split by data day, stably sorted by timestamp) into staged blocks and
   * report the watermark bytes those points occupy.
   *
   * The drained points are **split by data day before encoding**: a block must never contain points from two
   * day directories. The read side prunes by day directory (`SegmentReader.locateBlocks`), so a block spanning
   * two days and filed under its earliest timestamp makes its newer points invisible to a query on the later
   * day — the "write now, backfill yesterday, write now again" loss. Splitting also keeps sealed segments
   * immutable: an out-of-order day is appended as a fresh capacity segment in its own day directory instead
   * of rewriting or re-sorting an already sealed one.
   */
  private stageBlock(
    buffer: MetricBuffer,
    offset: number,
    count: number,
    staged: StagedBlock[],
  ): number {
    const timestamps = buffer.timestamps.slice(offset, offset + count);
    const values = buffer.values.slice(offset, offset + count);
    const qualities = buffer.qualities.slice(offset, offset + count);
    const backfilledFlags = buffer.backfilled.slice(offset, offset + count);
    let releasedBytes = 0;
    for (const value of values) releasedBytes += pointCostBytes(buffer.valueType, value);

    // Defensive fallback: the arrival window is recorded on append; a null here can only come from a
    // path that bypassed `append` (kept for safety), stamped with the flush time instead.
    // On partial drains the window carries over and stays a **superset** of the remainder's actual
    // receive times (invariant: every point's receive time ∈ [receivedMin, receivedMax]).
    const receivedMin = buffer.receivedMin ?? Date.now();
    const receivedMax = buffer.receivedMax ?? receivedMin;

    for (const indices of groupIndicesByDay(timestamps)) {
      const dayTimestamps = new Array<number>(indices.length);
      const dayValues = new Array<Point['value']>(indices.length);
      const dayQualities = new Array<number>(indices.length);
      let dayBackfilled = false;
      for (let index = 0; index < indices.length; index += 1) {
        const source = indices[index];
        dayTimestamps[index] = timestamps[source];
        dayValues[index] = values[source];
        dayQualities[index] = qualities[source];
        if (backfilledFlags[source] === 1) dayBackfilled = true;
      }

      const block = encodeSegmentBlock(
        this.bufferPool,
        buffer.metricName,
        buffer.valueType,
        dayTimestamps,
        dayValues,
        dayQualities,
        receivedMin,
        receivedMax,
        dayBackfilled,
        this.receivedTime,
        this.formatVersion,
      );
      staged.push({
        metricName: buffer.metricName,
        day: dateNumberFromTimestamp(block.timestampMin),
        block,
      });
    }
    return releasedBytes;
  }
}

/* ---------- Internals: single-point validation ---------- */

/** Validate a single point and return the inferred value type; throws E_INVALID_POINT (with the in-batch index) on failure */
function validateWritePoint(point: WritePoint, index: number): ValueType {
  if (typeof point.timestamp !== 'number' || !Number.isInteger(point.timestamp)) {
    throw new RtdbError(
      ERROR_CODE.InvalidPoint,
      `The timestamp must be an integer number of milliseconds: index=${index}, value=${String(point.timestamp)}`,
    );
  }
  validateMetricName(point.metricName, index);

  const value = point.value;
  const valueType = inferValueType(value, index);
  switch (valueType) {
    case ValueType.Float64:
      if (!Number.isFinite(value as number)) {
        throw new RtdbError(
          ERROR_CODE.InvalidPoint,
          `f64 values must be finite numbers (NaN/Infinity are not supported): index=${index}, value=${String(value)}`,
        );
      }
      break;
    case ValueType.Int64: {
      const magnitude = (value as bigint) < 0n ? -(value as bigint) : (value as bigint);
      if (magnitude > BigInt(WRITE_LIMITS.int64MaxSafeInteger)) {
        throw new RtdbError(
          ERROR_CODE.InvalidPoint,
          `i64 value exceeds ±2^53 (to keep SDK numbers exact): index=${index}, value=${String(value)}`,
        );
      }
      break;
    }
    case ValueType.String: {
      const bytes = utf8ByteLength(value as string);
      if (bytes > WRITE_LIMITS.stringValueMaxBytes) {
        throw new RtdbError(
          ERROR_CODE.InvalidPoint,
          `string value exceeds the ${WRITE_LIMITS.stringValueMaxBytes}B UTF-8 limit: index=${index}, actual ${bytes}B`,
        );
      }
      break;
    }
    case ValueType.Bool:
      break;
    default:
      throw new RtdbError(ERROR_CODE.Internal, `Unknown value type: ${String(valueType)}`);
  }

  // Quality is a u8 bit field (Storage Design §3.1); the store/reject policy is applied by the engine, so the
  // writer only rejects values outside 0..255 (a bad batch fails as a whole with the point index).
  requireQualityValue(point.quality, index);

  return valueType;
}

/** Metric naming constraints: non-empty, <=512B UTF-8, forbids `\n` and NUL (aligned with Detailed Design §2.1) */
function validateMetricName(metricName: string, index: number): void {
  if (typeof metricName !== 'string' || metricName.length === 0) {
    throw new RtdbError(ERROR_CODE.BadMetricName, `The metric name cannot be empty: index=${index}`);
  }
  if (metricName.includes('\n') || metricName.includes('\0')) {
    throw new RtdbError(
      ERROR_CODE.BadMetricName,
      `The metric name must not contain newlines or NUL characters: index=${index}, metric=${JSON.stringify(metricName)}`,
    );
  }
  const bytes = utf8ByteLength(metricName);
  if (bytes > WRITE_LIMITS.metricNameMaxBytes) {
    throw new RtdbError(
      ERROR_CODE.BadMetricName,
      `The metric name exceeds the ${WRITE_LIMITS.metricNameMaxBytes}B UTF-8 limit: index=${index}, actual ${bytes}B`,
    );
  }
}

/** Value type inference (the single scope of the write entry point, see the Point comment in types.ts) */
function inferValueType(value: Point['value'], index: number): ValueType {
  switch (typeof value) {
    case 'number':
      return ValueType.Float64;
    case 'bigint':
      return ValueType.Int64;
    case 'boolean':
      return ValueType.Bool;
    case 'string':
      return ValueType.String;
    default:
      throw new RtdbError(
        ERROR_CODE.InvalidPoint,
        `Unsupported value type (only number/bigint/boolean/string): index=${index}, type=${typeof value}`,
      );
  }
}

/** UTF-8 byte length (no allocation: surrogate pairs count 4B, lone surrogates count 3B) */
export function utf8ByteLength(text: string): number {
  let bytes = 0;
  for (let index = 0; index < text.length; index += 1) {
    const code = text.charCodeAt(index);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && index + 1 < text.length) {
      bytes += 4;
      index += 1;
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

/** Single-point memory usage estimate (for watermark readings; not used for backpressure rejection) */
function pointCostBytes(valueType: ValueType, value: Point['value']): number {
  switch (valueType) {
    case ValueType.Float64:
    case ValueType.Int64:
      return TIMESTAMP_COST_BYTES + QUALITY_COST_BYTES + 8;
    case ValueType.Bool:
      return TIMESTAMP_COST_BYTES + QUALITY_COST_BYTES + 1;
    case ValueType.String:
      return (
        TIMESTAMP_COST_BYTES +
        QUALITY_COST_BYTES +
        STRING_BASE_COST_BYTES +
        (value as string).length * UTF16_BYTES_PER_CODE_UNIT
      );
    default:
      return TIMESTAMP_COST_BYTES + QUALITY_COST_BYTES + 8;
  }
}

/* ---------- Internals: block encoding ---------- */

interface EncodedSegmentBlock {
  /** Whole block bytes (block header ++ ts encoding ++ val encoding), can be passed directly to `store.appendBlock` */
  blockBytes: Uint8Array;
  pointCount: number;
  timestampMin: number;
  timestampMax: number;
  valueCodecId: number;
  /** Whether the block carries `BLOCK_FLAG.backfill` (at least one out-of-order point) */
  backfilled: boolean;
}

/** One encoded block staged by a flush, waiting for its append slot (see `appendStaged`) */
interface StagedBlock {
  metricName: string;
  /** Data day of the block, taken from its earliest timestamp; flushes append old days first */
  day: number;
  block: EncodedSegmentBlock;
}

/** Buffer head consumed by one metric's staged blocks; applied once every staged block reached the segment */
interface StagedTruncation {
  buffer: MetricBuffer;
  points: number;
  releasedBytes: number;
}

/**
 * Encode one data block (timestamps within the block are stably sorted ascending; `timestampRawLength` /
 * `valueRawLength` take the **on-disk payload byte count**, which the read side uses to split BlockData; the
 * decompressed length must not be filled in).
 *
 * Block bytes are borrowed from `pool` (the length is exactly the total block byte count); the caller is
 * responsible for returning them after flushing.
 */
function encodeSegmentBlock(
  pool: BufferPool,
  metricName: string,
  valueType: ValueType,
  unsortedTimestamps: readonly number[],
  unsortedValues: readonly Point['value'][],
  unsortedQualities: readonly number[],
  receivedMin: number,
  receivedMax: number,
  backfilled: boolean,
  includeReceivedTime: boolean,
  formatVersion: 1 | 2,
): EncodedSegmentBlock {
  const count = unsortedTimestamps.length;
  if (count < 1) {
    throw new RtdbError(ERROR_CODE.Internal, `The block point count cannot be 0: metric=${metricName}`);
  }

  const sorted = sortByTimestamp(unsortedTimestamps, unsortedValues, unsortedQualities);
  const timestampEncoded = encodeTimestamps(sorted.timestamps, count);
  const encodedValues = encodeValues(
    valueType,
    toEncodableValues(valueType, sorted.values, count),
    count,
  );

  // Quality section: omitted when every point is Good (flag bit2 clear); format v2 encodes a sparse
  // section when it is smaller (flag bit4, length in the header reserved field), while v1 and the
  // large fallback keep one u8 per point in timestamp order.
  const quality = encodeBlockQualitySection(sorted.qualities, formatVersion);
  const qualityBytes = quality.bytes;

  // Server receive-time window: 16B appended after BlockData/quality (flag bit3), included in the CRC scope
  let receivedBytes: Uint8Array | null = null;
  if (includeReceivedTime) {
    receivedBytes = new Uint8Array(BLOCK_RECEIVED_WINDOW_SIZE);
    const receivedView = new DataView(receivedBytes.buffer);
    receivedView.setBigInt64(0, BigInt(Math.trunc(receivedMin)), true);
    receivedView.setBigInt64(8, BigInt(Math.trunc(receivedMax)), true);
  }

  const timestampMin = sorted.timestamps[0];
  const timestampMax = sorted.timestamps[count - 1];
  const blockHeader = encodeBlockHeader({
    metricName,
    pointCount: count,
    valueType,
    timestampCodecId: TIMESTAMP_CODEC_ID,
    valueCodecId: encodedValues.codecId,
    timestampRawLength: timestampEncoded.length,
    valueRawLength: encodedValues.payload.length,
    timestampMin,
    timestampMax,
    flags:
      (receivedBytes === null ? 0 : BLOCK_FLAG.receivedTime) |
      (qualityBytes === null ? 0 : BLOCK_FLAG.qualityPresent | (quality.sparse ? BLOCK_FLAG.qualitySparse : 0)) |
      (backfilled ? BLOCK_FLAG.backfill : 0),
    reserved: quality.sparse && qualityBytes !== null ? qualityBytes.length : 0,
    crc32: blockDataCrc32Full(timestampEncoded, encodedValues.payload, qualityBytes, receivedBytes),
  });

  const blockParts: Uint8Array[] = [blockHeader, timestampEncoded, encodedValues.payload];
  if (qualityBytes !== null) blockParts.push(qualityBytes);
  if (receivedBytes !== null) blockParts.push(receivedBytes);

  return {
    blockBytes: concatBytes(pool, blockParts),
    pointCount: count,
    timestampMin,
    timestampMax,
    valueCodecId: encodedValues.codecId,
    backfilled,
  };
}

/**
 * Group drained point indices by their **data day**, with the days in ascending order.
 *
 * Ascending days leave the active segment on the newest day after a flush, which avoids an extra seal/create
 * round trip on the next ordinary write. Inside a group the original write order is preserved, so equal
 * timestamps keep their arrival order through the block's stable sort.
 */
function groupIndicesByDay(timestamps: readonly number[]): number[][] {
  const count = timestamps.length;
  if (count === 0) return [];

  // Fast path: when the earliest and latest timestamps share a day, every point in between does too
  // (local day boundaries are monotonic). This keeps the ordinary single-day block at two Date
  // constructions instead of one per point on the hot write path.
  let minTimestamp = timestamps[0];
  let maxTimestamp = timestamps[0];
  for (let index = 1; index < count; index += 1) {
    const timestamp = timestamps[index];
    if (timestamp < minTimestamp) minTimestamp = timestamp;
    if (timestamp > maxTimestamp) maxTimestamp = timestamp;
  }
  const minDay = dateNumberFromTimestamp(minTimestamp);
  if (minDay === dateNumberFromTimestamp(maxTimestamp)) {
    const indices = new Array<number>(count);
    for (let index = 0; index < count; index += 1) indices[index] = index;
    return [indices];
  }

  const groups = new Map<number, number[]>();
  for (let index = 0; index < count; index += 1) {
    const dateNumber = dateNumberFromTimestamp(timestamps[index]);
    const group = groups.get(dateNumber);
    if (group === undefined) groups.set(dateNumber, [index]);
    else group.push(index);
  }
  const dateNumbers = [...groups.keys()].sort((left, right) => left - right);
  return dateNumbers.map((dateNumber) => groups.get(dateNumber) as number[]);
}

/** Stable ascending sort of block timestamps (equal timestamps keep write order; quality flags follow) */
function sortByTimestamp(
  timestamps: readonly number[],
  values: readonly Point['value'][],
  qualities: readonly number[],
): { timestamps: number[]; values: Array<Point['value']>; qualities: number[] } {
  const order = new Array<number>(timestamps.length);
  for (let index = 0; index < timestamps.length; index += 1) order[index] = index;
  order.sort((left, right) => timestamps[left] - timestamps[right]);

  const sortedTimestamps = new Array<number>(timestamps.length);
  const sortedValues = new Array<Point['value']>(timestamps.length);
  const sortedQualities = new Array<number>(timestamps.length);
  for (let index = 0; index < order.length; index += 1) {
    const source = order[index];
    sortedTimestamps[index] = timestamps[source];
    sortedValues[index] = values[source];
    sortedQualities[index] = qualities[source] ?? QUALITY.good;
  }
  return { timestamps: sortedTimestamps, values: sortedValues, qualities: sortedQualities };
}

/** Buffered values -> encoder input container (four narrow types, avoiding the encoder doing Number/BigInt round-trips point by point) */
function toEncodableValues(
  valueType: ValueType,
  values: readonly Point['value'][],
  count: number,
): EncodableValues {
  switch (valueType) {
    case ValueType.Float64: {
      const out = new Float64Array(count);
      for (let index = 0; index < count; index += 1) out[index] = values[index] as number;
      return out;
    }
    case ValueType.Int64: {
      const out = new BigInt64Array(count);
      for (let index = 0; index < count; index += 1) out[index] = values[index] as bigint;
      return out;
    }
    case ValueType.Bool: {
      const out = new Uint8Array(count);
      for (let index = 0; index < count; index += 1) out[index] = values[index] === true ? 1 : 0;
      return out;
    }
    case ValueType.String:
      // The value type is locked to string and the content must be string (guaranteed by the same-batch validation); this is only a container type narrowing
      return values as unknown as readonly string[];
    default:
      throw new RtdbError(ERROR_CODE.Internal, `Unknown value type: ${String(valueType)}`);
  }
}

/** Concatenate byte segments in order (capacity is borrowed from `pool` with length exactly the sum of parts; the caller returns it after flushing) */
function concatBytes(pool: BufferPool, parts: readonly Uint8Array[]): Uint8Array {
  let total = 0;
  for (const part of parts) total += part.length;
  const out = pool.acquire(total);
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}
