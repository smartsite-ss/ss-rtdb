// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Engine facade: the `RtdbEngine` public API (aligned with Detailed Design v2.0 §2.2, §2.6, §2.8, §2.9)
 *
 * Responsibility: string together "data root lock -> startup recovery -> WAL orchestration -> segment
 * write/read -> retention policy -> backup/restore" into an in-process singleton form (form A).
 *
 * Write path orchestration (§2.6, the landing point of the consistency point — `writer` does not hold the WAL;
 * batches and safe points are orchestrated by this layer):
 *   1. `writer.checkBatch(points)`: whole-batch validation + two-watermark backpressure (**zero state change**)
 *   2. In-batch `(metricName, timestamp)` dedupe (keep the first, count `duplicatePointCount`)
 *   3. `wal.append(deduped)`: the consistency point — recoverable by power loss from here on
 *   4. `writer.append(deduped)`: buffer + primary block trigger + segment append
 *   5. `recordBatch` records the ledger -> `tryCompleteBatches` completion decision -> `wal.completeBatch` +
 *      `commitSafePoint`
 *
 * Batch completion decision (prefix property): `writer.flush` always dequeues from the buffer head, so for each
 * metric in the batch, as long as
 *   `appendedByMetric(metric) - writer.pendingPointsOf(metric) >= this batch's cumulative appended count`
 * the batch's points on that metric have all landed in segments. When the FIFO head is satisfied, the batch is
 * complete and the safe point advances (§2.5).
 *
 * Query four primitives: in-segment points are read by `SegmentReader` with three layers of pruning; **and the
 * currently unblocked buffered points of each database's writer are merged** (`bufferedPointsOf`), so that a
 * query immediately after `writeBatch` sees the data (real-time database semantics; for the same `(metric, ts)`,
 * segments win).
 *
 * Retention and operations (§2.9, S7): `runRetention` deletes expired **entire day directories** per
 * `retentionDays` (database-level override wins, 0 = permanent), archiving as tar.gz before deletion as needed;
 * `backup` / `restore` are implemented as "whole-database directory replacing copy"; after restore, that
 * database's startup recovery is rerun and the WAL replayed. Before deletion and replacement, that database's
 * segment handles, WAL day-file handles, and decoded block cache are forcibly released (on Windows a file being
 * opened cannot have its directory entry deleted).
 *
 * IO scope: internally always uses `node:fs` synchronous primitives (unit-test determinism + no interleaving
 * with the 5s timer); the public API is uniformly wrapped as `Promise` (§2.2).
 */

import { existsSync, mkdirSync, readFileSync, statfsSync, unlinkSync, writeFileSync } from 'node:fs';
import { availableParallelism, totalmem } from 'node:os';
import { join, resolve } from 'node:path';
import { PerformanceObserver } from 'node:perf_hooks';

import { ERROR_CODE, RtdbError } from './errors.ts';
import {
  QUALITY,
  QUALITY_SOURCE,
  composeQuality,
  isQualityStored,
  normalizeQualityPolicy,
  qualityReasonOf,
  qualitySeverityOf,
} from './quality.ts';
import type { QualityOnReject, QualitySeverity, QualityStorePolicy } from './quality.ts';
import {
  DATABASE_METRICS_FILE_NAME,
  dateNumberFromTimestamp,
  formatDateFolderName,
  nextDayTimestampFromDateNumber,
  parseDateFolderName,
  timestampFromDateNumber,
} from './format.ts';
import type { SegmentBlockIndexEntry } from './format.ts';
import { DataRootLock } from './lock.ts';
import { compareUtf8Bytes, dayDirectoryHasPersistableInventory, loadDayMetrics } from './day-metrics.ts';
import {
  DATABASE_METRICS_VERSION,
  computeDatabaseMetricsFingerprint,
  normalizeDatabaseMetricInfo,
  readValidDatabaseMetricsFile,
  refreshDatabaseMetrics,
  writeDatabaseMetricsFile,
} from './database-metrics.ts';
import type { DatabaseMetricInfo, DatabaseMetricsFileRecord, DatabaseMetricsRefreshResult } from './database-metrics.ts';
import { METRIC_ALIASES_FILE_NAME, readMetricAliases, resolveMetricAlias as followMetricAlias } from './metric-alias.ts';
import { queryTagIndex } from './tag-index.ts';
import { BufferPool } from './pool.ts';
import { recoverDataRoot } from './recovery.ts';
import type { DatabaseRecoveryReport } from './recovery.ts';
import {
  ARCHIVE_DIRECTORY_NAME,
  RETENTION_SWEEP_INTERVAL_MS,
  archiveDayDirectory,
  copyDayDirectoriesReplacing,
  copyDirectoryReplacing,
  deleteDayDirectory,
  effectiveRetentionDays,
  isDayDirectoryExpired,
  mergeDayDirectories,
  readRetentionPolicyFile,
  writeRetentionPolicyFile,
} from './retention.ts';
import type { RetentionPolicy, RetentionPrefixRule, RetentionSweepResult } from './retention.ts';
import { normalizeRollupOptions } from './rollup.ts';
import type { RollupOptions, RollupResult } from './rollup.ts';
import { SegmentReader } from './segment-reader.ts';
import { SegmentStore } from './segment-store.ts';
import { SegmentWriter } from './segment-writer.ts';
import {
  DEFAULT_RANGE_LIMIT,
  ENGINE_DEFAULTS,
  ValueType,
  clampEngineOption,
} from './types.ts';
import type {
  AggregateType,
  AggregateWindow,
  AtPoint,
  EngineOptionName,
  EngineOptions,
  Point,
  RangeOptions,
  Series,
  WritePoint,
} from './types.ts';
import { WAL_ADOPTED_BATCH_ID, WriteAheadLog } from './wal.ts';
import type { WalEntry } from './wal.ts';

/* ---------- Constants ---------- */

/** Maximum number of windows returned by a single aggregate call (prevents a window explosion from too small a `windowMs`; exceeding the limit throws `E_INVALID_RANGE`) */
export const MAX_AGGREGATE_WINDOWS = 100_000;

/** Maximum number of timestamps accepted by one `queryAt` call (exceeding throws `E_INVALID_POINT`) */
export const MAX_QUERY_AT_TIMESTAMPS = 10_000;

/**
 * Maximum number of metric names accepted by one `queryLastMany` call (exceeding throws `E_INVALID_RANGE`).
 *
 * Sized for a console page: a dashboard asks for the metrics it just listed, so the batch stays in the same order
 * of magnitude as one page (a 10 000-metric inventory is paged at ≤500 rows and refreshed page by page).
 */
export const MAX_QUERY_LAST_METRICS = 1_000;

/** Milliseconds per day (day-expanding search step for the nearest-point helpers) */
const DAY_MS = 86_400_000;

/** Per-database retention policy file name (listed under the database directory, atomically written by `setRetention`; §6.2.1) */
export const RETENTION_FILE_NAME = 'retention.json';

/** Per-database quality store policy file name (`{"store":"good"}`; overrides the global `quality.store`, Storage Design §3.1.5) */
export const QUALITY_FILE_NAME = 'quality.json';

/**
 * Backup manifest file name (only written by range backups)
 *
 * It describes which day directories the backup contains, so `restore` can merge instead of replacing the whole
 * database. The name is not a day-directory pattern and is not a known data file, so startup recovery, metrics
 * and the retention sweep all ignore it.
 */
export const BACKUP_MANIFEST_FILE_NAME = 'manifest.json';

/** Manifest of a range backup (`manifest.json` inside `{targetDir}/{database}`) */
export interface BackupManifest {
  version: 1;
  tool: 'ss-rtdb';
  database: string;
  mode: 'range';
  startDay: number;
  endDay: number;
  days: number[];
  createdAt: string;
}

/** Options of `rebuildMetricMetadata` (inclusive day range; omitted side = unbounded) */
export interface MetricMetadataRebuildOptions {
  /** First day to rebuild (`yyyyMMdd`, local time) */
  startDay?: number;
  /** Last day to rebuild (`yyyyMMdd`, local time; inclusive) */
  endDay?: number;
}

/** Result of `rebuildMetricMetadata` */
export interface MetricMetadataRebuildResult {
  database: string;
  /** Effective start day selector (`null` = unbounded) */
  startDay: number | null;
  /** Effective end day selector (`null` = unbounded) */
  endDay: number | null;
  /** Day numbers actually rebuilt from segments (ascending) */
  rebuiltDays: number[];
  /** Distinct metric count after the rebuild */
  metricCount: number;
}

/** Number of most recent query latencies kept for the `status.query.*` percentiles (ring window over successful queries) */
export const QUERY_LATENCY_SAMPLE_WINDOW = 1024;

/**
 * Upper bounds of the `rtdb_block_points` histogram buckets (points per block appended to a segment).
 * The last bucket is implicit `+Inf` (all blocks whose point count exceeds the final bound).
 */
export const BLOCK_POINT_BUCKETS: readonly number[] = [64, 256, 1024, 4096, 16384, 65536] as const;

/** Bytes per MiB (base of `status.cache.heapUsedMb` / `externalMb` and `status.memory.*Mb`) */
const MEBIBYTE = 1024 * 1024;

/**
 * Minimum wall-clock window between two CPU usage samples.
 *
 * `/status` and `/metrics` both call `stats()`, so a scraper and the console can interleave. Re-sampling on every
 * call would shrink the window to a few milliseconds (noise) and let one consumer starve the other; below this
 * threshold the previous percentage is returned unchanged while the cumulative counters still advance.
 */
const CPU_SAMPLE_MIN_INTERVAL_MS = 1_000;

/** Maximum age of the cached today-directory byte total before `stats()` re-statts the directories */
const STATS_CACHE_TTL_MS = 1_000;

/** Logical CPU count of the host — denominator of `cpu.systemPercent` (fixed for the process lifetime) */
const HOST_CPU_COUNT = Math.max(1, availableParallelism());

/** Host total memory — denominator of `memory.systemPercent` (fixed for the process lifetime) */
const HOST_TOTAL_MEMORY_BYTES = totalmem();

/** Percentage fields are rounded to 2 decimals (they are display values, not accounting data) */
function roundPercent(value: number): number {
  return Math.round(value * 100) / 100;
}

/**
 * Metric buffers flushed per event-loop turn by the periodic fallback flush.
 *
 * Encoding a block is synchronous CPU work (a 2 300-point block is a few milliseconds; 44 metrics in one turn
 * measured as a ~270ms stall every 5 s at 20k points/s, visible as p99 spikes on every query). Slicing keeps the
 * longest single block to a handful of block encodes while still finishing a sweep in well under one interval.
 */
const FLUSH_SLICE_METRICS = 2;

/**
 * Consecutive fallback sweeps a blocked metric may keep an unchanged pending point count before it is
 * force-flushed.
 *
 * The safe point only moves past a batch once every metric of that batch reached a segment. A metric that
 * stopped reporting keeps fewer than `blockMinPoints` buffered, the fallback flush never drains it, the FIFO
 * head never completes, and every WAL byte written after that batch is retained forever. At the default 5 s
 * cadence twelve sweeps are about one minute: idle metrics release the safe point promptly, while metrics
 * that keep growing are left alone so they can form normal blocks instead of tiny forced flushes.
 */
export const SAFE_POINT_STALL_SWEEPS = 12;

/**
 * Maximum number of fallback sweeps a growing blocked metric may still hold the FIFO head without reaching
 * `blockMinPoints`.
 *
 * At the default 5 s cadence 180 sweeps are about fifteen minutes: long enough for a slow metric to reach
 * `blockMinPoints` on its own (~70+ points/minute), short enough to bound WAL retention for very sparse
 * metrics.
 */
export const SAFE_POINT_STALL_MAX_AGE_SWEEPS = 180;

/**
 * Points converted and appended per startup replay chunk.
 *
 * A crash window can leave tens of millions of WAL entries. Building one `WritePoint[]` for the whole
 * window doubles the peak memory (the recovered entries are already in memory) and can push a small
 * host into swap thrash before the first block is written. Chunking keeps the transient array bounded;
 * the adopted batch is still completed once, after every chunk is durable.
 */
const REPLAY_CHUNK_POINTS = 64 * 1024;

/* ---------- Public types ---------- */

/** Engine runtime metrics (status output, per Detailed Design §3.4) */
export interface EngineStats {
  /** Milliseconds elapsed since `open()` */
  uptimeMs: number;
  /** Number of databases under the data root (including ones created this session) */
  databases: number;
  /** Number of metrics across all databases (in-segment index + unblocked buffer) */
  metrics: number;
  write: {
    /** Points accepted into the buffer this session (including recovery replay) */
    acceptedPoints: number;
    /** Currently unblocked points */
    bufferedPoints: number;
    /** Duplicate points silently discarded this session */
    duplicatePoints: number;
    /** Points accepted as out-of-order backfill this session (timestamp earlier than the metric's high-water mark) */
    backfilledPoints: number;
    /** Points discarded by the quality store policy this session (`quality.onReject='drop'` only) */
    qualityDropped: number;
    /** Session-average accepted points per second (`acceptedPoints` / seconds since the first write; 0 before it) */
    pointsPerSec: number;
  };
  wal: {
    /** WAL unreleased bytes */
    pendingBytes: number;
    /** Number of outstanding batches */
    outstandingBatches: number;
    /** Points in outstanding batches (accepted but not yet flushed into segments) */
    pendingPoints: number;
    /** Epoch ms of the last WAL group fsync (0 = no fsync yet / `fsyncPolicy != 'wal'`) */
    lastFsyncMs: number;
  };
  segments: {
    /** Current live segment file handle count (including the active segment write-side handle) */
    openFiles: number;
    /** Bytes occupied by today's day directories across all databases (`.seg` + `.idx` + `.wal`) */
    bytesToday: number;
  };
  cpu: {
    /**
     * Process CPU usage measured between two consecutive `stats()` samples, in percent of one core
     * (`process.cpuUsage()` delta / wall-clock delta; may exceed 100 on a multi-core host).
     */
    percent: number;
    /** The same usage normalized by the host's logical CPU count ([0,100]; whole-machine share) */
    systemPercent: number;
    /** Cumulative process user CPU time since `open()` (ms) */
    userMs: number;
    /** Cumulative process kernel CPU time since `open()` (ms) */
    systemMs: number;
  };
  memory: {
    /** Resident set size (`process.memoryUsage().rss`, MiB) — the process footprint the OS actually holds */
    rssMb: number;
    /** V8 heap total, i.e. the heap the GC currently keeps committed (MiB) */
    heapTotalMb: number;
    /** V8 heap used (MiB) */
    heapUsedMb: number;
    /** External memory including ArrayBuffers (MiB) */
    externalMb: number;
    /** Host total memory (MiB) — denominator of `systemPercent` */
    systemTotalMb: number;
    /** RSS / host total memory ([0,100]) */
    systemPercent: number;
    /** `heapUsedMb` / `heapTotalMb` ([0,100]) */
    heapPercent: number;
  };
  cache: {
    /** Decoded block cache entries */
    blocks: number;
    /** Decoded block cache hit rate this session ([0,1]; 0 when there has been no lookup) */
    blockHitRate: number;
    /** Node heap used (MiB, `process.memoryUsage().heapUsed`) */
    heapUsedMb: number;
    /** Node external memory including ArrayBuffers (MiB, `process.memoryUsage().external`) */
    externalMb: number;
  };
  gc: {
    /** GC cycles observed since `open()` (0 when GC observation is unavailable) */
    count: number;
    /** Cumulative GC pause (ms) since `open()` */
    totalMs: number;
    /** Longest single GC pause (ms) since `open()` */
    maxMs: number;
  };
  query: {
    /** Successful queries executed since `open()` */
    count: number;
    /** Latency percentiles (ms) over the most recent `QUERY_LATENCY_SAMPLE_WINDOW` queries */
    p50Ms: number;
    p95Ms: number;
    p99Ms: number;
    maxMs: number;
  };
  blocks: {
    /** Blocks appended to segment storage since `open()` */
    count: number;
    /** Total points across those blocks */
    sumPoints: number;
    /**
     * Cumulative block counts per `BLOCK_POINT_BUCKETS` bound, followed by the final `+Inf` bucket
     * (length = `BLOCK_POINT_BUCKETS.length + 1`; last element equals `count`)
     */
    buckets: number[];
    /** Average points per appended block (0 before the first block; 2-decimal rounding) */
    avgPoints: number;
  };
}

/** Metric summary (`listMetrics` item) */
export interface MetricSummary {
  metricName: string;
  /** Earliest timestamp (ms epoch) */
  firstTs: number;
  /** Latest timestamp (ms epoch) */
  lastTs: number;
  /** Value type locked on the metric's first write (read from its first block header; null when unknown) */
  valueType: ValueType | null;
}

/** Per-metric index statistics (management API; aggregated from `.idx`/rebuilt indexes, no payload decode) */
export interface DatabaseMetricStats {
  metricName: string;
  /** Earliest timestamp (ms epoch); `0` when the metric only exists in the unflushed write buffer */
  firstTs: number;
  /** Latest timestamp (ms epoch); `0` when the metric only exists in the unflushed write buffer */
  lastTs: number;
  /** Value type locked by the first write; `null` when no block could be probed (buffered-only metric) */
  valueType: ValueType | null;
  /** Stored points (sum of index entry point counts; excludes the unflushed buffer) */
  points: number;
  /** Block count (index entries) */
  blocks: number;
  /** Whole-block byte count (index entry lengths) */
  bytes: number;
}

/** Per-database runtime snapshot used by the management console (`GET /api/v1/databases/{db}`) */
export interface DatabaseRuntimeStats {
  /** Ascending by metric name */
  metrics: DatabaseMetricStats[];
  /** Sum of `metrics[].points` */
  points: number;
  range: { firstTs: number | null; lastTs: number | null };
  segments: { count: number; sealed: number; active: number };
  wal: { pendingBytes: number; outstandingBatches: number };
  /** Database override (`days`) and the effective policy (`days ?? global default`); `0` = keep forever */
  retention: { days: number | null; effectiveDays: number };
}

/** Day-granular backup range (`yyyyMMdd`, local timezone, both ends inclusive) */
export interface BackupRange {
  startDay: number;
  endDay: number;
  /** Number of day directories actually copied */
  dayCount: number;
  /** Timestamp of 00:00:00.000 on `startDay` (local time; the range is inclusive) */
  startTimestamp: number;
  /** Timestamp of 23:59:59.999 on `endDay` (local time) */
  endTimestamp: number;
}

/** Optional day-granular selection for `backup`; both fields omitted = whole database */
export interface BackupOptions {
  /** First day to include (`yyyyMMdd`); `null`/omitted = from the earliest day directory */
  startDay?: number | null;
  /** Last day to include (`yyyyMMdd`); `null`/omitted = through the latest day directory */
  endDay?: number | null;
}

/** Backup result (`backup` output, §2.9) */
export interface BackupResult {
  database: string;
  /** Backup landing directory (= `{targetDir}/{database}`) */
  targetDirectory: string;
  /** Number of files copied (sealed segments + the current day's active segment snapshot + `.idx` + `.wal` + retention policy file) */
  fileCount: number;
  /** Number of bytes copied */
  totalBytes: number;
  /** `true` when only a subset of day directories was copied; restore then **merges** instead of replacing */
  partial?: boolean;
  /** Effective range of a range backup (absent for a whole-database backup) */
  range?: BackupRange;
  /** Day directories copied, ascending (present for range backups) */
  days?: number[];
}

/** Restore result (`restore` output, §2.9) */
export interface RestoreResult {
  database: string;
  /** Backup source directory (= `{targetDir}/{database}`) */
  sourceDirectory: string;
  fileCount: number;
  totalBytes: number;
  /** `replace` = whole-database replacement; `merge` = range backup merged into the existing database */
  mode?: 'replace' | 'merge';
  /** Day directories written by a merge restore, ascending */
  days?: number[];
}

/* ---------- Internal types ---------- */

/** Outstanding batch ledger item: `cumulativeByMetric` = the cumulative appended point count per metric up to and including this batch */
interface OutstandingBatch {
  batchId: number;
  cumulativeByMetric: Map<string, number>;
}

/** Per-database runtime context: write-side writer, WAL, and batch ledger */
interface DatabaseContext {
  database: string;
  writer: SegmentWriter;
  wal: WriteAheadLog;
  /** Cumulative points appended into the buffer (per metric; the base of the completion decision) */
  appendedByMetric: Map<string, number>;
  /** FIFO outstanding batches */
  outstandingBatches: OutstandingBatch[];
  /**
   * Progress of blocked metrics while the FIFO head is incomplete: how many sweeps their pending buffer
   * stayed unchanged (idle) and how old the buffered head is (age). Only idle or too-old metrics are
   * force-flushed; growing metrics keep accumulating toward `blockMinPoints` / `blockTargetPoints`.
   */
  stallStates: Map<string, MetricStallState>;
}

/** One blocked metric's progress between fallback sweeps */
interface MetricStallState {
  pendingPoints: number;
  idleSweeps: number;
  ageSweeps: number;
}

/** Cached metric-name set used by `stats()`; keyed by the writer's first-seen metric generation */
interface MetricNameSnapshot {
  generation: number;
  names: Set<string>;
}

/**
 * Cached metric-count union per database (see `metricCount`).
 *
 * Valid while the writer's metric-name generation and the set of existing day directories are unchanged;
 * retention (day deletion), restore and context close/rotation invalidate it explicitly.
 */
interface MetricCountCacheEntry {
  generation: number;
  dateNumbers: number[];
  todayDateNumber: number;
  activeDateNumber: number | null;
  names: Set<string>;
}

/* ---------- Engine ---------- */

export class RtdbEngine {
  /** Data root directory (absolute path) */
  readonly dataDir: string;

  /** Effective global default retention days (already clamped) */
  readonly retentionDays: number;
  readonly segmentMaxBytes: number;
  readonly segmentMaxPerDay: number;
  readonly blockTargetPoints: number;
  readonly blockMinPoints: number;
  readonly flushIntervalMs: number;
  readonly maxBufferBytes: number;
  readonly maxPendingPoints: number;
  readonly cacheBlocks: number;
  readonly cacheFdGroups: number;
  readonly walEnabled: boolean;
  /** Persist the per-block server receive-time window (default true for v1, false for v2) */
  readonly receivedTime: boolean;
  /** Segment format version written for new segments (1 default, 2 opt-in) */
  readonly formatVersion: 1 | 2;
  readonly fsyncPolicy: 'wal' | 'none';
  /** Disk low-watermark write guard in bytes (already clamped; 0 = disabled) */
  readonly minFreeBytes: number;
  /** Archive landing directory (absolute path; default `{dataDir}/archive`) */
  readonly archiveDir: string;
  /** Whether to archive each whole day as tar.gz before expiration deletion */
  readonly archiveBeforeDelete: boolean;
  /** Global quality store threshold (already normalized; per-database `quality.json` overrides it) */
  readonly qualityStore: QualityStorePolicy;
  /** Behavior below the store threshold: `'reject'` the whole batch or `'drop'` the affected points */
  readonly qualityOnReject: QualityOnReject;
  /** Scheduled rollup options (already normalized; disabled by default) */
  readonly rollup: RollupOptions;

  private readonly store: SegmentStore;
  private readonly reader: SegmentReader;
  private readonly lock: DataRootLock;
  private readonly bufferPool: BufferPool;

  private readonly contexts = new Map<string, DatabaseContext>();
  /** Per-database retention overrides (read from `retention.json`; used by the S7 retention sweep path) */
  private readonly retentionByDatabase = new Map<string, number>();
  /** Per-database metric-prefix retention rules (read from `retention.json` `prefixes`) */
  private readonly retentionPrefixesByDatabase = new Map<string, RetentionPrefixRule[]>();
  /** Per-database quality store overrides (read from `quality.json`; `store` only, `onReject` stays global) */
  private readonly qualityStoreByDatabase = new Map<string, QualityStorePolicy>();
  /** Per-database metric alias maps (read from `aliases.json`, cached lazily) */
  private readonly metricAliasCache = new Map<string, Record<string, string>>();
  /** Metric names cached for `stats()`; avoids a full segment-index scan on every status scrape */
  private readonly metricSnapshots = new Map<string, MetricNameSnapshot>();
  /** Distinct metric-name union cached per database for `metricCount()` (database-level metrics.json + overlay) */
  private readonly metricCountCache = new Map<string, MetricCountCacheEntry>();
  /**
   * Databases whose database-level metric metadata has been verified against the day sidecars in this
   * engine session (or since the last invalidation). Writes to a non-today day, retention deletion,
   * restore, context close and day-handle release clear the entry; the next metric count then runs the
   * deep fingerprint check before trusting `metrics.json`.
   */
  private readonly metricMetadataVerified = new Set<string>();
  /**
   * Per-database state for persisting display labels supplied by write points (`WritePoint.name`).
   * `known` holds metric names whose `metrics.json` label is already non-empty (from an earlier write
   * or an operator PUT), so those labels are never overwritten and steady-state writes do zero disk I/O.
   * `pending` holds labels awaiting a `metrics.json` record (brand-new database before first metadata refresh).
   */
  private readonly writeLabelState = new Map<string, { loaded: boolean; known: Set<string>; pending: Map<string, string> }>();
  /** Cached today-directory byte total (invalidated by writes, flushes and retention/restore) */
  private bytesTodayCache: { dateNumber: number; atMs: number; value: number } | null = null;

  private flushTimer: NodeJS.Timeout | null = null;
  /** A sliced flush sweep is in progress (a tick that lands mid-sweep is skipped, not queued) */
  private flushSweepActive = false;
  private retentionTimer: NodeJS.Timeout | null = null;
  private rollupTimer: NodeJS.Timeout | null = null;
  /** A rollup tick is in progress (ticks that land mid-run are skipped, not queued) */
  private rollupRunning = false;
  private opened = false;
  private openedAt = 0;
  private acceptedPointCount = 0;
  private duplicatePointCount = 0;
  private backfilledPointCount = 0;
  private qualityDroppedPointCount = 0;
  /** Block-size observability (incremented whenever a block is appended to a segment) */
  private blockAppendedCount = 0;
  private blockPointSum = 0;
  private readonly blockBucketCounts: number[] = new Array<number>(BLOCK_POINT_BUCKETS.length + 1).fill(0);
  /** Epoch ms of the first write this session (0 = no write yet; base of `write.pointsPerSec`) */
  private firstWriteEpochMs = 0;
  /** GC observation (perf_hooks; disconnected on `close()`); cumulative over this open session */
  private gcObserver: PerformanceObserver | null = null;
  private gcCycleCount = 0;
  private gcTotalPauseMs = 0;
  private gcMaxPauseMs = 0;
  /** Successful query count + the most recent latency samples (ring window, `QUERY_LATENCY_SAMPLE_WINDOW` entries) */
  private queryExecutionCount = 0;
  private readonly queryLatencySamplesMs: number[] = [];
  /** CPU observation: baseline captured on `open()`, then a sliding window between `stats()` samples */
  private cpuBaselineUserMicros = 0;
  private cpuBaselineSystemMicros = 0;
  private cpuSampleAtMs = 0;
  private cpuSampleUserMicros = 0;
  private cpuSampleSystemMicros = 0;
  private cpuPercent = 0;
  private cpuSystemPercent = 0;
  private cpuTotalUserMs = 0;
  private cpuTotalSystemMs = 0;

  constructor(options: EngineOptions) {
    if (typeof options.dataDir !== 'string' || options.dataDir.length === 0) {
      throw new RtdbError(ERROR_CODE.Internal, 'EngineOptions.dataDir cannot be empty');
    }
    this.dataDir = resolve(options.dataDir);
    this.retentionDays = clampAndWarn('retentionDays', options.retentionDays ?? ENGINE_DEFAULTS.retentionDays);
    this.segmentMaxBytes = clampAndWarn('segmentMaxBytes', options.segmentMaxBytes ?? ENGINE_DEFAULTS.segmentMaxBytes);
    this.segmentMaxPerDay = clampAndWarn('segmentMaxPerDay', options.segmentMaxPerDay ?? ENGINE_DEFAULTS.segmentMaxPerDay);
    this.blockTargetPoints = clampAndWarn('blockTargetPoints', options.blockTargetPoints ?? ENGINE_DEFAULTS.blockTargetPoints);
    this.blockMinPoints = Math.min(
      clampAndWarn('blockMinPoints', options.blockMinPoints ?? ENGINE_DEFAULTS.blockMinPoints),
      this.blockTargetPoints,
    );
    this.flushIntervalMs = clampAndWarn('flushIntervalMs', options.flushIntervalMs ?? ENGINE_DEFAULTS.flushIntervalMs);
    this.maxBufferBytes = clampAndWarn('maxBufferBytes', options.maxBufferBytes ?? ENGINE_DEFAULTS.maxBufferBytes);
    this.maxPendingPoints = clampAndWarn('maxPendingPoints', options.maxPendingPoints ?? ENGINE_DEFAULTS.maxPendingPoints);
    this.cacheBlocks = clampAndWarn('cacheBlocks', options.cacheBlocks ?? ENGINE_DEFAULTS.cacheBlocks);
    this.cacheFdGroups = clampAndWarn('cacheFdGroups', options.cacheFdGroups ?? ENGINE_DEFAULTS.cacheFdGroups);
    this.walEnabled = options.walEnabled ?? ENGINE_DEFAULTS.walEnabled;
    const formatVersion = options.formatVersion ?? ENGINE_DEFAULTS.formatVersion;
    if (formatVersion !== 1 && formatVersion !== 2) {
      throw new RtdbError(
        ERROR_CODE.Internal,
        `Unsupported segment format version (supported: 1, 2): ${String(formatVersion)}`,
      );
    }
    this.formatVersion = formatVersion;
    this.receivedTime = options.receivedTime ?? (this.formatVersion === 2 ? false : ENGINE_DEFAULTS.receivedTime);
    this.fsyncPolicy = options.fsyncPolicy ?? ENGINE_DEFAULTS.fsyncPolicy;
    this.minFreeBytes = clampAndWarn('minFreeBytes', options.minFreeBytes ?? ENGINE_DEFAULTS.minFreeBytes);
    this.archiveBeforeDelete = options.archiveBeforeDelete ?? ENGINE_DEFAULTS.archiveBeforeDelete;
    this.archiveDir = resolve(options.archiveDir ?? join(this.dataDir, ARCHIVE_DIRECTORY_NAME));
    // Unknown values fall back to the defaults (same loose parser the server config uses; Storage Design §3.1.5)
    const qualityPolicy = normalizeQualityPolicy({
      store: options.qualityStore ?? ENGINE_DEFAULTS.qualityStore,
      onReject: options.qualityOnReject ?? ENGINE_DEFAULTS.qualityOnReject,
    });
    this.qualityStore = qualityPolicy.store;
    this.qualityOnReject = qualityPolicy.onReject;
    this.rollup = normalizeRollupOptions(options.rollup);

    this.store = new SegmentStore({
      dataDir: this.dataDir,
      segmentMaxBytes: this.segmentMaxBytes,
      segmentMaxPerDay: this.segmentMaxPerDay,
      cacheFdGroups: this.cacheFdGroups,
      formatVersion: this.formatVersion,
    });
    this.reader = new SegmentReader({ store: this.store, cacheBlocks: this.cacheBlocks });
    this.lock = new DataRootLock({ dataDir: this.dataDir });
    this.bufferPool = new BufferPool();
  }

  /* ---------- Lifecycle ---------- */

  /** Whether already open */
  get isOpen(): boolean {
    return this.opened;
  }

  /**
   * Open the engine: acquire the data root lock -> startup recovery (segment inspection + WAL replay) -> read
   * retention overrides -> start the 5s fallback timer and the 1h retention sweep (§2.8, §2.9)
   *
   * On failure, releases the lock already held and rethrows; opening again throws `E_INTERNAL`.
   */
  async open(): Promise<void> {
    if (this.opened) {
      throw new RtdbError(ERROR_CODE.Internal, `Engine is already open: ${this.dataDir}`);
    }
    // Auto-create the data root if it does not exist (§6.2.1: any writable path; auto-created if missing); failure maps to E_IO
    try {
      mkdirSync(this.dataDir, { recursive: true });
    } catch (error) {
      throw new RtdbError(
        ERROR_CODE.Io,
        `Failed to create the data root directory: ${this.dataDir} (${(error as Error).message})`,
      );
    }
    this.lock.acquire();
    try {
      const report = recoverDataRoot({ store: this.store, reader: this.reader });
      for (const databaseReport of report.databases) {
        if (databaseReport.replayedEntries.length > 0) this.replayDatabase(databaseReport);
      }
      this.loadRetentionOverrides();
      this.loadQualityOverrides();
      this.preloadMetricMetadata(report.databases);
      this.flushTimer = setInterval(() => this.runFlushTimer(), this.flushIntervalMs);
      this.flushTimer.unref();
      this.retentionTimer = setInterval(() => this.runRetentionTimer(), RETENTION_SWEEP_INTERVAL_MS);
      this.retentionTimer.unref();
      if (this.rollup.enabled) {
        this.rollupTimer = setInterval(() => this.runRollupTimer(), this.rollup.intervalMs);
        this.rollupTimer.unref();
      }
      this.opened = true;
      this.openedAt = Date.now();
      this.resetCpuBaseline();
      this.startGcObserver();
    } catch (error) {
      this.lock.release();
      throw error;
    }
  }

  /**
   * Close the engine: stop timers -> flush each database's buffer + seal the current day's segment + complete
   * remaining batches + close the WAL -> release the Buffer pool -> close the segment store -> release the data
   * root lock
   *
   * Idempotent; collects the first error from each step and rethrows at the end (best-effort completes all
   * cleanup, avoiding leftover handles from a half close).
   */
  async close(): Promise<void> {
    if (!this.opened) return;
    this.opened = false;
    if (this.flushTimer !== null) {
      clearInterval(this.flushTimer);
      this.flushTimer = null;
    }
    if (this.retentionTimer !== null) {
      clearInterval(this.retentionTimer);
      this.retentionTimer = null;
    }
    if (this.rollupTimer !== null) {
      clearInterval(this.rollupTimer);
      this.rollupTimer = null;
    }
    if (this.gcObserver !== null) {
      this.gcObserver.disconnect();
      this.gcObserver = null;
    }
    let firstError: unknown = null;
    const capture = (error: unknown): void => {
      if (firstError === null) firstError = error;
    };
    for (const context of this.contexts.values()) {
      try {
        context.writer.close();
        this.tryCompleteBatches(context);
        context.wal.close();
      } catch (error) {
        capture(error);
      }
    }
    this.contexts.clear();
    this.metricAliasCache.clear();
    this.retentionPrefixesByDatabase.clear();
    this.metricCountCache.clear();
    this.metricMetadataVerified.clear();
    this.writeLabelState.clear();
    this.metricSnapshots.clear();
    this.bufferPool.dispose();
    try {
      this.store.close();
    } catch (error) {
      capture(error);
    }
    try {
      this.lock.release();
    } catch (error) {
      capture(error);
    }
    if (firstError !== null) throw firstError;
  }

  /* ---------- Write ---------- */

  /**
   * Write a batch of points (the only write entry point besides the four primitives)
   *
   * Order is as in the file header; any failure of `E_INVALID_POINT` / `E_TYPE_MISMATCH` / `E_RATE_LIMITED`
   * / `E_QUALITY_REJECTED` **rejects the whole batch and does not append to the WAL**.
   * Returns `accepted` = points actually buffered (after the quality store policy and dedupe).
   */
  async writeBatch(database: string, points: WritePoint[]): Promise<{ accepted: number }> {
    this.requireOpen();
    if (points.length === 0) return { accepted: 0 };
    // 0. Disk low-watermark guard: reject before any state change or WAL append while free space is low
    this.assertFreeDiskSpace();

    const context = this.requireContext(database);
    // 1. Whole-batch validation + two-watermark backpressure (zero state change; a rejected batch never enters the WAL)
    context.writer.checkBatch(points);
    // 2. Quality store policy (below-threshold points are rejected as a batch or dropped before the WAL)
    const stored = this.applyQualityPolicy(database, points);
    if (stored.length === 0) return { accepted: 0 };
    // 3. In-batch (metric, ts) dedupe (keep the first)
    const { points: deduped, duplicateCount } = dedupeBatch(stored);
    // 4. WAL append (consistency point)
    const receipt = context.wal.append(deduped);
    // 5. Buffer + block formation
    const result = context.writer.append(deduped);
    // 6. Batch ledger -> completion decision -> safe point
    this.recordBatch(context, receipt.batchId, deduped);
    this.duplicatePointCount += duplicateCount;
    this.acceptedPointCount += result.accepted;
    this.backfilledPointCount += result.backfilled;
    this.invalidateBytesTodayCache();
    if (this.firstWriteEpochMs === 0) this.firstWriteEpochMs = Date.now();
    this.markMetricMetadataDirtyForNonTodayWrite(database, deduped);
    this.applyWritePointLabels(database, deduped);
    this.tryCompleteBatches(context);
    return { accepted: result.accepted };
  }

  /**
   * Disk low-watermark write guard (`write.minFreeBytes`): when configured > 0, compare the unprivileged
   * available bytes of the data-root filesystem with the threshold and throw E_IO while it is lower.
   * Unmeasurable filesystems fail open so writes are never blocked by a statfs limitation.
   */
  private assertFreeDiskSpace(): void {
    if (this.minFreeBytes <= 0) return;
    let stats: ReturnType<typeof statfsSync>;
    try {
      stats = statfsSync(this.dataDir);
    } catch {
      return;
    }
    const blockSize = Number(stats.bsize);
    const availableBlocks = Number(stats.bavail);
    if (!Number.isFinite(blockSize) || !Number.isFinite(availableBlocks) || blockSize <= 0) return;
    const availableBytes = Math.max(0, availableBlocks * blockSize);
    if (availableBytes < this.minFreeBytes) {
      throw new RtdbError(
        ERROR_CODE.Io,
        `Insufficient free disk space at ${this.dataDir}: ${availableBytes} bytes available is below write.minFreeBytes (${this.minFreeBytes})`,
      );
    }
  }

  /**
   * Merge pending write-supplied display labels into a `metricInfo` list about to be persisted.
   * Only fills empty labels; operator-supplied labels (set via `PUT /api/v1/metrics/:db/metadata`)
   * and labels already written are never overwritten.
   */
  private mergePendingWriteLabels(database: string, info: readonly DatabaseMetricInfo[]): void {
    const state = this.writeLabelState.get(database);
    if (state === undefined || state.pending.size === 0) return;
    for (const entry of info) {
      if (entry.label !== '') {
        state.known.add(entry.name);
        continue;
      }
      const label = state.pending.get(entry.name);
      if (label === undefined) continue;
      entry.label = label;
      state.pending.delete(entry.name);
      state.known.add(entry.name);
    }
  }

  /**
   * Persist human-readable display labels carried by `WritePoint.name` into `{db}/metrics.json`'s
   * `metricInfo[].label` (the first non-empty name per metric wins; later writes and operator PUTs never
   * overwrite an existing label). Steady-state writes with already-known labels do no disk I/O.
   */
  private applyWritePointLabels(database: string, points: readonly WritePoint[]): void {
    const incoming = new Map<string, string>();
    for (const point of points) {
      const name = point.name;
      if (typeof name === 'string' && name.length > 0 && !incoming.has(point.metricName)) {
        incoming.set(point.metricName, name);
      }
    }
    if (incoming.size === 0) return;

    let state = this.writeLabelState.get(database);
    if (state === undefined) {
      state = { loaded: false, known: new Set(), pending: new Map() };
      this.writeLabelState.set(database, state);
    }
    if (!state.loaded) {
      const record = readValidDatabaseMetricsFile(this.store.databaseDirectoryPath(database), database);
      if (record !== null) {
        for (const info of record.metricInfo) {
          if (info.label !== '') state.known.add(info.name);
        }
      }
      state.loaded = true;
    }

    let added = false;
    for (const [metricName, label] of incoming) {
      if (state.known.has(metricName) || state.pending.has(metricName)) continue;
      state.pending.set(metricName, label);
      added = true;
    }
    if (!added) return;

    const directory = this.store.databaseDirectoryPath(database);
    const record = readValidDatabaseMetricsFile(directory, database);
    if (record === null) return; // no metrics.json yet; pending labels flush on the next metadata persist
    const updated = record.metricInfo.map((entry) => {
      if (entry.label !== '') {
        state!.known.add(entry.name);
        return entry;
      }
      const label = state!.pending.get(entry.name);
      if (label === undefined) return entry;
      state!.pending.delete(entry.name);
      state!.known.add(entry.name);
      return normalizeDatabaseMetricInfo(entry.name, entry.valueType, label, entry.unit, entry.tags);
    });
    const changed = updated.some((entry, index) => entry !== record.metricInfo[index]);
    if (changed) {
      writeDatabaseMetricsFile(join(directory, DATABASE_METRICS_FILE_NAME), {
        ...record,
        metricInfo: updated,
        fingerprint: computeDatabaseMetricsFingerprint(record.days, updated),
      });
    }
  }

  /**
   * Writing points into a day other than today may change that day's segment set (and later its day
   * sidecar / database metadata). Mark the database's metric metadata unverified so the next metric count
   * performs the deep fingerprint check and cascades any rebuilt day sidecar into `metrics.json`.
   */
  private markMetricMetadataDirtyForNonTodayWrite(database: string, points: readonly WritePoint[]): void {
    if (!this.metricMetadataVerified.has(database)) return;
    const todayDateNumber = dateNumberFromTimestamp(Date.now());
    const todayStart = timestampFromDateNumber(todayDateNumber);
    const tomorrowStart = nextDayTimestampFromDateNumber(todayDateNumber);
    for (const point of points) {
      if (point.timestamp < todayStart || point.timestamp >= tomorrowStart) {
        this.metricMetadataVerified.delete(database);
        return;
      }
    }
  }

  /* ---------- Query four primitives ---------- */

  /**
   * Range read (ascending/descending + count limit), source is a merge of in-segment points and unblocked
   * buffered points. The response also carries `received` — the aggregated server receive-time window of the
   * hit blocks plus buffered points (block/batch granularity; independent of the returned point limit;
   * absent when no hit point carries one, e.g. legacy-only blocks).
   */
  async queryRange(database: string, metricName: string, opts: RangeOptions): Promise<Series> {
    this.requireOpen();
    const startedAt = performance.now();
    this.validateRange(opts.start, opts.end);
    const limit = opts.limit ?? DEFAULT_RANGE_LIMIT;
    if (!Number.isInteger(limit) || limit < 0) {
      throw new RtdbError(ERROR_CODE.InvalidRange, `Illegal limit: ${String(opts.limit)}`);
    }
    const order = opts.order ?? 'asc';
    const resolvedMetric = this.resolveMetricAlias(database, metricName);
    // Ascending takes the first limit; descending reads the "latest limit entries" directly (bounded memory
    // on both paths — neither materializes more than `limit` unique points, 2026-10-18 bounded-memory refactor)
    const receivedOut = { min: 0, max: 0 };
    const points =
      order === 'desc'
        ? this.collectDescendingPoints(database, resolvedMetric, opts.start, opts.end, limit, receivedOut)
        : this.collectAscendingPoints(database, resolvedMetric, opts.start, opts.end, limit, receivedOut).slice(0, limit);
    const series: Series = { metricName, points };
    if (receivedOut.min !== 0 && receivedOut.max !== 0) series.received = receivedOut;
    return this.finishQuery(startedAt, series);
  }

  /** Get the latest point at or before `before` (`before` defaults to the latest overall; used for report endpoint difference boundary backfill) */
  async queryLast(database: string, metricName: string, opts?: { before?: number }): Promise<Point | null> {
    this.requireOpen();
    const startedAt = performance.now();
    const before = opts?.before ?? Number.MAX_SAFE_INTEGER;
    return this.finishQuery(startedAt, this.latestPointAtOrBefore(database, this.resolveMetricAlias(database, metricName), before));
  }

  /**
   * Batch "latest point" query (`POST /api/v1/query/last-batch`): one lookup per metric, one latency sample.
   *
   * Results are in request order. Unlike {@link queryLast} this does **not** reject unknown metric names: a batch
   * is built from a just-listed inventory, and a metric deleted in between must not fail the other 999 entries
   * (it comes back as `null`). The transport layer still validates the database and every name.
   */
  async queryLastMany(
    database: string,
    metricNames: readonly string[],
    opts?: { before?: number },
  ): Promise<Array<Point | null>> {
    this.requireOpen();
    const startedAt = performance.now();
    if (metricNames.length === 0) {
      throw new RtdbError(ERROR_CODE.InvalidRange, 'queryLastMany requires at least one metric name');
    }
    if (metricNames.length > MAX_QUERY_LAST_METRICS) {
      throw new RtdbError(
        ERROR_CODE.InvalidRange,
        `queryLastMany accepts at most ${MAX_QUERY_LAST_METRICS} metric names per call (got ${metricNames.length})`,
      );
    }
    const before = opts?.before ?? Number.MAX_SAFE_INTEGER;
    const points = metricNames.map((metricName) =>
      this.latestPointAtOrBefore(database, this.resolveMetricAlias(database, metricName), before),
    );
    return this.finishQuery(startedAt, points);
  }

  /**
   * Range point count: defaults to an index estimate (sum of the `pointCount` of hit blocks + unblocked buffer
   * count); `exact=true` counts point by point
   */
  async queryCount(
    database: string,
    metricName: string,
    opts: { start: number; end: number; exact?: boolean },
  ): Promise<number> {
    this.requireOpen();
    const startedAt = performance.now();
    this.validateRange(opts.start, opts.end);
    const resolvedMetric = this.resolveMetricAlias(database, metricName);
    if (opts.exact === true) {
      // Bounded-memory exact count: consume the merged cursor point by point without materializing
      // the point array (2026-10-18 fix for the ~2 GB heap growth on full-day `count exact` queries)
      let count = 0;
      const cursor = this.mergedPointCursor(database, resolvedMetric, opts.start, opts.end, 'asc');
      let next = cursor.next();
      while (!next.done) {
        count += 1;
        next = cursor.next();
      }
      return this.finishQuery(startedAt, count);
    }
    let estimate = 0;
    for (const location of this.reader.locateBlocks(database, resolvedMetric, opts.start, opts.end)) {
      estimate += location.entry.pointCount;
    }
    const context = this.contexts.get(database);
    if (context !== undefined) {
      const buffered = context.writer.bufferedPointsOf(resolvedMetric);
      for (const point of buffered) {
        if (point.timestamp >= opts.start && point.timestamp <= opts.end) estimate += 1;
      }
    }
    return this.finishQuery(startedAt, estimate);
  }

  /**
   * Window aggregation (six operators): window `[start + k*windowMs, start + (k+1)*windowMs)`, the last window
   * **backfilled at the boundary** by the window width
   *
   * `avg` is the **time-weighted average** (the point sequence in the window + the interpolated neighbors
   * before/after the window; accumulated time area / window width); the point-equal-weight mean is computed by
   * the client using `sum` / `count`. Operators are narrowed by the metric value type (§2.2).
   */
  async queryAggregate(
    database: string,
    metricName: string,
    opts: { start: number; end: number; type: AggregateType; windowMs: number },
  ): Promise<AggregateWindow[]> {
    this.requireOpen();
    const startedAt = performance.now();
    this.validateRange(opts.start, opts.end);
    if (!Number.isInteger(opts.windowMs) || opts.windowMs <= 0) {
      throw new RtdbError(ERROR_CODE.InvalidRange, `Illegal aggregate window width: windowMs=${String(opts.windowMs)}`);
    }
    const windowCount = Math.floor((opts.end - opts.start) / opts.windowMs) + 1;
    if (windowCount > MAX_AGGREGATE_WINDOWS) {
      throw new RtdbError(
        ERROR_CODE.InvalidRange,
        `Aggregate window count exceeds the limit: ${windowCount} > ${MAX_AGGREGATE_WINDOWS} (windowMs=${opts.windowMs})`,
      );
    }
    const lastWindowEnd = opts.start + windowCount * opts.windowMs;
    const resolvedMetric = this.resolveMetricAlias(database, metricName);

    // Streaming aggregation (2026-10-18 bounded-memory refactor): points are fed once in ascending
    // order and each window is finalized as soon as the first point at/after its end arrives, so
    // memory stays bounded by the per-window accumulators instead of the hit point count. Output is
    // bit-identical to the former materialized implementation (same pair order, same edge handling).
    // The before/after edge neighbors only participate in the time-weighted `avg` integral, so they
    // are fetched lazily for `avg` alone.
    const aggregator = new StreamingWindowAggregator(
      opts.type,
      metricName,
      opts.start,
      opts.windowMs,
      windowCount,
    );
    if (opts.type === 'avg') {
      const before = this.latestPointAtOrBefore(database, resolvedMetric, opts.start - 1);
      if (before !== null) aggregator.feed(before, false);
    }
    let interiorCount = 0;
    for (const point of this.mergedPointCursor(database, resolvedMetric, opts.start, lastWindowEnd - 1, 'asc')) {
      aggregator.feed(point, true);
      interiorCount += 1;
    }
    if (opts.type === 'avg') {
      const after = this.earliestPointAtOrAfter(database, resolvedMetric, lastWindowEnd);
      if (after !== null) aggregator.feed(after, false);
    } else if (interiorCount === 0) {
      // Preserve the materialized-implementation semantics: as long as the metric holds any point (even
      // outside the queried range) all windows are returned; only a completely empty metric yields [].
      const before = this.latestPointAtOrBefore(database, resolvedMetric, opts.start - 1);
      if (before !== null) aggregator.feed(before, false);
      if (!aggregator.hasPoints) {
        const after = this.earliestPointAtOrAfter(database, resolvedMetric, lastWindowEnd);
        if (after !== null) aggregator.feed(after, false);
      }
    }
    if (!aggregator.hasPoints) return this.finishQuery(startedAt, []);
    return this.finishQuery(startedAt, aggregator.finish());
  }

  /**
   * Batch point-in-time lookup (fifth query primitive; Interpolation Detailed Design §3/§4)
   *
   * `mode='step'` (default): previous-value hold — the value of the latest real point at or before
   * `t` (so the state is always 'exact' when a point exists);
   * `mode='linear'`: piecewise-linear between the two real neighbors of `t` ('interpolated'); before
   * the first / after the last data point the nearest point is flat-extracted ('extrapolated').
   * Only f64/i64 metrics support linear (E_TYPE_MISMATCH otherwise, same gate as the aggregate
   * operators); i64 results are rounded back to bigint (type contract preserved).
   * Unblocked buffered points participate, so data written just before the query is visible (same
   * merge + "segments win" dedupe scope as `queryRange`).
   */
  async queryAt(
    database: string,
    metricName: string,
    opts: { timestamps: number[]; mode?: 'step' | 'linear' },
  ): Promise<AtPoint[]> {
    this.requireOpen();
    const startedAt = performance.now();
    const mode = opts.mode ?? 'step';
    if (mode !== 'step' && mode !== 'linear') {
      throw new RtdbError(ERROR_CODE.InvalidPoint, `Illegal interpolation mode: ${String(opts.mode)}`);
    }
    const timestamps = opts.timestamps;
    if (!Array.isArray(timestamps) || timestamps.length === 0) {
      throw new RtdbError(ERROR_CODE.InvalidPoint, 'queryAt requires a non-empty timestamps array');
    }
    if (timestamps.length > MAX_QUERY_AT_TIMESTAMPS) {
      throw new RtdbError(
        ERROR_CODE.InvalidPoint,
        `queryAt accepts at most ${MAX_QUERY_AT_TIMESTAMPS} timestamps per call (got ${timestamps.length})`,
      );
    }
    for (let index = 0; index < timestamps.length; index += 1) {
      if (!Number.isInteger(timestamps[index])) {
        throw new RtdbError(
          ERROR_CODE.InvalidPoint,
          `queryAt timestamps must be integer ms epoch (index ${index}: ${String(timestamps[index])})`,
        );
      }
    }

    // Results echo the request order; evaluate in ascending order with a monotonic two-pointer scan over
    // the merged point cursor (bounded memory: only the two neighbors around the current request are held,
    // edge neighbors are fetched lazily at most once — 2026-10-18 bounded-memory refactor)
    const order = timestamps
      .map((timestamp, index) => ({ timestamp, index }))
      .sort((left, right) => left.timestamp - right.timestamp);
    const min = order[0].timestamp;
    const max = order[order.length - 1].timestamp;
    const resolvedMetric = this.resolveMetricAlias(database, metricName);

    const results: AtPoint[] = new Array(timestamps.length);
    const cursor = this.mergedPointCursor(database, resolvedMetric, min, max, 'asc');
    let cursorNext = cursor.next();
    let left: Point | null = null; // latest point <= current t
    let beforeFirst: Point | null = null;
    let beforeFirstFetched = false;
    let afterLast: Point | null = null;
    let afterLastFetched = false;
    let valueTypeGateDone = mode !== 'linear';
    // Type gate for linear (same operator x value-type matrix as the aggregate primitives); runs once on
    // the first point seen from any source (covered points or edge neighbors, homogeneous per metric)
    const gateLinearValueType = (point: Point): void => {
      if (valueTypeGateDone) return;
      valueTypeGateDone = true;
      const valueType = inferValueTypeFromValue(point.value);
      if (valueType !== ValueType.Float64 && valueType !== ValueType.Int64) {
        throw new RtdbError(
          ERROR_CODE.TypeMismatch,
          `Interpolation mode 'linear' only supports f64/i64; metric ${metricName} is ${valueTypeName(valueType)}`,
        );
      }
    };
    try {
      for (const request of order) {
        while (!cursorNext.done && cursorNext.value.timestamp <= request.timestamp) {
          gateLinearValueType(cursorNext.value);
          left = cursorNext.value;
          cursorNext = cursor.next();
        }
        const right = cursorNext.done ? null : cursorNext.value;
        if (right !== null) gateLinearValueType(right);
        // Left edge neighbor: needed only when no covered point <= t exists yet
        if (left === null && !beforeFirstFetched) {
          beforeFirstFetched = true;
          beforeFirst = this.latestPointAtOrBefore(database, resolvedMetric, min);
          if (beforeFirst !== null) gateLinearValueType(beforeFirst);
        }
        // Right edge neighbor (linear only): the true right neighbor may live beyond `max`
        if (mode === 'linear' && right === null && !afterLastFetched) {
          afterLastFetched = true;
          afterLast = this.earliestPointAtOrAfter(database, resolvedMetric, max);
          if (afterLast !== null) gateLinearValueType(afterLast);
        }
        results[request.index] = evaluateQueryAtPoint(mode, request.timestamp, left, right, beforeFirst, afterLast);
      }
    } finally {
      // Release the underlying block iteration early when the cursor is not exhausted
      cursor.return();
    }
    return this.finishQuery(startedAt, results);
  }

  /* ---------- Management ---------- */

  /** Database name list under the data root (including databases created this session) */
  async listDatabases(): Promise<string[]> {
    this.requireOpen();
    return this.listDatabaseNamesSync();
  }

  /** Metric summary of a database (in-segment index + unblocked buffer; ascending by metric name) */
  async listMetrics(database: string): Promise<MetricSummary[]> {
    this.requireOpen();
    return this.listMetricsSync(database);
  }

  /**
   * Per-metric metadata stored in `{database}/metrics.json`: name, probed value type, display label,
   * unit and custom tags. Value types are refreshed from segments / the write buffer on every call.
   */
  listMetricMetadata(database: string): DatabaseMetricInfo[] {
    this.requireOpen();
    const summaries = this.listMetricsSync(database);
    const directory = this.store.databaseDirectoryPath(database);
    const previous = readValidDatabaseMetricsFile(directory, database)?.metricInfo ?? [];
    const updated = summaries.map((summary) => {
      const prior = previous.find((entry) => entry.name === summary.metricName);
      return normalizeDatabaseMetricInfo(
        summary.metricName, summary.valueType, prior?.label ?? '', prior?.unit ?? '', prior?.tags ?? {},
      );
    });
    return this.persistMetricMetadata(database, updated);
  }

  /**
   * Persist the authoritative metric inventory (segments + write buffer) into `metrics.json`.
   * `refreshDatabaseMetrics` only unions day snapshots, so buffered keys are supplied explicitly by
   * the caller from `listMetricsSync`; the day entries it refreshes remain the fingerprint input.
   */
  private persistMetricMetadata(database: string, info: readonly DatabaseMetricInfo[]): DatabaseMetricInfo[] {
    this.mergePendingWriteLabels(database, info);
    const days = refreshDatabaseMetrics({
      store: this.store,
      reader: this.reader,
      database,
      excludedDays: new Set<number>(),
      persist: true,
    }).record.days;
    const metricInfo = [...info];
    const record: DatabaseMetricsFileRecord = {
      version: DATABASE_METRICS_VERSION,
      database,
      days,
      metrics: metricInfo.map((entry) => entry.name),
      metricInfo,
      fingerprint: computeDatabaseMetricsFingerprint(days, metricInfo),
    };
    const directory = this.store.databaseDirectoryPath(database);
    if (existsSync(directory)) writeDatabaseMetricsFile(join(directory, DATABASE_METRICS_FILE_NAME), record);
    this.metricCountCache.delete(database);
    return record.metricInfo;
  }

  /**
   * Merge operator-supplied display metadata (label / unit / tags) into `metrics.json`. Metric names
   * must already exist; value types are always probed by the engine and cannot be overwritten by callers.
   */
  updateMetricMetadata(
    database: string,
    updates: ReadonlyArray<{ name: string; label?: string; unit?: string; tags?: Record<string, string> }>,
  ): DatabaseMetricInfo[] {
    this.requireOpen();
    const current = this.listMetricMetadata(database);
    const known = new Set(current.map((entry) => entry.name));
    for (const update of updates) {
      if (!known.has(update.name)) {
        throw new RtdbError(ERROR_CODE.MetricNotFound, `Metric does not exist: ${update.name}`);
      }
    }
    const byName = new Map(current.map((entry) => [entry.name, { ...entry, tags: { ...entry.tags } }]));
    for (const update of updates) {
      const entry = byName.get(update.name);
      if (entry === undefined) continue;
      if (update.label !== undefined) entry.label = update.label;
      if (update.unit !== undefined) entry.unit = update.unit;
      if (update.tags !== undefined) entry.tags = { ...update.tags };
    }
    const result = this.persistMetricMetadata(database, [...byName.values()]);
    this.metricMetadataVerified.add(database);
    return result;
  }

  /**
   * Distinct metric (tag) count of a database: the union stored in `{database}/metrics.json`, which aggregates
   * every existing day sidecar including today and the active segment's day, plus metric keys still held in
   * the write buffer. Archived and retention-deleted day directories are absent and therefore excluded.
   * Result equals `listMetrics(database).length`.
   *
   * Fast path: validate `metrics.json` (structure / version / sort order / database fingerprint), compare its
   * day set with every existing non-empty day directory and reuse the union when the writer's metric-key
   * generation is unchanged. A new key (generation change), a missing / invalid / stale file or a not-yet-
   * verified database triggers one rebuild that merges the buffered keys into the open day's sidecar and
   * cascades the day files into `metrics.json`. Only stable keys are persisted — never values or timestamps —
   * so writes of already-known keys do not touch the metadata files.
   */
  async metricCount(database: string): Promise<number> {
    this.requireOpen();
    return this.metricCountSync(database);
  }

  /**
   * Rebuild the derived metric metadata of a database, optionally limited to an inclusive day range.
   *
   * Days inside the range are force-rebuilt from segments (any existing day `.metrics` is ignored);
   * days outside the range reuse valid day sidecars and are rebuilt only when missing / invalid. Today
   * and the active segment's day are persisted as well, with buffered metric keys merged in.
   * `metrics.json` is rewritten atomically and engine caches are cleared. Idempotent and crash-safe.
   */
  async rebuildMetricMetadata(
    database: string,
    options: MetricMetadataRebuildOptions = {},
  ): Promise<MetricMetadataRebuildResult> {
    this.requireOpen();
    const startDay = this.normalizeBackupDay(options.startDay, 'startDay');
    const endDay = this.normalizeBackupDay(options.endDay, 'endDay');
    if (startDay !== null && endDay !== null && startDay > endDay) {
      throw new RtdbError(
        ERROR_CODE.InvalidRange,
        `startDay must not be after endDay: ${startDay} > ${endDay}`,
      );
    }
    const existingDays = this.store.listDayDirectories(database);
    const selectedDays: number[] = [];
    const forcedDays = new Set<number>();
    for (const dateNumber of existingDays) {
      if (startDay !== null && dateNumber < startDay) continue;
      if (endDay !== null && dateNumber > endDay) continue;
      selectedDays.push(dateNumber);
      forcedDays.add(dateNumber);
    }
    const rebuiltSet = new Set<number>();
    const refresh = this.refreshMetricMetadata(
      database,
      new Set<number>(),
      forcedDays,
      this.overlayMetricsForOpenDays(database),
    );
    for (const dateNumber of refresh.rebuiltDays) rebuiltSet.add(dateNumber);
    for (const dateNumber of selectedDays) rebuiltSet.add(dateNumber);
    this.metricCountCache.delete(database);
    this.metricSnapshots.delete(database);
    if (refresh.persisted) this.metricMetadataVerified.add(database);
    else this.metricMetadataVerified.delete(database);
    const metricCount = this.metricCountSync(database);
    return {
      database,
      startDay,
      endDay,
      rebuiltDays: [...rebuiltSet].sort((left, right) => left - right),
      metricCount,
    };
  }

  /**
   * Whether a metric exists in a database (segment indexes + the unflushed buffer).
   *
   * Same sources as {@link listMetrics} but without building the full summary: the transport layer validates the
   * metric on **every** query request, and a full summary walks every block index entry of the database (a day
   * directory can hold hundreds of thousands of blocks). Per-segment metric-name sets are cached by the reader,
   * so repeated validations settle at a map lookup per segment.
   */
  async hasMetric(database: string, metricName: string): Promise<boolean> {
    this.requireOpen();
    const resolvedMetric = this.resolveMetricAlias(database, metricName);
    const context = this.contexts.get(database);
    if (context !== undefined && context.writer.bufferedMetricNames().includes(resolvedMetric)) return true;
    for (const descriptor of this.reader.listSegments(database)) {
      if (this.reader.hasMetric(descriptor, resolvedMetric)) return true;
    }
    return false;
  }

  /**
   * Resolve a metric name through the database's `aliases.json` (transitive, hop-limited; an unknown
   * name, cycle or over-long chain returns the requested name unchanged). Read-side only: segment bytes
   * are never rewritten.
   */
  resolveMetricAlias(database: string, metricName: string): string {
    return followMetricAlias(this.loadMetricAliases(database), metricName);
  }

  /** Load (and cache) the database's alias map; missing/invalid file yields an empty map */
  private loadMetricAliases(database: string): Record<string, string> {
    const cached = this.metricAliasCache.get(database);
    if (cached !== undefined) return cached;
    const record = readMetricAliases(this.store.databaseDirectoryPath(database), database);
    const aliases = record?.aliases ?? {};
    this.metricAliasCache.set(database, aliases);
    return aliases;
  }

  /**
   * Metric names matching all `(key, value)` metadata tag pairs (AND semantics), sorted by UTF-8 bytes.
   * Uses the derived `tag-index.json` cache when valid (rebuilt from `metrics.json` on demand) so a
   * tag-only batch query does not have to rescan every metric's metadata.
   */
  listMetricNamesByTags(database: string, filter: ReadonlyArray<readonly [string, string]>): string[] {
    this.requireOpen();
    const directory = this.store.databaseDirectoryPath(database);
    let record = readValidDatabaseMetricsFile(directory, database);
    if (record === null) {
      const metadata = this.listMetricMetadata(database);
      record = readValidDatabaseMetricsFile(directory, database);
      if (record === null) {
        const matches = metadata
          .filter((entry) => filter.every(([key, value]) => entry.tags[key] === value))
          .map((entry) => entry.name)
          .sort(compareUtf8Bytes);
        return matches;
      }
    }
    return queryTagIndex(directory, record, filter);
  }

  /** Set a database's retention days (clamped 0~3650; written to `{database}/retention.json`, still effective after restart) */
  async setRetention(database: string, days: number): Promise<void> {
    this.requireOpen();
    const clamped = clampEngineOption('retentionDays', days);
    this.store.ensureDatabase(database);
    const directory = this.store.databaseDirectoryPath(database);
    const existing = readRetentionPolicyFile(directory);
    const prefixes = existing?.prefixes ?? [];
    writeRetentionPolicyFile(directory, clamped, prefixes);
    this.retentionByDatabase.set(database, clamped);
    if (prefixes.length > 0) this.retentionPrefixesByDatabase.set(database, prefixes);
    else this.retentionPrefixesByDatabase.delete(database);
  }

  /**
   * Per-database index/WAL/retention snapshot for the management console.
   *
   * Cost: O(segments + index entries); no block payload is decoded (the value type is probed from the first
   * block header of each metric). Disk footprint is measured separately by `measureDatabaseSize` (core/size.ts).
   */
  async databaseStats(database: string): Promise<DatabaseRuntimeStats> {
    this.requireOpen();
    const metrics = this.databaseMetricStatsSync(database);

    let points = 0;
    let firstTs: number | null = null;
    let lastTs: number | null = null;
    for (const metric of metrics) {
      points += metric.points;
      if (metric.points === 0) continue;
      if (firstTs === null || metric.firstTs < firstTs) firstTs = metric.firstTs;
      if (lastTs === null || metric.lastTs > lastTs) lastTs = metric.lastTs;
    }

    const descriptors = this.reader.listSegments(database);
    const sealed = descriptors.filter((descriptor) => descriptor.sealed).length;
    const context = this.contexts.get(database);
    const override = this.retentionByDatabase.get(database) ?? null;
    return {
      metrics,
      points,
      range: { firstTs, lastTs },
      segments: { count: descriptors.length, sealed, active: descriptors.length - sealed },
      wal: {
        pendingBytes: context === undefined ? 0 : context.wal.pendingBytes,
        outstandingBatches: context === undefined ? 0 : context.wal.outstandingBatchIds.length,
      },
      retention: { days: override, effectiveDays: override ?? this.retentionDays },
    };
  }

  /* ---------- Status instrumentation (§3.4) ---------- */

  /** Reset the CPU observation window at `open()` (`process.cpuUsage()` is cumulative since process start) */
  private resetCpuBaseline(): void {
    const baseline = process.cpuUsage();
    this.cpuBaselineUserMicros = baseline.user;
    this.cpuBaselineSystemMicros = baseline.system;
    this.cpuSampleUserMicros = baseline.user;
    this.cpuSampleSystemMicros = baseline.system;
    this.cpuSampleAtMs = Date.now();
    this.cpuPercent = 0;
    this.cpuSystemPercent = 0;
    this.cpuTotalUserMs = 0;
    this.cpuTotalSystemMs = 0;
  }

  /**
   * Sample process CPU usage for the current `stats()` call.
   *
   * `percent` is a rate over the window since the previous sample, while `userMs` / `systemMs` stay cumulative
   * since `open()`. Windows shorter than `CPU_SAMPLE_MIN_INTERVAL_MS` reuse the previous percentage so that an
   * interleaved `/metrics` scrape cannot shrink the window to scheduler noise.
   */
  private sampleCpuUsage(): void {
    const usage = process.cpuUsage();
    this.cpuTotalUserMs = (usage.user - this.cpuBaselineUserMicros) / 1000;
    this.cpuTotalSystemMs = (usage.system - this.cpuBaselineSystemMicros) / 1000;

    const nowMs = Date.now();
    const elapsedMs = nowMs - this.cpuSampleAtMs;
    if (elapsedMs < CPU_SAMPLE_MIN_INTERVAL_MS) return;

    const usedMicros = usage.user - this.cpuSampleUserMicros + (usage.system - this.cpuSampleSystemMicros);
    const percent = (usedMicros / 1000 / elapsedMs) * 100;
    this.cpuPercent = roundPercent(percent);
    this.cpuSystemPercent = roundPercent(percent / HOST_CPU_COUNT);
    this.cpuSampleUserMicros = usage.user;
    this.cpuSampleSystemMicros = usage.system;
    this.cpuSampleAtMs = nowMs;
  }

  /** Register the GC observer (best-effort: unavailable platforms simply leave `gc.*` at zero) */
  private startGcObserver(): void {
    if (this.gcObserver !== null) return;
    try {
      const observer = new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          this.gcCycleCount += 1;
          this.gcTotalPauseMs += entry.duration;
          if (entry.duration > this.gcMaxPauseMs) this.gcMaxPauseMs = entry.duration;
        }
      });
      observer.observe({ entryTypes: ['gc'] });
      this.gcObserver = observer;
    } catch {
      this.gcObserver = null;
    }
  }

  /** Record one successful query's latency into the ring window (called from `finishQuery`) */
  private recordQueryLatency(startedAt: number): void {
    this.queryExecutionCount += 1;
    const samples = this.queryLatencySamplesMs;
    samples.push(performance.now() - startedAt);
    if (samples.length > QUERY_LATENCY_SAMPLE_WINDOW) samples.shift();
  }

  /** Wrap a query primitive's result so its latency is sampled exactly once (single exit point per primitive) */
  private finishQuery<T>(startedAt: number, result: T): T {
    this.recordQueryLatency(startedAt);
    return result;
  }

  /** Runtime metrics snapshot (§3.4) */
  async stats(): Promise<EngineStats> {
    this.requireOpen();
    const databaseNames = this.listDatabaseNamesSync();
    let metrics = 0;
    for (const database of databaseNames) metrics += this.metricNamesForStats(database).size;

    let bufferedPoints = 0;
    let walPendingBytes = 0;
    let outstandingBatches = 0;
    let walPendingPoints = 0;
    let walLastFsyncMs = 0;
    for (const context of this.contexts.values()) {
      bufferedPoints += context.writer.pendingPointCount;
      walPendingBytes += context.wal.pendingBytes;
      outstandingBatches += context.wal.outstandingBatchIds.length;
      // Buffered points are exactly the points accepted but not yet flushed into segments: a batch
      // completes only after every one of its points is in a segment. Deriving this from the batch
      // ledger's cumulative counters instead would add the oldest outstanding batch's *absolute*
      // cumulative total (cumulative counters are process-wide, not per batch), inflating the metric.
      walPendingPoints += context.writer.pendingPointCount;
      if (context.wal.lastFsyncMs > walLastFsyncMs) walLastFsyncMs = context.wal.lastFsyncMs;
    }

    const nowMs = Date.now();
    const todayDateNumber = dateNumberFromTimestamp(nowMs);
    let bytesToday = 0;
    const cachedBytes = this.bytesTodayCache;
    if (
      cachedBytes !== null &&
      cachedBytes.dateNumber === todayDateNumber &&
      nowMs - cachedBytes.atMs < STATS_CACHE_TTL_MS
    ) {
      bytesToday = cachedBytes.value;
    } else {
      for (const database of databaseNames) {
        bytesToday += this.store.measureDayDirectoryBytes(database, todayDateNumber);
      }
      this.bytesTodayCache = { dateNumber: todayDateNumber, atMs: nowMs, value: bytesToday };
    }

    const cacheLookups = this.reader.blockCacheHitCount + this.reader.blockCacheMissCount;
    this.sampleCpuUsage();
    const memory = process.memoryUsage();
    const sortedLatencies = [...this.queryLatencySamplesMs].sort((left, right) => left - right);

    return {
      uptimeMs: this.openedAt === 0 ? 0 : Date.now() - this.openedAt,
      databases: databaseNames.length,
      metrics,
      write: {
        acceptedPoints: this.acceptedPointCount,
        bufferedPoints,
        duplicatePoints: this.duplicatePointCount,
        backfilledPoints: this.backfilledPointCount,
        qualityDropped: this.qualityDroppedPointCount,
        pointsPerSec: this.sessionPointsPerSecond(),
      },
      wal: {
        pendingBytes: walPendingBytes,
        outstandingBatches,
        pendingPoints: walPendingPoints,
        lastFsyncMs: walLastFsyncMs,
      },
      segments: { openFiles: this.store.openDescriptorCount, bytesToday },
      cpu: {
        percent: this.cpuPercent,
        systemPercent: this.cpuSystemPercent,
        userMs: this.cpuTotalUserMs,
        systemMs: this.cpuTotalSystemMs,
      },
      memory: {
        rssMb: memory.rss / MEBIBYTE,
        heapTotalMb: memory.heapTotal / MEBIBYTE,
        heapUsedMb: memory.heapUsed / MEBIBYTE,
        externalMb: memory.external / MEBIBYTE,
        systemTotalMb: HOST_TOTAL_MEMORY_BYTES / MEBIBYTE,
        systemPercent: HOST_TOTAL_MEMORY_BYTES === 0 ? 0 : roundPercent((memory.rss / HOST_TOTAL_MEMORY_BYTES) * 100),
        heapPercent: memory.heapTotal === 0 ? 0 : roundPercent((memory.heapUsed / memory.heapTotal) * 100),
      },
      cache: {
        blocks: this.reader.cachedBlockCount,
        blockHitRate: cacheLookups === 0 ? 0 : this.reader.blockCacheHitCount / cacheLookups,
        heapUsedMb: memory.heapUsed / MEBIBYTE,
        externalMb: memory.external / MEBIBYTE,
      },
      gc: { count: this.gcCycleCount, totalMs: this.gcTotalPauseMs, maxMs: this.gcMaxPauseMs },
      query: {
        count: this.queryExecutionCount,
        p50Ms: quantileOfSortedAscending(sortedLatencies, 0.5),
        p95Ms: quantileOfSortedAscending(sortedLatencies, 0.95),
        p99Ms: quantileOfSortedAscending(sortedLatencies, 0.99),
        maxMs: sortedLatencies.length === 0 ? 0 : sortedLatencies[sortedLatencies.length - 1],
      },
      blocks: {
        count: this.blockAppendedCount,
        sumPoints: this.blockPointSum,
        buckets: this.cumulativeBlockBuckets(),
        avgPoints:
          this.blockAppendedCount === 0
            ? 0
            : Math.round((this.blockPointSum / this.blockAppendedCount) * 100) / 100,
      },
    };
  }

  /** Record one block appended to a segment for the block-size stats (`stats().blocks`) */
  private recordBlockAppended(pointCount: number): void {
    this.blockAppendedCount += 1;
    this.blockPointSum += pointCount;
    let bucket = BLOCK_POINT_BUCKETS.findIndex((bound) => pointCount <= bound);
    if (bucket < 0) bucket = BLOCK_POINT_BUCKETS.length;
    this.blockBucketCounts[bucket] += 1;
  }

  /** Cumulative bucket counts for `stats().blocks.buckets` (last element is the `+Inf` bucket) */
  private cumulativeBlockBuckets(): number[] {
    const buckets: number[] = [];
    let running = 0;
    for (const count of this.blockBucketCounts) {
      running += count;
      buckets.push(running);
    }
    return buckets;
  }

  /** Session-average accepted points per second (`acceptedPoints` / seconds since the first write) */
  private sessionPointsPerSecond(): number {
    if (this.firstWriteEpochMs === 0) return 0;
    const elapsedMs = Date.now() - this.firstWriteEpochMs;
    if (elapsedMs <= 0) return 0;
    return Math.round((this.acceptedPointCount / elapsedMs) * 1000);
  }

  /* ---------- Retention and operations (§2.9) ---------- */

  /**
   * Run a retention sweep immediately (per database; the same path the 1h timer triggers automatically, for the
   * CLI `retention` and manual unit-test triggering)
   *
   * Expiration test = `day directory date + retentionDays < today`, and **never deletes** today and the day
   * directory holding the database's active segment; before deletion, if that day's WAL is non-empty (data not
   * yet flushed to segments), that directory is skipped (recorded in `skippedDateNumbers`), ensuring "accepted
   * points are 100% queryable" is not broken by the retention policy.
   */
  async runRetention(): Promise<RetentionSweepResult[]> {
    this.requireOpen();
    return this.sweepAllDatabases();
  }

  /* ---------- Scheduled rollup (§9.2.4) ---------- */

  /**
   * Run one scheduled-rollup tick immediately (the same path the configured interval triggers
   * automatically). `nowMs` defaults to the current wall clock and is aligned down to the epoch
   * window grid; only windows that ended at or before the current window start are processed, so
   * repeating a tick is idempotent (ordinary duplicate writes). Returns a zeroed result when the
   * rollup is disabled.
   */
  async runRollup(nowMs: number = Date.now()): Promise<RollupResult> {
    this.requireOpen();
    const options = this.rollup;
    const result: RollupResult = {
      enabled: options.enabled,
      windowStart: 0,
      rangeStart: 0,
      sourceDatabases: [],
      metrics: 0,
      points: 0,
      accepted: 0,
    };
    if (!options.enabled) return result;
    if (typeof nowMs !== 'number' || !Number.isFinite(nowMs)) {
      throw new RtdbError(ERROR_CODE.InvalidRange, `Illegal rollup clock: ${String(nowMs)}`);
    }
    const windowStart = Math.floor(nowMs / options.windowMs) * options.windowMs;
    const rangeStart = windowStart - options.lookbackWindows * options.windowMs;
    result.windowStart = windowStart;
    result.rangeStart = rangeStart;

    const existing = this.store.listDatabases().filter((database) => database !== options.targetDatabase).sort();
    const sources =
      options.sourceDatabases.length > 0
        ? options.sourceDatabases.filter((database) => existing.includes(database))
        : existing;
    result.sourceDatabases = sources;

    const points: WritePoint[] = [];
    const rolledBySource = new Map<string, string[]>();
    for (const sourceDatabase of sources) {
      const summaries = (await this.listMetrics(sourceDatabase))
        .slice()
        .sort((left, right) =>
          left.metricName < right.metricName ? -1 : left.metricName > right.metricName ? 1 : 0,
        );
      const rolled: string[] = [];
      for (const summary of summaries) {
        if (summary.valueType !== ValueType.Float64 && summary.valueType !== ValueType.Int64) continue;
        // Skip metrics without any point inside the completed range: a stale point before the range
        // would otherwise be flat-extrapolated into every trailing window by the time-weighted avg.
        if (summary.lastTs < rangeStart || summary.firstTs > windowStart - 1) continue;
        let windows: AggregateWindow[];
        try {
          windows = await this.queryAggregate(sourceDatabase, summary.metricName, {
            start: rangeStart,
            end: windowStart,
            type: options.aggregate,
            windowMs: options.windowMs,
          });
        } catch (error) {
          console.error(
            `[ss-rtdb] Rollup aggregate failed (database ${sourceDatabase}, metric ${summary.metricName}):`,
            error,
          );
          continue;
        }
        let produced = false;
        for (const window of windows) {
          if (window.start < rangeStart || window.end > windowStart || window.count <= 0) continue;
          let value: number;
          if (typeof window.value === 'bigint') value = Number(window.value);
          else if (typeof window.value === 'number') value = window.value;
          else continue;
          if (!Number.isFinite(value)) continue;
          points.push({ metricName: summary.metricName, timestamp: window.start, value });
          produced = true;
        }
        if (produced) rolled.push(summary.metricName);
      }
      if (rolled.length > 0) rolledBySource.set(sourceDatabase, rolled);
    }

    result.metrics = [...rolledBySource.values()].reduce((sum, names) => sum + names.length, 0);
    result.points = points.length;
    if (points.length === 0) return result;
    const written = await this.writeBatch(options.targetDatabase, points);
    result.accepted = written.accepted;
    this.syncRollupMetadata(options.targetDatabase, rolledBySource);
    return result;
  }

  /** Copy display metadata (label / unit / tags) of rolled-up metrics to the target database */
  private syncRollupMetadata(targetDatabase: string, rolledBySource: Map<string, string[]>): void {
    const updates: Array<{ name: string; label: string; unit: string; tags: Record<string, string> }> = [];
    const targetByName = new Map(this.listMetricMetadata(targetDatabase).map((entry) => [entry.name, entry]));
    for (const [sourceDatabase, metricNames] of rolledBySource) {
      const sourceByName = new Map(this.listMetricMetadata(sourceDatabase).map((entry) => [entry.name, entry]));
      for (const metricName of metricNames) {
        const source = sourceByName.get(metricName);
        const target = targetByName.get(metricName);
        if (source === undefined || target === undefined) continue;
        if (source.label === target.label && source.unit === target.unit && sameTags(source.tags, target.tags)) continue;
        updates.push({ name: metricName, label: source.label, unit: source.unit, tags: { ...source.tags } });
      }
    }
    if (updates.length > 0) this.updateMetricMetadata(targetDatabase, updates);
  }

  /**
   * Back up a database to `{targetDir}/{database}` (whole-database or day-granular range copy)
   *
   * Copied content = sealed capacity segments + the current day's active segment snapshot + `.idx` + `.wal` +
   * retention policy file; executed synchronously internally (single-threaded run-to-completion), so it is a
   * **consistent snapshot** and needs no write pause. The backup directory can be restored by another instance
   * via `restore` as a standalone data directory.
   *
   * With `options.startDay` / `options.endDay` (`yyyyMMdd`, local time, inclusive) only the matching **day
   * directories** are copied and a `manifest.json` is written, making the result a *range backup*: `restore`
   * then merges those days into the target database instead of replacing it (see {@link restore}).
   */
  async backup(database: string, targetDir: string, options?: BackupOptions): Promise<BackupResult> {
    this.requireOpen();
    const sourceDirectory = this.store.databaseDirectoryPath(database);
    if (!existsSync(sourceDirectory)) {
      throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist; cannot back up: ${database}`);
    }
    const startDay = this.normalizeBackupDay(options?.startDay, 'startDay');
    const endDay = this.normalizeBackupDay(options?.endDay, 'endDay');
    const targetDirectory = join(resolve(targetDir), database);

    if (startDay === null && endDay === null) {
      const copied = copyDirectoryReplacing(sourceDirectory, targetDirectory);
      return {
        database,
        targetDirectory,
        fileCount: copied.fileCount,
        totalBytes: copied.totalBytes,
        partial: false,
      };
    }

    if (startDay !== null && endDay !== null && startDay > endDay) {
      throw new RtdbError(
        ERROR_CODE.InvalidRange,
        `startDay must not be after endDay: ${formatDateFolderName(startDay)} > ${formatDateFolderName(endDay)}`,
      );
    }
    const allDays = this.store.listDayDirectories(database);
    const days = allDays.filter(
      (day) => (startDay === null || day >= startDay) && (endDay === null || day <= endDay),
    );
    if (days.length === 0) {
      const available =
        allDays.length === 0
          ? 'the database has no day directory yet'
          : `available days: ${formatDateFolderName(allDays[0])}..${formatDateFolderName(allDays[allDays.length - 1])}`;
      throw new RtdbError(
        ERROR_CODE.InvalidRange,
        `No day directory in the requested backup range (${available})`,
      );
    }

    const copied = copyDayDirectoriesReplacing({
      sourceDirectory,
      targetDirectory,
      dateNumbers: days,
      rootFileNames: [RETENTION_FILE_NAME, QUALITY_FILE_NAME, METRIC_ALIASES_FILE_NAME],
    });
    const effectiveStart = startDay ?? days[0];
    const effectiveEnd = endDay ?? days[days.length - 1];
    const manifest: BackupManifest = {
      version: 1,
      tool: 'ss-rtdb',
      database,
      mode: 'range',
      startDay: effectiveStart,
      endDay: effectiveEnd,
      days,
      createdAt: new Date().toISOString(),
    };
    writeFileSync(
      join(targetDirectory, BACKUP_MANIFEST_FILE_NAME),
      `${JSON.stringify(manifest, null, 2)}\n`,
      'utf8',
    );
    return {
      database,
      targetDirectory,
      fileCount: copied.fileCount,
      totalBytes: copied.totalBytes,
      partial: true,
      days,
      range: {
        startDay: effectiveStart,
        endDay: effectiveEnd,
        dayCount: days.length,
        startTimestamp: timestampFromDateNumber(effectiveStart),
        endTimestamp: nextDayTimestampFromDateNumber(effectiveEnd) - 1,
      },
    };
  }

  /**
   * Restore a database from `{targetDir}/{database}` (whole-database replacement, or day merge for range backups)
   *
   * Order: close that database's write context (flush buffer + seal active segment + close WAL) first -> release
   * segment/WAL/block cache handles -> replace (or merge) the database directory -> rerun that database's startup
   * recovery (half-block truncation + `.idx` rebuild + WAL replay) -> re-read retention overrides.
   * After restore the database is immediately readable/writable; subsequent first writes recreate the write
   * context as needed.
   *
   * **Range backups merge**: when the backup directory carries `manifest.json` (`mode: "range"`), only the
   * recorded day directories are written and every other day of the live database is kept — restoring a range
   * can never delete data outside that range. The manifest itself is removed after the merge.
   */
  async restore(targetDir: string, database: string): Promise<RestoreResult> {
    this.requireOpen();
    const sourceDirectory = join(resolve(targetDir), database);
    if (!existsSync(sourceDirectory)) {
      throw new RtdbError(ERROR_CODE.DatabaseNotFound, `The database does not exist in the backup: ${sourceDirectory}`);
    }
    const targetDirectory = this.store.databaseDirectoryPath(database);
    // Read the manifest before touching handles: a corrupt manifest must fail here, not silently degrade into a
    // whole-database replacement (which would delete days outside the backup).
    const manifest = this.readBackupManifest(sourceDirectory);

    this.closeDatabaseContext(database);
    this.store.closeDescriptorsUnder(targetDirectory);
    this.reader.evictDatabase(database);

    let copied: { fileCount: number; totalBytes: number };
    if (manifest !== null) {
      copied = mergeDayDirectories({
        sourceDirectory,
        targetDirectory,
        dateNumbers: manifest.days,
        rootFileNames: [RETENTION_FILE_NAME, QUALITY_FILE_NAME, METRIC_ALIASES_FILE_NAME],
      });
      // The manifest is backup metadata; never let it leak into the live data root.
      try {
        unlinkSync(join(targetDirectory, BACKUP_MANIFEST_FILE_NAME));
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== 'ENOENT') {
          throw new RtdbError(
            ERROR_CODE.Io,
            `Failed to remove the backup manifest after restore: ${(error as Error).message}`,
          );
        }
      }
    } else {
      copied = copyDirectoryReplacing(sourceDirectory, targetDirectory);
    }

    const report = recoverDataRoot({ store: this.store, reader: this.reader, databases: [database] });
    const databaseReport = report.databases[0];
    if (databaseReport !== undefined && databaseReport.replayedEntries.length > 0) {
      this.replayDatabase(databaseReport);
    }

    // Aliases may have been replaced/merged with the backup; drop the cached map.
    this.metricAliasCache.delete(database);
    this.applyRetentionPolicy(database);
    // The restored directory set may differ from the backup's metrics.json (merge) or its day
    // fingerprints may have changed during recovery: rebuild the database-level metadata eagerly.
    this.tryRefreshDatabaseMetrics(database);

    return {
      database,
      sourceDirectory,
      fileCount: copied.fileCount,
      totalBytes: copied.totalBytes,
      mode: manifest !== null ? 'merge' : 'replace',
      ...(manifest !== null ? { days: manifest.days } : {}),
    };
  }

  /* ---------- Internal: backup helpers ---------- */

  /** Validate an optional `yyyyMMdd` day selector (`null` = unbounded) */
  private normalizeBackupDay(value: number | null | undefined, fieldName: string): number | null {
    if (value === undefined || value === null) return null;
    if (!Number.isInteger(value) || parseDateFolderName(String(value)) === null) {
      throw new RtdbError(
        ERROR_CODE.InvalidRange,
        `${fieldName} must be a valid yyyyMMdd day in local time: ${String(value)}`,
      );
    }
    return value;
  }

  /**
   * Read `manifest.json` from a backup directory
   *
   * Returns `null` when the file is absent (whole-database backup). A present but malformed manifest throws
   * `E_IO` on purpose: treating it as a full backup would replace the whole database on restore.
   */
  private readBackupManifest(backupDirectory: string): BackupManifest | null {
    const filePath = join(backupDirectory, BACKUP_MANIFEST_FILE_NAME);
    let text: string;
    try {
      text = readFileSync(filePath, 'utf8');
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') return null;
      throw new RtdbError(
        ERROR_CODE.Io,
        `Failed to read the backup manifest ${filePath}: ${(error as Error).message}`,
      );
    }
    let parsed: Record<string, unknown>;
    try {
      const value: unknown = JSON.parse(text);
      if (typeof value !== 'object' || value === null || Array.isArray(value)) throw new Error('not an object');
      parsed = value as Record<string, unknown>;
    } catch (error) {
      throw new RtdbError(
        ERROR_CODE.Io,
        `Backup manifest is not a valid JSON object ${filePath}: ${(error as Error).message}`,
      );
    }
    const rawDays = Array.isArray(parsed.days) ? parsed.days : [];
    const days = [
      ...new Set(
        rawDays.filter(
          (day): day is number => typeof day === 'number' && parseDateFolderName(String(day)) !== null,
        ),
      ),
    ].sort((left, right) => left - right);
    if (parsed.mode !== 'range' || days.length === 0) {
      throw new RtdbError(
        ERROR_CODE.Io,
        `Backup manifest is not a valid range manifest (mode/days missing): ${filePath}`,
      );
    }
    const startDay = typeof parsed.startDay === 'number' ? parsed.startDay : days[0];
    const endDay = typeof parsed.endDay === 'number' ? parsed.endDay : days[days.length - 1];
    return {
      version: 1,
      tool: 'ss-rtdb',
      database: typeof parsed.database === 'string' ? parsed.database : '',
      mode: 'range',
      startDay,
      endDay,
      days,
      createdAt: typeof parsed.createdAt === 'string' ? parsed.createdAt : '',
    };
  }

  /* ---------- Internal: context and ledger ---------- */

  /** Get (creating if necessary) a database context: writer + WAL (on open, register existing WAL content as an adopted batch) */
  private requireContext(database: string): DatabaseContext {
    const existing = this.contexts.get(database);
    if (existing !== undefined) return existing;

    const context: DatabaseContext = {
      database,
      writer: new SegmentWriter({
        store: this.store,
        database,
        blockTargetPoints: this.blockTargetPoints,
        blockMinPoints: this.blockMinPoints,
        maxBufferBytes: this.maxBufferBytes,
        maxPendingPoints: this.maxPendingPoints,
        bufferPool: this.bufferPool,
        // The WAL safe point must not be advanced before the segment's copy is on stable storage;
        // with `fsyncPolicy='none'` (reloadable scenarios) the extra fsync is skipped.
        fsyncSegments: this.fsyncPolicy === 'wal',
        receivedTime: this.receivedTime,
        formatVersion: this.formatVersion,
        onBlockAppended: (pointCount: number) => this.recordBlockAppended(pointCount),
      }),
      wal: new WriteAheadLog({
        store: this.store,
        database,
        enabled: this.walEnabled,
        fsyncPolicy: this.fsyncPolicy,
        adoptExistingLines: true,
      }),
      appendedByMetric: new Map<string, number>(),
      outstandingBatches: [],
      stallStates: new Map<string, MetricStallState>(),
    };
    this.contexts.set(database, context);
    return context;
  }

  /**
   * Close and remove a database's write context (flush buffer + seal active segment + complete remaining batches
   * + close WAL)
   *
   * Must be called before the restore flow replaces the database directory: guarantees that the database has no
   * active segment write handle or WAL handle, and that points already accepted in the buffer are all flushed to
   * segments before replacement (otherwise they would be overwritten and lost). Returns silently if there is no
   * context.
   */
  private closeDatabaseContext(database: string): void {
    const context = this.contexts.get(database);
    if (context !== undefined) {
      context.writer.close();
      this.tryCompleteBatches(context);
      context.wal.close();
      this.contexts.delete(database);
    }
    this.metricCountCache.delete(database);
    this.metricMetadataVerified.delete(database);
    this.metricSnapshots.delete(database);
    this.invalidateBytesTodayCache();
  }

  /** Register a batch's cumulative appended count into the ledger (FIFO) */
  private recordBatch(context: DatabaseContext, batchId: number, points: readonly WritePoint[]): void {
    const batchCounts = new Map<string, number>();
    for (const point of points) {
      batchCounts.set(point.metricName, (batchCounts.get(point.metricName) ?? 0) + 1);
    }
    this.recordBatchCounts(context, batchId, batchCounts);
  }

  /** Register pre-counted points; startup replay uses this so it never has to retain the whole batch */
  private recordBatchCounts(
    context: DatabaseContext,
    batchId: number,
    batchCounts: ReadonlyMap<string, number>,
  ): void {
    const cumulativeByMetric = new Map<string, number>();
    for (const [metricName, count] of batchCounts) {
      const total = (context.appendedByMetric.get(metricName) ?? 0) + count;
      context.appendedByMetric.set(metricName, total);
      cumulativeByMetric.set(metricName, total);
    }
    context.outstandingBatches.push({ batchId, cumulativeByMetric });
  }

  /** FIFO completion decision: when the head batch is satisfied, `completeBatch` and advance the safe point, until the head is not completed */
  private tryCompleteBatches(context: DatabaseContext): void {
    let completedAny = false;
    while (context.outstandingBatches.length > 0) {
      const head = context.outstandingBatches[0];
      if (!this.isBatchCompleted(context, head)) break;
      context.wal.completeBatch(head.batchId);
      context.outstandingBatches.shift();
      completedAny = true;
    }
    if (completedAny) context.wal.commitSafePoint();
  }

  /** A batch is considered complete once "flushed count >= cumulative appended count" for every metric in the batch */
  private isBatchCompleted(context: DatabaseContext, batch: OutstandingBatch): boolean {
    for (const [metricName, cumulative] of batch.cumulativeByMetric) {
      const appended = context.appendedByMetric.get(metricName) ?? 0;
      const pending = context.writer.pendingPointsOf(metricName);
      if (appended - pending < cumulative) return false;
    }
    return true;
  }

  /**
   * Release a WAL safe point pinned by metrics that stopped reporting.
   *
   * The safe point only moves past a batch once every metric of that batch reached a segment. A metric that
   * stopped reporting keeps fewer than `blockMinPoints` buffered, the fallback flush never drains it, the FIFO
   * head never completes, and every WAL byte written after that batch stays retained forever. The fix must not
   * force-flush actively growing metrics at every stall threshold: doing so shatters blocks into ~minute-sized
   * fragments and degrades compression. Instead, only blocking metrics that are idle (pending count unchanged
   * for `SAFE_POINT_STALL_SWEEPS` sweeps) or whose buffered head is older than
   * `SAFE_POINT_STALL_MAX_AGE_SWEEPS` are drained below `blockMinPoints`; growing metrics stay buffered so the
   * normal fallback/target triggers form full blocks and advance the safe point.
   */
  private breakSafePointStall(context: DatabaseContext): void {
    const head = context.outstandingBatches[0];
    if (head === undefined || this.isBatchCompleted(context, head)) {
      context.stallStates.clear();
      return;
    }

    const blocked = new Set<string>();
    for (const batch of context.outstandingBatches) {
      for (const metricName of batch.cumulativeByMetric.keys()) {
        if (!this.isMetricDurable(context, batch, metricName)) blocked.add(metricName);
      }
    }
    if (blocked.size === 0) {
      context.stallStates.clear();
      return;
    }

    const states = new Map<string, MetricStallState>();
    const toForce: string[] = [];
    for (const metricName of [...blocked].sort()) {
      const pending = context.writer.pendingPointsOf(metricName);
      if (pending <= 0) continue;
      const previous = context.stallStates.get(metricName);
      let state: MetricStallState;
      if (previous === undefined) {
        state = { pendingPoints: pending, idleSweeps: 1, ageSweeps: 1 };
      } else {
        state = {
          pendingPoints: pending,
          idleSweeps: previous.idleSweeps,
          ageSweeps: previous.ageSweeps,
        };
        if (pending === previous.pendingPoints) {
          state.idleSweeps += 1;
        } else {
          state.idleSweeps = 0;
          if (pending < previous.pendingPoints) {
            // A full-target block drain consumed the old head; the remainder is a new wait cycle.
            state.ageSweeps = 0;
          }
        }
        state.ageSweeps += 1;
      }
      states.set(metricName, state);
      if (state.idleSweeps >= SAFE_POINT_STALL_SWEEPS || state.ageSweeps >= SAFE_POINT_STALL_MAX_AGE_SWEEPS) {
        toForce.push(metricName);
      }
    }
    context.stallStates = states;
    if (toForce.length === 0) return;
    context.writer.forceFlushMetrics(toForce);
    this.tryCompleteBatches(context);
    this.invalidateBytesTodayCache();
  }

  /** Whether one metric of a batch already reached the batch's cumulative point count in a segment */
  private isMetricDurable(context: DatabaseContext, batch: OutstandingBatch, metricName: string): boolean {
    const cumulative = batch.cumulativeByMetric.get(metricName) ?? 0;
    const appended = context.appendedByMetric.get(metricName) ?? 0;
    const pending = context.writer.pendingPointsOf(metricName);
    return appended - pending >= cumulative;
  }

  /** 5s fallback: flush metrics that have reached the lower bound per database, and advance the batch safe point */
  private runFlushTimer(): void {
    if (!this.opened || this.flushSweepActive) return;
    this.flushSweepActive = true;
    void this.flushSweep()
      .catch((error: unknown) => {
        console.error('[ss-rtdb] Scheduled block flush failed:', error);
      })
      .finally(() => {
        this.flushSweepActive = false;
      });
  }

  /**
   * One periodic flush sweep, **sliced across event-loop turns**.
   *
   * The candidate metric list is snapshotted per database, then flushed `FLUSH_SLICE_METRICS` at a time with a
   * `setImmediate` yield in between, so a pending HTTP query is served between slices instead of waiting for the
   * whole sweep (measured ~210–275 ms at 20k points/s before slicing). Durability is unchanged: points already sit
   * in the WAL, and each slice fsyncs the blocks it appended.
   */
  private async flushSweep(): Promise<void> {
    for (const context of [...this.contexts.values()]) {
      const metricNames = context.writer.readyMetricNames();
      for (let index = 0; index < metricNames.length; index += FLUSH_SLICE_METRICS) {
        if (!this.opened) return;
        const isLastSlice = index + FLUSH_SLICE_METRICS >= metricNames.length;
        try {
          // Only the last slice syncs: one `fsync` per sweep instead of one per slice (a per-slice fsync measured
          // ~4–5ms each and re-blocked the loop right after every yield)
          context.writer.flushMetrics(metricNames.slice(index, index + FLUSH_SLICE_METRICS), isLastSlice);
          this.tryCompleteBatches(context);
          this.invalidateBytesTodayCache();
        } catch (error) {
          console.error('[ss-rtdb] Scheduled block flush failed:', error);
          break;
        }
        if (!isLastSlice) await yieldToEventLoop();
      }
      this.breakSafePointStall(context);
    }
  }

  /* ---------- Internal: retention sweep (§2.9) ---------- */

  /** 1h retention sweep timer callback: sweep each database; a single database failure does not affect the others */
  private runRetentionTimer(): void {
    if (!this.opened) return;
    try {
      this.sweepAllDatabases();
    } catch (error) {
      console.error('[ss-rtdb] Retention sweep failed:', error);
    }
  }

  /** Rollup timer callback: one async tick at a time; failures are logged and do not stop the timer */
  private runRollupTimer(): void {
    if (!this.opened || this.rollupRunning) return;
    this.rollupRunning = true;
    void this.runRollup()
      .catch((error) => console.error('[ss-rtdb] Scheduled rollup failed:', error))
      .finally(() => {
        this.rollupRunning = false;
      });
  }

  /** Sweep each database's retention (the database list comes from the data root directory, not depending on the write context) */
  private sweepAllDatabases(): RetentionSweepResult[] {
    const results: RetentionSweepResult[] = [];
    for (const database of this.store.listDatabases()) {
      try {
        results.push(this.sweepDatabase(database));
      } catch (error) {
        console.error(`[ss-rtdb] Retention sweep failed (database ${database}):`, error);
      }
    }
    return results;
  }

  /**
   * Single-database retention sweep: plan expired day directories -> check safety conditions one by one ->
   * release handles -> archive as needed -> whole-group deletion
   *
   * Safety conditions (skip that day, do not delete, if any is unmet):
   *   1. That day's WAL is empty (no unflushed data) — otherwise deletion would lose accepted points
   *   2. That day is neither today nor the day holding the database's active segment (already excluded by
   *      `planExpiredDayDirectories`)
   */
  private sweepDatabase(database: string): RetentionSweepResult {
    const retentionDays = this.retentionByDatabase.get(database) ?? this.retentionDays;
    const prefixes = this.retentionPrefixesByDatabase.get(database) ?? [];
    const result: RetentionSweepResult = {
      database,
      retentionDays,
      deletedDateNumbers: [],
      archived: [],
      skippedDateNumbers: [],
      deletedBytes: 0,
    };
    if (retentionDays <= 0 && prefixes.length === 0) return result;

    const now = Date.now();
    const excludedDateNumbers: number[] = [dateNumberFromTimestamp(now)];
    const activeSegment = this.store.getActiveSegment(database);
    if (activeSegment !== null) excludedDateNumbers.push(activeSegment.dateNumber);
    const excluded = new Set(excludedDateNumbers);
    const policy: RetentionPolicy = { retentionDays, prefixes };
    const candidates: number[] = [];
    for (const dateNumber of this.store.listDayDirectories(database)) {
      if (excluded.has(dateNumber)) continue;
      if (isDayDirectoryExpired(dateNumber, retentionDays, now)) {
        candidates.push(dateNumber);
        continue;
      }
      if (prefixes.length === 0) continue;
      // Partial prefix expiry requires offline compaction; only delete the whole day online when every
      // metric in it has expired under its own effective retention.
      let metrics: string[] = [];
      try {
        metrics = loadDayMetrics({
          store: this.store,
          reader: this.reader,
          database,
          dateNumber,
          persist: false,
        }).metrics;
      } catch {
        continue;
      }
      if (metrics.length === 0) continue;
      if (metrics.every((metric) => isDayDirectoryExpired(dateNumber, effectiveRetentionDays(policy, metric, retentionDays), now))) {
        candidates.push(dateNumber);
      }
    }

    for (const dateNumber of candidates) {
      const walBytes = this.store.segmentFileBytes(this.store.walFilePath(database, dateNumber));
      if (walBytes !== null && walBytes > 0) {
        result.skippedDateNumbers.push(dateNumber);
        console.warn(
          `[ss-rtdb] Retention sweep skipped day directory (WAL non-empty, unflushed data present): ${database}/${dateNumber} (${walBytes}B)`,
        );
        continue;
      }

      const dayDirectory = this.store.dayDirectoryPath(database, dateNumber);
      this.releaseDayHandles(database, dateNumber, dayDirectory);

      if (this.archiveBeforeDelete) {
        const archive = archiveDayDirectory({
          database,
          dateNumber,
          sourceDayDirectory: dayDirectory,
          archiveDirectory: this.archiveDir,
        });
        result.archived.push({
          dateNumber,
          archiveFilePath: archive.archiveFilePath,
          totalBytes: archive.totalBytes,
        });
      }

      result.deletedBytes += deleteDayDirectory(dayDirectory);
      result.deletedDateNumbers.push(dateNumber);
    }
    if (result.deletedDateNumbers.length > 0) {
      // Cascade: remove the deleted days from the database-level metadata and recompute the union from
      // the remaining valid day sidecars (a write failure warns and leaves the metadata unverified).
      this.tryRefreshDatabaseMetrics(database);
    }
    return result;
  }

  /** Before deleting/replacing a day (or whole database) directory, release the segment handles, WAL day-file handle, and decoded block cache under that directory */
  private releaseDayHandles(database: string, dateNumber: number, dayDirectoryPath: string): void {
    this.store.closeDescriptorsUnder(dayDirectoryPath);
    const context = this.contexts.get(database);
    if (context !== undefined) context.wal.releaseCommittedDayFile(dateNumber);
    this.reader.evictDatabase(database);
    this.metricCountCache.delete(database);
    this.metricMetadataVerified.delete(database);
    this.metricSnapshots.delete(database);
    this.invalidateBytesTodayCache();
  }

  /* ---------- Internal: startup recovery ---------- */

  /**
   * Replay a database's complete WAL lines: skip `(metric, ts)` already present in segments (idempotent) then
   * buffer, and register the entire WAL segment as an **adopted batch** (clearable after the completion decision).
   */
  private replayDatabase(databaseReport: DatabaseRecoveryReport): void {
    const database = databaseReport.database;
    const context = this.requireContext(database);

    const byMetric = new Map<string, WalEntry[]>();
    for (const entry of databaseReport.replayedEntries) {
      const list = byMetric.get(entry.metricName);
      if (list === undefined) byMetric.set(entry.metricName, [entry]);
      else list.push(entry);
    }

    const replayedCounts = new Map<string, number>();
    for (const [metricName, entries] of byMetric) {
      let minTimestamp = Number.POSITIVE_INFINITY;
      let maxTimestamp = Number.NEGATIVE_INFINITY;
      for (const entry of entries) {
        if (entry.timestamp < minTimestamp) minTimestamp = entry.timestamp;
        if (entry.timestamp > maxTimestamp) maxTimestamp = entry.timestamp;
      }
      const existingTimestamps = new Set<number>();
      if (Number.isFinite(minTimestamp)) {
        const existing = this.reader.readMetricPoints(database, metricName, {
          start: minTimestamp,
          end: maxTimestamp,
          limit: Number.MAX_SAFE_INTEGER,
          order: 'asc',
        });
        for (const point of existing) existingTimestamps.add(point.timestamp);
      }
      for (let start = 0; start < entries.length; start += REPLAY_CHUNK_POINTS) {
        const end = Math.min(start + REPLAY_CHUNK_POINTS, entries.length);
        const replayedWritePoints: WritePoint[] = [];
        for (let index = start; index < end; index += 1) {
          const entry = entries[index]!;
          if (existingTimestamps.has(entry.timestamp)) {
            this.duplicatePointCount += 1;
            continue;
          }
          replayedWritePoints.push({
            metricName,
            timestamp: entry.timestamp,
            value: entry.value,
            quality: entry.quality,
          });
        }
        if (replayedWritePoints.length > 0) {
          const result = context.writer.append(replayedWritePoints);
          this.acceptedPointCount += result.accepted;
          this.backfilledPointCount += result.backfilled;
          replayedCounts.set(metricName, (replayedCounts.get(metricName) ?? 0) + result.accepted);
        }
      }
    }

    // Flush the remaining sub-block buffers before completing the adopted batch, so the WAL safe
    // point can advance instead of holding the entire crash window for the next timer sweep.
    context.writer.flushAll();
    this.recordBatchCounts(context, WAL_ADOPTED_BATCH_ID, replayedCounts);
    this.tryCompleteBatches(context);
    databaseReport.replayedEntries = [];
  }

  /** Read each database's `retention.json` override (databases missing it are not registered, falling back to the global default) */
  private loadRetentionOverrides(): void {
    for (const database of this.store.listDatabases()) this.applyRetentionPolicy(database);
  }

  /** Refresh the in-memory retention override/prefix maps for one database from `retention.json` */
  private applyRetentionPolicy(database: string): void {
    const directory = this.store.databaseDirectoryPath(database);
    let policy: RetentionPolicy | null;
    try {
      policy = readRetentionPolicyFile(directory);
    } catch (error) {
      console.warn(`[ss-rtdb] Failed to read retention policy for ${database}:`, error);
      policy = null;
    }
    if (policy?.retentionDays !== null && policy !== null) {
      this.retentionByDatabase.set(database, policy.retentionDays);
    } else {
      this.retentionByDatabase.delete(database);
    }
    if (policy !== null && policy.prefixes.length > 0) {
      this.retentionPrefixesByDatabase.set(database, policy.prefixes);
    } else {
      this.retentionPrefixesByDatabase.delete(database);
    }
  }

  /** Read each database's `quality.json` override (databases missing it inherit the global `quality.store`) */
  private loadQualityOverrides(): void {
    for (const database of this.store.listDatabases()) {
      const store = this.readQualityFile(database);
      if (store !== null) this.qualityStoreByDatabase.set(database, store);
    }
  }

  /**
   * Apply the effective quality store policy to an already validated batch.
   *
   * Returns the points that may enter the persistence chain. `'reject'` fails the whole batch with
   * `E_QUALITY_REJECTED` and writes nothing; `'drop'` removes the offending points and counts them in
   * `write.qualityDropped`. Under the default `'all'` policy the batch is returned untouched.
   */
  private applyQualityPolicy(database: string, points: readonly WritePoint[]): readonly WritePoint[] {
    const store = this.qualityStoreOf(database);
    if (store === 'all') return points;
    const kept: WritePoint[] = [];
    let dropped = 0;
    for (let index = 0; index < points.length; index += 1) {
      const point = points[index];
      const quality = point.quality ?? QUALITY.good;
      if (isQualityStored(quality, store)) {
        kept.push(point);
        continue;
      }
      if (this.qualityOnReject === 'reject') {
        throw new RtdbError(
          ERROR_CODE.QualityRejected,
          `Quality 0x${quality.toString(16).padStart(2, '0')} (severity=${qualitySeverityOf(quality)}) is below the store policy '${store}': index=${index}, metric=${JSON.stringify(point.metricName)}`,
        );
      }
      dropped += 1;
    }
    this.qualityDroppedPointCount += dropped;
    return kept;
  }

  /* ---------- Internal: quality policy file ---------- */

  private qualityFilePath(database: string): string {
    return join(this.store.databaseDirectoryPath(database), QUALITY_FILE_NAME);
  }

  /** Effective store policy of a database (per-database `quality.json` wins over the global default) */
  private qualityStoreOf(database: string): QualityStorePolicy {
    return this.qualityStoreByDatabase.get(database) ?? this.qualityStore;
  }

  /** Read a database's `quality.json`; missing / unparsable / unknown values mean "inherit the global default" */
  private readQualityFile(database: string): QualityStorePolicy | null {
    let text: string;
    try {
      text = readFileSync(this.qualityFilePath(database), 'utf8');
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') return null;
      throw new RtdbError(
        ERROR_CODE.Io,
        `Failed to read the quality policy file: ${this.qualityFilePath(database)} (${(error as Error).message})`,
      );
    }
    try {
      const parsed = JSON.parse(text) as { store?: unknown };
      const store = parsed.store;
      if (store === 'all' || store === 'good-uncertain' || store === 'good') return store;
      return null;
    } catch {
      return null;
    }
  }

  /* ---------- Internal: query helpers ---------- */

  /**
   * Merge "in-segment points (ascending, bounded by `segmentLimit`)" and "unblocked buffered points (range
   * filtered, ascending)" into an ascending deduplicated sequence
   *
   * Dedupe scope: for the same `(metric, ts)`, **in-segment points win** (§2.7 "primary segment wins"); for the
   * same ts, only the first is kept.
   */
  private collectAscendingPoints(
    database: string,
    metricName: string,
    start: number,
    end: number,
    segmentLimit: number,
    receivedOut?: { min: number; max: number },
  ): Point[] {
    const segmentPoints = this.reader.readMetricPoints(
      database,
      metricName,
      {
        start,
        end,
        limit: segmentLimit,
        order: 'asc',
      },
      receivedOut,
    );
    const context = this.contexts.get(database);
    if (context === undefined) return segmentPoints;

    const buffered = context.writer
      .bufferedPointsOf(metricName)
      .filter((point) => point.timestamp >= start && point.timestamp <= end);
    if (buffered.length === 0) return segmentPoints;
    // The buffered points' arrival window merges into the same out param (block/batch granularity)
    if (receivedOut !== undefined) {
      const bufferedWindow = context.writer.bufferedReceivedWindowOf(metricName);
      if (bufferedWindow !== null) {
        receivedOut.min = receivedOut.min === 0 ? bufferedWindow.min : Math.min(receivedOut.min, bufferedWindow.min);
        receivedOut.max = Math.max(receivedOut.max, bufferedWindow.max);
      }
    }
    return mergeAscending(segmentPoints, buffered);
  }

  /**
   * Same scope as `collectAscendingPoints`, but **descending**: the in-segment part is already truncated to
   * `limit` unique points by `readMetricPoints` (bounded memory), then merged with the in-range buffered
   * points; the first `limit` entries of the descending merge are exactly the newest `limit` unique points.
   */
  private collectDescendingPoints(
    database: string,
    metricName: string,
    start: number,
    end: number,
    limit: number,
    receivedOut?: { min: number; max: number },
  ): Point[] {
    const segmentPoints = this.reader.readMetricPoints(
      database,
      metricName,
      { start, end, limit, order: 'desc' },
      receivedOut,
    );
    const context = this.contexts.get(database);
    if (context === undefined) return segmentPoints.slice(0, limit);
    const buffered = context.writer
      .bufferedPointsOf(metricName)
      .filter((point) => point.timestamp >= start && point.timestamp <= end)
      .sort((left, right) => right.timestamp - left.timestamp);
    // The buffered points' arrival window merges into the same out param (block/batch granularity)
    if (receivedOut !== undefined) {
      const bufferedWindow = context.writer.bufferedReceivedWindowOf(metricName);
      if (bufferedWindow !== null) {
        receivedOut.min = receivedOut.min === 0 ? bufferedWindow.min : Math.min(receivedOut.min, bufferedWindow.min);
        receivedOut.max = Math.max(receivedOut.max, bufferedWindow.max);
      }
    }
    const merged: Point[] = [];
    let segmentIndex = 0;
    let bufferedIndex = 0;
    let lastTimestamp: number | null = null;
    while ((segmentIndex < segmentPoints.length || bufferedIndex < buffered.length) && merged.length < limit) {
      let point: Point;
      if (segmentIndex >= segmentPoints.length) point = buffered[bufferedIndex++];
      else if (bufferedIndex >= buffered.length) point = segmentPoints[segmentIndex++];
      else if (segmentPoints[segmentIndex].timestamp >= buffered[bufferedIndex].timestamp) {
        point = segmentPoints[segmentIndex++];
      } else point = buffered[bufferedIndex++];
      if (lastTimestamp !== null && point.timestamp === lastTimestamp) continue;
      lastTimestamp = point.timestamp;
      merged.push(point);
    }
    return merged;
  }

  /**
   * Segment stream + buffered point merge cursor (the same source scope as `collectAscendingPoints` /
   * `collectDescendingPoints`, but **pull-based**): the consumer stops via `break`, so memory stays bounded
   * by the visited blocks instead of the hit point count. Segment points win on equal timestamps (same
   * dedupe precedence as `mergeAscending`).
   */
  private *mergedPointCursor(
    database: string,
    metricName: string,
    start: number,
    end: number,
    order: 'asc' | 'desc',
  ): Generator<Point, void, undefined> {
    const context = this.contexts.get(database);
    const buffered = (context === undefined ? [] : context.writer.bufferedPointsOf(metricName))
      .filter((point) => point.timestamp >= start && point.timestamp <= end);
    if (order === 'desc') buffered.reverse();
    const segments = this.reader.iterateMetricPoints(database, metricName, { start, end, order });
    let segmentNext = segments.next();
    let bufferedIndex = 0;
    let lastEmitted: number | null = null;
    while (!segmentNext.done || bufferedIndex < buffered.length) {
      let point: Point;
      let fromSegment = false;
      if (!segmentNext.done && bufferedIndex < buffered.length) {
        const segmentWins =
          order === 'asc'
            ? segmentNext.value.timestamp <= buffered[bufferedIndex].timestamp
            : segmentNext.value.timestamp >= buffered[bufferedIndex].timestamp;
        if (segmentWins) {
          point = segmentNext.value;
          fromSegment = true;
        } else point = buffered[bufferedIndex++];
      } else if (!segmentNext.done) {
        point = segmentNext.value;
        fromSegment = true;
      } else point = buffered[bufferedIndex++];
      if (fromSegment) segmentNext = segments.next();
      if (lastEmitted !== null && (order === 'asc' ? point.timestamp <= lastEmitted : point.timestamp >= lastEmitted)) {
        continue;
      }
      lastEmitted = point.timestamp;
      yield point;
    }
  }

  /**
   * The latest point at or before `before` (take the newer of in-segment and buffered points)
   *
   * The segment search expands **backwards over day directories** (1 day, then 8×, …) instead of
   * scanning the whole history: each extra day costs one segment-descriptor load in `locateBlocks`, so a
   * full-database lookup would cost ~1 ms per day of history (measured: ~126 ms over 100 days, paid by
   * every `avg` aggregation / `linear` interpolation edge-neighbor fetch). Dense metrics resolve inside
   * the first day; the geometric growth keeps the sparse worst case close to a single full scan.
   */
  private latestPointAtOrBefore(database: string, metricName: string, before: number): Point | null {
    let best: Point | null = null;
    const consider = (point: Point): void => {
      if (point.timestamp > before) return;
      if (best === null || point.timestamp > best.timestamp) best = point;
    };
    const context = this.contexts.get(database);
    if (context !== undefined) {
      for (const point of context.writer.bufferedPointsOf(metricName)) consider(point);
    }
    const dayNumbers = this.store.listDayDirectories(database);
    if (dayNumbers.length === 0) return best;
    const earliestDayStart = timestampFromDateNumber(dayNumbers[0]);
    const latestDayEnd = nextDayTimestampFromDateNumber(dayNumbers[dayNumbers.length - 1]) - 1;
    // `before` may be MAX_SAFE_INTEGER (`queryLast` without a boundary): start from the last day
    const upper = Math.min(before, latestDayEnd);
    if (upper < earliestDayStart) return best;

    let spanDays = 1;
    for (;;) {
      const windowStart = Math.max(earliestDayStart, upper - spanDays * DAY_MS);
      const locations = this.reader.locateBlocks(database, metricName, windowStart, upper);
      if (locations.length > 0) {
        let minTimestamp = Number.POSITIVE_INFINITY;
        for (const location of locations) {
          if (location.entry.timestampMin < minTimestamp) minTimestamp = location.entry.timestampMin;
        }
        if (Number.isFinite(minTimestamp)) {
          const segmentPoints = this.reader.readMetricPoints(database, metricName, {
            start: minTimestamp,
            end: upper,
            limit: 1,
            order: 'desc',
          });
          if (segmentPoints.length > 0) consider(segmentPoints[0]);
        }
        return best;
      }
      if (windowStart === earliestDayStart) return best;
      spanDays *= 8;
    }
  }

  /** The earliest point at or after `after` (take the earlier of in-segment and buffered points; day-expanding search, see `latestPointAtOrBefore`) */
  private earliestPointAtOrAfter(database: string, metricName: string, after: number): Point | null {
    let best: Point | null = null;
    const consider = (point: Point): void => {
      if (point.timestamp < after) return;
      if (best === null || point.timestamp < best.timestamp) best = point;
    };
    const context = this.contexts.get(database);
    if (context !== undefined) {
      for (const point of context.writer.bufferedPointsOf(metricName)) consider(point);
    }
    const dayNumbers = this.store.listDayDirectories(database);
    if (dayNumbers.length === 0) return best;
    const earliestDayStart = timestampFromDateNumber(dayNumbers[0]);
    const latestDayEnd = nextDayTimestampFromDateNumber(dayNumbers[dayNumbers.length - 1]) - 1;
    const lower = Math.max(after, earliestDayStart);
    if (lower > latestDayEnd) return best;

    let spanDays = 1;
    for (;;) {
      const windowEnd = Math.min(latestDayEnd, lower + spanDays * DAY_MS);
      const locations = this.reader.locateBlocks(database, metricName, lower, windowEnd);
      if (locations.length > 0) {
        let maxTimestamp = Number.NEGATIVE_INFINITY;
        for (const location of locations) {
          if (location.entry.timestampMax > maxTimestamp) maxTimestamp = location.entry.timestampMax;
        }
        if (Number.isFinite(maxTimestamp) && maxTimestamp >= lower) {
          const segmentPoints = this.reader.readMetricPoints(database, metricName, {
            start: lower,
            end: maxTimestamp,
            limit: 1,
            order: 'asc',
          });
          if (segmentPoints.length > 0) consider(segmentPoints[0]);
        }
        return best;
      }
      if (windowEnd === latestDayEnd) return best;
      spanDays *= 8;
    }
  }

  /* ---------- Internal: database and metric lists ---------- */

  /** Mark the cached today-directory size stale. Called on every mutation that touches a day directory. */
  private invalidateBytesTodayCache(): void {
    this.bytesTodayCache = null;
  }

  /**
   * Metric names for `stats()` only. The full `listMetricsSync()` scan is still used by the public
   * management API; status needs just the set size, so it is cached until a new metric name appears
   * (or retention/restore invalidates the disk view).
   */
  private metricNamesForStats(database: string): Set<string> {
    const generation = this.contexts.get(database)?.writer.metricNameGeneration ?? 0;
    const cached = this.metricSnapshots.get(database);
    if (cached !== undefined && cached.generation === generation) return cached.names;
    const names = new Set(this.listMetricsSync(database).map((summary) => summary.metricName));
    this.metricSnapshots.set(database, { generation, names });
    return names;
  }

  /**
   * Distinct metric count of one database: database-level `metrics.json` union (fast path on structural
   * and day-set validation) plus the runtime overlay of today / active-day segments and buffered names.
   * Cached until the writer's metric generation, day-directory list, today or active day changes.
   */
  private metricCountSync(database: string): number {
    const dateNumbers = this.store.listDayDirectories(database);
    const context = this.contexts.get(database);
    const generation = context?.writer.metricNameGeneration ?? 0;
    const todayDateNumber = dateNumberFromTimestamp(Date.now());
    const activeDateNumber = this.store.getActiveSegment(database)?.dateNumber ?? null;
    const cached = this.metricCountCache.get(database);
    if (
      cached !== undefined &&
      cached.generation === generation &&
      cached.todayDateNumber === todayDateNumber &&
      cached.activeDateNumber === activeDateNumber &&
      cached.dateNumbers.length === dateNumbers.length &&
      cached.dateNumbers.every((value, index) => value === dateNumbers[index])
    ) {
      return cached.names.size;
    }

    // A generation change means a metric key was seen for the first time: update the derived metadata so the
    // new key is on disk, but never touch it for ordinary writes of already-known keys.
    const generationChanged = cached !== undefined && cached.generation !== generation;
    const persistedDateNumbers: number[] = [];
    for (const dateNumber of dateNumbers) {
      if (!dayDirectoryHasPersistableInventory(this.store.dayDirectoryPath(database, dateNumber), dateNumber)) continue;
      persistedDateNumbers.push(dateNumber);
    }

    const databaseDirectory = this.store.databaseDirectoryPath(database);
    const existingRecord = readValidDatabaseMetricsFile(databaseDirectory, database);
    const datesMatch =
      existingRecord !== null &&
      existingRecord.days.length === persistedDateNumbers.length &&
      existingRecord.days.every((entry, index) => entry.day === persistedDateNumbers[index]);
    const verified = this.metricMetadataVerified.has(database);

    let baseMetrics: string[];
    if (existingRecord !== null && datesMatch && verified && !generationChanged) {
      baseMetrics = existingRecord.metrics;
    } else {
      // Include every existing day (today and the active segment's day included); pass the buffered keys as an
      // overlay so a new metric is persisted immediately rather than waiting for its first block flush.
      const refresh = this.refreshMetricMetadata(
        database,
        new Set<number>(),
        undefined,
        this.overlayMetricsForOpenDays(database),
      );
      baseMetrics = refresh.record.metrics;
      if (refresh.persisted) this.metricMetadataVerified.add(database);
      else this.metricMetadataVerified.delete(database);
    }

    const names = new Set<string>(baseMetrics);
    if (context !== undefined) {
      for (const metricName of context.writer.bufferedMetricNames()) names.add(metricName);
    }
    this.metricCountCache.set(database, {
      generation,
      dateNumbers: [...dateNumbers],
      todayDateNumber,
      activeDateNumber,
      names,
    });
    return names.size;
  }

  /** Refresh one database's day sidecars + database-level metadata (no cache side effects) */
  private refreshMetricMetadata(
    database: string,
    excludedDays: ReadonlySet<number>,
    forcedDays?: ReadonlySet<number>,
    overlayMetrics?: ReadonlyMap<number, readonly string[]>,
  ): DatabaseMetricsRefreshResult {
    return refreshDatabaseMetrics({
      store: this.store,
      reader: this.reader,
      database,
      excludedDays,
      ...(forcedDays === undefined ? {} : { forcedDays }),
      ...(overlayMetrics === undefined ? {} : { overlayMetrics }),
      persist: true,
    });
  }

  /** Buffered metric keys of today / the active day, used to persist a newly seen key without waiting for a flush */
  private overlayMetricsForOpenDays(database: string): Map<number, string[]> {
    const overlay = new Map<number, string[]>();
    const context = this.contexts.get(database);
    if (context === undefined) return overlay;
    const names = context.writer.bufferedMetricNames();
    if (names.length === 0) return overlay;
    const days = new Set<number>([dateNumberFromTimestamp(Date.now())]);
    const active = this.store.getActiveSegment(database);
    if (active !== null) days.add(active.dateNumber);
    for (const day of days) overlay.set(day, names);
    return overlay;
  }

  /**
   * Load and merge metric metadata during startup, before timers start. Every database discovered by
   * recovery is refreshed once; WAL replay entries are grouped by their target day and merged as stable
   * keys so today's sidecar is created/updated before the first query. Derived metadata failure is
   * warning-only: it marks the database unverified and the next `metricCount` retries.
   */
  private preloadMetricMetadata(reports: readonly DatabaseRecoveryReport[]): void {
    for (const report of reports) {
      const overlay = new Map<number, string[]>();
      for (const entry of report.replayedEntries) {
        const day = dateNumberFromTimestamp(entry.timestamp);
        const names = overlay.get(day);
        if (names === undefined) overlay.set(day, [entry.metricName]);
        else if (!names.includes(entry.metricName)) names.push(entry.metricName);
      }
      try {
        const refresh = this.refreshMetricMetadata(report.database, new Set<number>(), undefined, overlay);
        this.metricCountCache.delete(report.database);
        this.metricSnapshots.delete(report.database);
        if (refresh.persisted) this.metricMetadataVerified.add(report.database);
        else this.metricMetadataVerified.delete(report.database);
      } catch (error) {
        console.warn(
          `[ss-rtdb] Failed to preload the metric metadata for database ${report.database}: ${error instanceof Error ? error.message : String(error)}`,
        );
        this.metricCountCache.delete(report.database);
        this.metricSnapshots.delete(report.database);
        this.metricMetadataVerified.delete(report.database);
      }
    }
  }

  /**
   * Rebuild the database-level metadata immediately after a structural change (restore, retention
   * deletion). Fails soft: cache/verification is cleared so the next metric count retries.
   */
  private tryRefreshDatabaseMetrics(database: string): void {
    try {
      const refresh = this.refreshMetricMetadata(
        database,
        new Set<number>(),
        undefined,
        this.overlayMetricsForOpenDays(database),
      );
      this.metricCountCache.delete(database);
      this.metricSnapshots.delete(database);
      if (refresh.persisted) this.metricMetadataVerified.add(database);
      else this.metricMetadataVerified.delete(database);
    } catch (error) {
      console.warn(
        `[ss-rtdb] Failed to rebuild the metric metadata for database ${database}: ${error instanceof Error ? error.message : String(error)}`,
      );
      this.metricCountCache.delete(database);
      this.metricSnapshots.delete(database);
      this.metricMetadataVerified.delete(database);
    }
  }

  private listDatabaseNamesSync(): string[] {
    const names = new Set(this.store.listDatabases());
    for (const database of this.contexts.keys()) names.add(database);
    return [...names].sort((left, right) => (left < right ? -1 : left > right ? 1 : 0));
  }

  /**
   * Aggregate per-metric statistics from the segment indexes (mirror `.idx` when present, otherwise a rebuilt
   * scan of the block region), plus metrics that currently exist only in the unflushed buffer.
   */
  private databaseMetricStatsSync(database: string): DatabaseMetricStats[] {
    const byMetric = new Map<string, DatabaseMetricStats>();
    /** Metric names already probed for their locked type (see `listMetricsSync`: `null` must not retry) */
    const valueTypeProbed = new Set<string>();
    for (const descriptor of this.reader.listSegments(database)) {
      const entries = this.reader.loadIndexEntries(database, descriptor.dateNumber, descriptor.sequence);
      for (const entry of entries) {
        let stats = byMetric.get(entry.metricName);
        if (stats === undefined) {
          stats = {
            metricName: entry.metricName,
            firstTs: entry.timestampMin,
            lastTs: entry.timestampMax,
            valueType: null,
            points: 0,
            blocks: 0,
            bytes: 0,
          };
          byMetric.set(entry.metricName, stats);
        }
        stats.points += entry.pointCount;
        stats.blocks += 1;
        stats.bytes += entry.length;
        if (entry.timestampMin < stats.firstTs) stats.firstTs = entry.timestampMin;
        if (entry.timestampMax > stats.lastTs) stats.lastTs = entry.timestampMax;
        if (!valueTypeProbed.has(entry.metricName)) {
          valueTypeProbed.add(entry.metricName);
          stats.valueType = this.reader.readBlockValueType(descriptor, entry);
        }
      }
    }

    // A metric written but not flushed yet has no index entry; still list it so the console does not "lose" it
    // for a few seconds (counts stay 0 until the block lands).
    const context = this.contexts.get(database);
    if (context !== undefined) {
      for (const metricName of context.writer.bufferedMetricNames()) {
        if (byMetric.has(metricName)) continue;
        byMetric.set(metricName, {
          metricName,
          firstTs: 0,
          lastTs: 0,
          valueType: null,
          points: 0,
          blocks: 0,
          bytes: 0,
        });
      }
    }

    return [...byMetric.values()].sort((left, right) =>
      left.metricName < right.metricName ? -1 : left.metricName > right.metricName ? 1 : 0,
    );
  }

  private listMetricsSync(database: string): MetricSummary[] {
    const ranges = new Map<string, { firstTs: number; lastTs: number }>();
    const valueTypes = new Map<string, ValueType>();
    /** Metric names already probed for their locked type (a probe may legitimately return `null`; never retry it per block) */
    const valueTypeProbed = new Set<string>();
    const merge = (metricName: string, timestampMin: number, timestampMax: number): void => {
      const existing = ranges.get(metricName);
      if (existing === undefined) {
        ranges.set(metricName, { firstTs: timestampMin, lastTs: timestampMax });
        return;
      }
      if (timestampMin < existing.firstTs) existing.firstTs = timestampMin;
      if (timestampMax > existing.lastTs) existing.lastTs = timestampMax;
    };
    /**
     * Capture a metric's locked type from its first block header (one small read per metric, no payload decode).
     *
     * The "probed" marker is set even when the probe yields `null`: without it an unparsable block header makes
     * every later block of the same metric re-read (a day directory with 200k+ blocks turned one `listMetrics`
     * call into 200k+ file reads, and the server validates the metric on **every** query).
     */
    const mergeValueType = (
      descriptor: ReturnType<SegmentReader['listSegments']>[number],
      entry: SegmentBlockIndexEntry,
    ): void => {
      if (valueTypeProbed.has(entry.metricName)) return;
      valueTypeProbed.add(entry.metricName);
      const valueType = this.reader.readBlockValueType(descriptor, entry);
      if (valueType !== null) valueTypes.set(entry.metricName, valueType);
    };

    for (const descriptor of this.reader.listSegments(database)) {
      const entries = this.reader.loadIndexEntries(database, descriptor.dateNumber, descriptor.sequence);
      for (const entry of entries) {
        merge(entry.metricName, entry.timestampMin, entry.timestampMax);
        mergeValueType(descriptor, entry);
      }
    }
    const context = this.contexts.get(database);
    if (context !== undefined) {
      for (const metricName of context.writer.bufferedMetricNames()) {
        for (const point of context.writer.bufferedPointsOf(metricName)) {
          merge(metricName, point.timestamp, point.timestamp);
        }
      }
    }

    return [...ranges.entries()]
      .map(([metricName, range]) => ({
        metricName,
        firstTs: range.firstTs,
        lastTs: range.lastTs,
        valueType: valueTypes.get(metricName) ?? context?.writer.valueTypeOf(metricName) ?? null,
      }))
      .sort((left, right) => (left.metricName < right.metricName ? -1 : left.metricName > right.metricName ? 1 : 0));
  }

  /* ---------- Internal: retention policy file ---------- */

  /* ---------- Internal: guards ---------- */

  private requireOpen(): void {
    if (!this.opened) {
      throw new RtdbError(ERROR_CODE.Internal, `Engine is not open yet (open() must be called first): ${this.dataDir}`);
    }
  }

  private validateRange(start: number, end: number): void {
    if (!Number.isFinite(start) || !Number.isFinite(end) || start > end) {
      throw new RtdbError(ERROR_CODE.InvalidRange, `Illegal query range: start=${String(start)}, end=${String(end)}`);
    }
  }
}

/* ---------- Internal: batch dedupe ---------- */

/** In-batch `(metricName, timestamp)` dedupe: keep the first, return the deduped batch and the duplicate count */
function dedupeBatch(points: readonly WritePoint[]): { points: WritePoint[]; duplicateCount: number } {
  const seen = new Map<string, Set<number>>();
  const out: WritePoint[] = [];
  let duplicateCount = 0;
  for (const point of points) {
    let timestamps = seen.get(point.metricName);
    if (timestamps === undefined) {
      timestamps = new Set<number>();
      seen.set(point.metricName, timestamps);
    }
    if (timestamps.has(point.timestamp)) {
      duplicateCount += 1;
      continue;
    }
    timestamps.add(point.timestamp);
    out.push(point);
  }
  return { points: out, duplicateCount };
}

/* ---------- Internal: merge ---------- */

/** Merge-dedupe two **ascending** point sequences: for the same ts, `segmentPoints` wins (§2.7 "primary segment wins"); output strictly increasing */
function mergeAscending(segmentPoints: readonly Point[], bufferedPoints: readonly Point[]): Point[] {
  const merged: Point[] = [];
  let segmentIndex = 0;
  let bufferedIndex = 0;
  while (segmentIndex < segmentPoints.length || bufferedIndex < bufferedPoints.length) {
    let takeSegment: boolean;
    if (segmentIndex >= segmentPoints.length) takeSegment = false;
    else if (bufferedIndex >= bufferedPoints.length) takeSegment = true;
    else takeSegment = segmentPoints[segmentIndex].timestamp <= bufferedPoints[bufferedIndex].timestamp;

    const point = takeSegment ? segmentPoints[segmentIndex++] : bufferedPoints[bufferedIndex++];
    if (merged.length > 0 && merged[merged.length - 1].timestamp === point.timestamp) continue;
    merged.push(point);
  }
  return merged;
}

/* ---------- Internal: aggregation ---------- */

/** Value -> number (for numeric aggregation; string has already been rejected by type narrowing before the call, bool maps to 0/1) */
function valueToNumber(value: Point['value']): number {
  if (typeof value === 'number') return value;
  if (typeof value === 'bigint') return Number(value);
  if (typeof value === 'boolean') return value ? 1 : 0;
  return Number.NaN;
}

/** Value -> value type (inferred by JS type, same scope as the write entry point `inferValueType`) */
function inferValueTypeFromValue(value: Point['value']): ValueType {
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
      throw new RtdbError(ERROR_CODE.Internal, `Unknown value type: ${typeof value}`);
  }
}

/** Operator x metric value type support matrix gate (§2.2) */
function assertAggregateSupported(type: AggregateType, valueType: ValueType, metricName: string): void {
  switch (type) {
    case 'avg':
    case 'sum':
      if (valueType !== ValueType.Float64 && valueType !== ValueType.Int64) {
        throw new RtdbError(
          ERROR_CODE.TypeMismatch,
          `Aggregate ${type} only supports f64/i64; metric ${metricName} is ${valueTypeName(valueType)}`,
        );
      }
      break;
    case 'min':
    case 'max':
      if (valueType === ValueType.String) {
        throw new RtdbError(
          ERROR_CODE.TypeMismatch,
          `Aggregate ${type} does not support string; metric ${metricName}`,
        );
      }
      break;
    case 'count':
    case 'last':
      break;
    default:
      throw new RtdbError(ERROR_CODE.Internal, `Unknown aggregate operator: ${String(type)}`);
  }
}

function valueTypeName(valueType: ValueType): string {
  switch (valueType) {
    case ValueType.Float64:
      return 'f64';
    case ValueType.Int64:
      return 'i64';
    case ValueType.Bool:
      return 'bool';
    case ValueType.String:
      return 'string';
    default:
      return `unknown(${String(valueType)})`;
  }
}

/** Aggregate value comparison (min/max; same metric value type is homogeneous, bool as false<true) */
function compareAggregateValues(left: Point['value'], right: Point['value']): number {
  if (typeof left === 'boolean' && typeof right === 'boolean') {
    return (left ? 1 : 0) - (right ? 1 : 0);
  }
  if (typeof left === 'bigint' && typeof right === 'bigint') {
    return left < right ? -1 : left > right ? 1 : 0;
  }
  const leftNumber = valueToNumber(left);
  const rightNumber = valueToNumber(right);
  return leftNumber < rightNumber ? -1 : leftNumber > rightNumber ? 1 : 0;
}

/**
 * Evaluate one `queryAt` request (Interpolation Detailed Design §3)
 *
 * `left`/`right` are the covered points around `t` (null at the edges); `beforeFirst`/`afterLast`
 * are the edge neighbors outside the covered range (may be null). An exact hit always wins.
 */
function evaluateQueryAtPoint(
  mode: 'step' | 'linear',
  t: number,
  left: Point | null,
  right: Point | null,
  beforeFirst: Point | null,
  afterLast: Point | null,
): AtPoint {
  if (left !== null && left.timestamp === t) {
    return withPointQuality({ timestamp: t, value: left.value, state: 'exact' }, left);
  }

  if (mode === 'step') {
    // `left` is the latest covered point <= t; when absent, `beforeFirst` (the latest point before
    // the covered range) is the latest <= t. Previous-value hold returns a real point -> 'exact'.
    const source = left ?? beforeFirst;
    return source === null
      ? { timestamp: t, value: null, state: 'no-data' }
      : withPointQuality({ timestamp: t, value: source.value, state: 'exact' }, source);
  }

  const leftNeighbor = left ?? beforeFirst;
  const rightNeighbor = right ?? afterLast;
  if (leftNeighbor !== null && rightNeighbor !== null && leftNeighbor.timestamp < t && t < rightNeighbor.timestamp) {
    // Storage Design §3.1.6: interpolated values use the worse neighbor's severity, keep its reason,
    // and mark the source as Interpolated (`0x20`).
    const leftQuality = leftNeighbor.quality ?? QUALITY.good;
    const rightQuality = rightNeighbor.quality ?? QUALITY.good;
    const leftSeverity = effectiveQualitySeverity(leftQuality);
    const rightSeverity = effectiveQualitySeverity(rightQuality);
    const reasonSource = rightSeverity > leftSeverity ? rightQuality : leftQuality;
    return {
      timestamp: t,
      value: interpolateQueryAtValue(leftNeighbor, rightNeighbor, t),
      state: 'interpolated',
      quality: composeQuality(
        (leftSeverity > rightSeverity ? leftSeverity : rightSeverity) as QualitySeverity,
        QUALITY_SOURCE.interpolated,
        qualityReasonOf(reasonSource),
      ),
    };
  }
  // Outside the data range: flat from the nearest real point ('extrapolated'); nothing at all -> no-data
  if (leftNeighbor !== null) {
    return withPointQuality({ timestamp: t, value: leftNeighbor.value, state: 'extrapolated' }, leftNeighbor);
  }
  if (rightNeighbor !== null) {
    return withPointQuality({ timestamp: t, value: rightNeighbor.value, state: 'extrapolated' }, rightNeighbor);
  }
  return { timestamp: t, value: null, state: 'no-data' };
}

/** Severity read by consumers: Reserved (`11`) is treated as Bad (`10`), so it never looks better than Bad */
function effectiveQualitySeverity(quality: number): QualitySeverity {
  const severity = qualitySeverityOf(quality);
  return (severity === 3 ? 2 : severity) as QualitySeverity;
}

/** Attach the stored quality to a result (`0x00 = Good` is omitted, matching the JSON `q` only-when-non-zero rule) */
function withPointQuality(result: AtPoint, point: Point): AtPoint {
  const quality = point.quality ?? QUALITY.good;
  return quality === QUALITY.good ? result : { ...result, quality };
}

/** Linear interpolation between two real points at `t` (i64 stays i64: rounded back to bigint) */
function interpolateQueryAtValue(leftPoint: Point, rightPoint: Point, t: number): Point['value'] {
  const leftValue = valueToNumber(leftPoint.value);
  const rightValue = valueToNumber(rightPoint.value);
  const span = rightPoint.timestamp - leftPoint.timestamp;
  const ratio = span <= 0 ? 0 : (t - leftPoint.timestamp) / span;
  const value = leftValue + (rightValue - leftValue) * ratio;
  if (typeof leftPoint.value === 'bigint' && typeof rightPoint.value === 'bigint') {
    return BigInt(roundHalfAwayFromZero(value));
  }
  return value;
}

/**
 * Round half away from zero (ties go to the larger magnitude), matching Go's math.Round.
 * JavaScript's Math.round rounds ties toward +Infinity, so -1.5 would become -1 instead of -2.
 */
function roundHalfAwayFromZero(value: number): number {
  if (value < 0) return -Math.floor(-value + 0.5);
  return Math.floor(value + 0.5);
}

/* ---------- Internal: streaming window aggregation ---------- */

/**
 * Per-window running aggregate for [StreamingWindowAggregator](#streamingwindowaggregator): interior
 * points update the point statistics; completed point pairs update the time-integral area (`avg` only).
 * Field semantics mirror the former materialized `computeWindowAggregate` / `integrateValueArea` exactly.
 */
class WindowAccumulator {
  count = 0;
  sum = 0;
  min: Point['value'] | null = null;
  max: Point['value'] | null = null;
  last: Point['value'] | null = null;
  area = 0;

  /** Feed one interior point of this window (ascending timestamp order) */
  addPoint(point: Point): void {
    this.count += 1;
    this.sum += valueToNumber(point.value);
    if (this.min === null || compareAggregateValues(point.value, this.min) < 0) this.min = point.value;
    if (this.max === null || compareAggregateValues(point.value, this.max) > 0) this.max = point.value;
    this.last = point.value;
  }

  /** Add the pair's trapezoid contribution clipped to `[windowStart, windowEnd)` (same formula as `integrateValueArea`) */
  addPairArea(leftPoint: Point, rightPoint: Point, windowStart: number, windowEnd: number): void {
    const segmentStart = Math.max(windowStart, leftPoint.timestamp);
    const segmentEnd = Math.min(windowEnd, rightPoint.timestamp);
    if (segmentEnd <= segmentStart) return;
    const leftValue = valueToNumber(leftPoint.value);
    const rightValue = valueToNumber(rightPoint.value);
    const span = rightPoint.timestamp - leftPoint.timestamp;
    if (span <= 0) {
      this.area += leftValue * (segmentEnd - segmentStart);
      return;
    }
    const startValue = leftValue + ((rightValue - leftValue) * (segmentStart - leftPoint.timestamp)) / span;
    const endValue = leftValue + ((rightValue - leftValue) * (segmentEnd - leftPoint.timestamp)) / span;
    this.area += ((startValue + endValue) / 2) * (segmentEnd - segmentStart);
  }
}

/**
 * Streaming `queryAggregate` driver: points are fed once in ascending order (the `before` neighbor first,
 * interior points with `countsAsInterior=true`, the `after` neighbor last) and each window is finalized as
 * soon as the first point at/after its end arrives, so memory stays bounded by one accumulator per window
 * instead of the hit point count (2026-10-18 bounded-memory refactor).
 *
 * Output is bit-identical to the former materialized implementation: point pairs are distributed to every
 * overlapping window in feed order (`integrateValueArea` accumulates each window's pairs in index order),
 * the leading-edge flat extrapolation is appended at finalize time, and the trailing-edge flat
 * extrapolation only applies to windows still open at `finish` — a trigger point at/after the window end
 * always suppresses it, which matches the global `last.timestamp` check of `integrateValueArea`.
 */
class StreamingWindowAggregator {
  private readonly type: AggregateType;
  private readonly metricName: string;
  private readonly start: number;
  private readonly windowMs: number;
  private readonly windowCount: number;
  private readonly accumulators: WindowAccumulator[];
  private currentWindowIndex = 0;
  private prevPoint: Point | null = null;
  private firstPoint: Point | null = null;
  private lastPoint: Point | null = null;
  private readonly windows: AggregateWindow[] = [];

  constructor(
    type: AggregateType,
    metricName: string,
    start: number,
    windowMs: number,
    windowCount: number,
  ) {
    this.type = type;
    this.metricName = metricName;
    this.start = start;
    this.windowMs = windowMs;
    this.windowCount = windowCount;
    this.accumulators = Array.from({ length: windowCount }, () => new WindowAccumulator());
  }

  /** True once any point has been fed (mirrors the former empty-series early return) */
  get hasPoints(): boolean {
    return this.firstPoint !== null;
  }

  /** Feed one series point; `countsAsInterior` is false for the before/after edge neighbors */
  feed(point: Point, countsAsInterior: boolean): void {
    if (this.firstPoint === null) {
      this.firstPoint = point;
      assertAggregateSupported(this.type, inferValueTypeFromValue(point.value), this.metricName);
    }
    if (countsAsInterior) {
      const index = Math.min(Math.floor((point.timestamp - this.start) / this.windowMs), this.windowCount - 1);
      this.accumulators[index].addPoint(point);
    }
    if (this.prevPoint !== null) this.distributePair(this.prevPoint, point);
    this.lastPoint = point;
    this.prevPoint = point;
    this.finalizeWindowsUpTo(point.timestamp);
  }

  /** Finalize every remaining window (call after the last point has been fed) */
  finish(): AggregateWindow[] {
    while (this.currentWindowIndex < this.windowCount) {
      this.finalizeWindow(this.currentWindowIndex, false);
      this.currentWindowIndex += 1;
    }
    return this.windows;
  }

  /** Distribute the pair's trapezoid contribution to every overlapping open window (ascending window order) */
  private distributePair(leftPoint: Point, rightPoint: Point): void {
    const firstIndex = Math.max(
      this.currentWindowIndex,
      Math.floor((leftPoint.timestamp - this.start) / this.windowMs),
    );
    const lastIndex = Math.min(
      this.windowCount - 1,
      Math.floor((rightPoint.timestamp - this.start) / this.windowMs),
    );
    for (let index = firstIndex; index <= lastIndex; index += 1) {
      this.accumulators[index].addPairArea(
        leftPoint,
        rightPoint,
        this.start + index * this.windowMs,
        this.start + (index + 1) * this.windowMs,
      );
    }
  }

  /** Finalize windows whose end the freshly fed point has reached (the point acts as their trigger) */
  private finalizeWindowsUpTo(timestamp: number): void {
    while (this.currentWindowIndex < this.windowCount) {
      const windowEnd = this.start + (this.currentWindowIndex + 1) * this.windowMs;
      if (windowEnd > timestamp) break;
      this.finalizeWindow(this.currentWindowIndex, true);
      this.currentWindowIndex += 1;
    }
  }

  private finalizeWindow(index: number, triggeredByPoint: boolean): void {
    const accumulator = this.accumulators[index];
    const windowStart = this.start + index * this.windowMs;
    const windowEnd = windowStart + this.windowMs;
    let value: Point['value'];
    switch (this.type) {
      case 'count':
        value = accumulator.count;
        break;
      case 'avg':
        value = this.finalizeAvg(accumulator, windowStart, windowEnd, triggeredByPoint);
        break;
      case 'sum':
        value = accumulator.sum;
        break;
      case 'min':
        value = accumulator.min ?? Number.NaN;
        break;
      case 'max':
        value = accumulator.max ?? Number.NaN;
        break;
      case 'last':
        value = accumulator.last ?? Number.NaN;
        break;
      default:
        throw new RtdbError(ERROR_CODE.Internal, `Unknown aggregate operator: ${String(this.type)}`);
    }
    this.windows.push({ start: windowStart, end: windowEnd, value, count: accumulator.count });
  }

  /** Time-weighted average of one window (same NaN conditions, edge handling and add order as `integrateValueArea`) */
  private finalizeAvg(
    accumulator: WindowAccumulator,
    windowStart: number,
    windowEnd: number,
    triggeredByPoint: boolean,
  ): number {
    const first = this.firstPoint;
    const last = this.lastPoint;
    if (first === null || last === null) return Number.NaN;
    if (windowEnd <= first.timestamp || windowStart > last.timestamp) return Number.NaN;
    if (this.firstPoint === this.lastPoint) return valueToNumber(first.value);
    let area = accumulator.area;
    // Leading edge flat extrapolation (windowStart is earlier than the first point)
    if (windowStart < first.timestamp) {
      const edgeEnd = Math.min(windowEnd, first.timestamp);
      if (edgeEnd > windowStart) area += valueToNumber(first.value) * (edgeEnd - windowStart);
    }
    // Trailing edge flat extrapolation (windowEnd is later than the last point; a trigger point at or
    // after windowEnd always suppresses it, matching the global last-point check)
    if (!triggeredByPoint && windowEnd > last.timestamp) {
      const edgeStart = Math.max(windowStart, last.timestamp);
      if (windowEnd > edgeStart) area += valueToNumber(last.value) * (windowEnd - edgeStart);
    }
    return area / (windowEnd - windowStart);
  }
}

/* ---------- Internal: config clamp warning ---------- */

/** Container-level clamp with warning (out-of-range clamps to the boundary, does not block startup; §6.2.2 / §6.5) */
function clampAndWarn(name: EngineOptionName, raw: number): number {
  const clamped = clampEngineOption(name, raw);
  if (clamped !== Math.trunc(raw)) {
    console.warn(`[ss-rtdb] Config item ${name}=${String(raw)} is out of range; clamped to ${clamped}`);
  }
  return clamped;
}

/* ---------- Internal: scheduling ---------- */

/** Yield to the event loop (check phase) so pending timers/requests run between flush slices */
function yieldToEventLoop(): Promise<void> {
  return new Promise<void>((resolve) => {
    setImmediate(resolve);
  });
}

/* ---------- Internal: statistics ---------- */

/** Shallow equality of two tag maps (same key set and values; used by the rollup metadata copy) */
function sameTags(left: Record<string, string>, right: Record<string, string>): boolean {
  const leftKeys = Object.keys(left);
  const rightKeys = Object.keys(right);
  if (leftKeys.length !== rightKeys.length) return false;
  for (const key of leftKeys) {
    if (left[key] !== right[key]) return false;
  }
  return true;
}

/** Nearest-rank quantile over an ascending sample array (0 samples → 0; `quantile` ∈ [0,1]) */
function quantileOfSortedAscending(samples: readonly number[], quantile: number): number {
  if (samples.length === 0) return 0;
  const rank = Math.ceil(quantile * samples.length);
  const index = Math.min(Math.max(rank - 1, 0), samples.length - 1);
  return samples[index];
}
