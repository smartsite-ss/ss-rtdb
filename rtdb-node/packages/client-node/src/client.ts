// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * `@ss/rtdb-client`: the Node.js SDK over the Form B HTTP protocol (aligned with "Detailed Design v2.2" §4)
 *
 * Scope: the query/write surface (`writeBatch` / `queryRange` / `queryLast` / `queryLastBatch` / `queryCount` /
 * `queryAggregate` / `status`)
 * and two built-in policies:
 *   - **Retry**: only for `429 E_RATE_LIMITED` and transport failures (network / timeout), with exponential
 *     backoff, at most `maxRetries` (default 3, capped at 3) extra attempts; business errors (`400` / `401` /
 *     `404` / `413` / `500` ...) are **never** retried.
 *   - **Chunking**: `writeBatch` splits the input into batches of at most `maxBatchPoints` (default 100_000) and
 *     sends them **sequentially**, preserving order and keeping peak memory bounded.
 *
 * Design notes:
 *   - The SDK holds **no engine dependency**: it speaks HTTP only and uses the local protocol codec in `protocol.ts`.
 *   - `429` is decided by re-reading the response body so the caller still receives the server error code; the
 *     `Retry-After` header is **not** honored (the server always sends a fixed `1`s and embedded callers need
 *     bounded, predictable latency); the backoff base is configurable through `retryDelayMs`.
 */

import { CLIENT_ERROR_CODE, RtdbClientError } from './errors.ts';
import {
  decodeAggregateWindows,
  decodeAtPoints,
  decodePoint,
  decodeSeries,
  encodeWritePoint,
} from './protocol.ts';
import type {
  AggregateType,
  AggregateWindowResult,
  AtQueryOptions,
  ClientAtPoint,
  ClientPoint,
  ClientSeries,
  ClientWritePoint,
  JsonAtPoint,
  JsonPoint,
  JsonSeries,
  JsonWindow,
} from './protocol.ts';

/* ---------- Constants ---------- */

/** Default request timeout (ms) */
const DEFAULT_TIMEOUT_MS = 10_000;
const MIN_TIMEOUT_MS = 1_000;
const MAX_TIMEOUT_MS = 60_000;

/** Default extra attempts for retryable failures */
const DEFAULT_MAX_RETRIES = 3;
const MAX_RETRIES_LIMIT = 3;

/** Default chunk size of a single write batch (points) */
const DEFAULT_MAX_BATCH_POINTS = 100_000;

/** Default backoff base (ms); the wait for attempt `n` is `base * 2^n` */
const DEFAULT_RETRY_DELAY_MS = 200;

/** The only HTTP status that participates in backoff retry (core backpressure) */
const RETRYABLE_STATUS = 429;

/** Per-metric metadata returned by the `metrics/{db}/metadata` endpoint */
export interface RtdbMetricMetadata {
  name: string;
  valueType: number | null;
  label: string;
  unit: string;
  tags: Record<string, string>;
}

/* ---------- Public types ---------- */

export interface RtdbClientOptions {
  /** Service base URL, e.g. `http://127.0.0.1:6180` (a trailing slash is ignored) */
  baseUrl: string;
  /** Access token; when present it is sent as `Authorization: Bearer <token>` */
  token?: string;
  /** Request timeout in ms (default 10000, clamped to 1000~60000) */
  timeoutMs?: number;
  /** Extra attempts for retryable failures (default 3, capped at 3) */
  maxRetries?: number;
  /** Max points per write batch (default 100000); larger inputs are auto-chunked */
  maxBatchPoints?: number;
  /** Backoff base in ms (default 200); mainly lowered by tests to keep them fast */
  retryDelayMs?: number;
}

export interface RangeQueryOptions {
  /** Start of the range (ms epoch, inclusive) */
  start: number;
  /** End of the range (ms epoch, inclusive) */
  end: number;
  /** Max points returned; server default 100000 when omitted */
  limit?: number;
  /** Default `asc` */
  order?: 'asc' | 'desc';
}

export interface LastQueryOptions {
  /** Return the latest point at or before this timestamp; defaults to the latest overall */
  before?: number;
}

export interface CountQueryOptions {
  start: number;
  end: number;
  /** `true` counts point by point instead of using the index estimate */
  exact?: boolean;
}

export interface AggregateQueryOptions {
  start: number;
  end: number;
  type: AggregateType;
  /** Window width in ms (≥ 1) */
  windowMs: number;
}

export interface WriteBatchResult {
  /** Points actually accepted (sum over chunks, after server-side dedupe) */
  accepted: number;
}

/** Query primitive selector of `queryBatch` */
export type BatchQueryOp = 'range' | 'last' | 'count' | 'aggregate' | 'at';

/** `queryBatch` request (mirrors the `POST /api/v1/query/batch` body without `db`) */
export interface BatchQueryRequest {
  op: BatchQueryOp;
  metricNames?: readonly string[];
  tagFilter?: Record<string, string>;
  groupBy?: string;
  start?: number;
  end?: number;
  limit?: number;
  order?: 'asc' | 'desc';
  exact?: boolean;
  before?: number;
  type?: AggregateType;
  windowMs?: number;
  timestamps?: readonly number[];
  mode?: 'step' | 'linear';
}

/** One metric result inside a `queryBatch` group (only the field matching `op` is set) */
export interface BatchQueryMetricResult {
  metricName: string;
  series?: ClientSeries;
  point?: ClientPoint | null;
  count?: number;
  windows?: AggregateWindowResult[];
  points?: ClientAtPoint[];
}

/** One `queryBatch` group; `tags` is empty when `groupBy` was not requested */
export interface BatchQueryGroup {
  tags: Record<string, string>;
  results: BatchQueryMetricResult[];
}

/** `queryBatch` response */
export interface BatchQueryResponse {
  op: BatchQueryOp;
  groups: BatchQueryGroup[];
  /** Explicit metric names that do not exist on this database */
  missing: string[];
}

/** Day-granular selection for `backup` (`yyyy-MM-dd` or `yyyyMMdd`, inclusive, server local time) */
export interface BackupRangeOptions {
  startDay?: string | number;
  endDay?: string | number;
}

/** Day range reported by a range backup (`null` for a whole-database backup) */
export interface BackupRangeReport {
  startDay: number;
  endDay: number;
  dayCount: number;
  /** 00:00:00.000 of `startDay` (ms epoch, server local time) */
  startTimestamp: number;
  /** 23:59:59.999 of `endDay` (ms epoch, server local time) */
  endTimestamp: number;
}

/** Result of `backup` (`POST /api/v1/backup/:db`) */
export interface BackupReport {
  database: string;
  targetDirectory: string;
  files: number;
  totalBytes: number;
  /** `true` = range backup (restore merges those days into the database) */
  partial: boolean;
  range: BackupRangeReport | null;
  /** Day directories copied (`yyyyMMdd`, ascending); `null` for a whole-database backup */
  days: number[] | null;
}

/** Host filesystem usage for the configured monitoring path */
export interface DiskStatusReport {
  path: string;
  totalBytes: number;
  usedBytes: number;
  availableBytes: number;
  usedPercent: number;
  warnPercent: number;
  criticalPercent: number;
  state: 'ok' | 'warning' | 'critical';
}

/** `status()` report (Detailed Design §3.4; the runtime metrics reported by the server) */
export interface StatusReport {
  uptimeMs: number;
  databases: number;
  metrics: number;
  write: {
    /** Session-average write rate (accepted points / seconds since the first write) */
    pointsPerSec: number;
    buffered: number;
    duplicates: number;
    /** Points accepted as out-of-order backfill; 0 against older servers */
    backfilled?: number;
    /** Points discarded by the quality store policy (`quality.onReject='drop'`); 0 against older servers */
    qualityDropped?: number;
    tagsIgnored: number;
  };
  wal: {
    pendingBytes: number;
    outstandingBatches: number;
    /** Points in unreleased WAL batches (accepted but not yet flushed into segments) */
    pendingPoints: number;
    /** Epoch ms of the last WAL group fsync (0 = no fsync yet) */
    lastFsyncMs: number;
  };
  segments: {
    openFiles: number;
    /** Bytes occupied by today's day directories */
    bytesToday: number;
  };
  /** Host disk usage for the monitoring path; `null` when unavailable or against older servers */
  disk: DiskStatusReport | null;
  cpu: {
    /** Usage since the previous sample, percent of one core (may exceed 100) */
    percent: number;
    /** The same usage as a share of the whole machine ([0,100]) */
    systemPercent: number;
    /** Cumulative user CPU time since the engine was opened (ms) */
    userMs: number;
    /** Cumulative kernel CPU time since the engine was opened (ms) */
    systemMs: number;
  };
  memory: {
    /** Resident set size (MiB) */
    rssMb: number;
    /** Node heap total (MiB) */
    heapTotalMb: number;
    /** Node heap used (MiB) */
    heapUsedMb: number;
    /** Node external memory including ArrayBuffers (MiB) */
    externalMb: number;
    /** Host total memory (MiB) */
    systemTotalMb: number;
    /** RSS / host total memory ([0,100]) */
    systemPercent: number;
    /** Heap used / heap total ([0,100]) */
    heapPercent: number;
  };
  cache: {
    blocks: number;
    /** Decoded block cache hit rate this session ([0,1]) */
    blockHitRate: number;
    /** Node heap used (MiB) */
    heapUsedMb: number;
    /** Node external memory including ArrayBuffers (MiB) */
    externalMb: number;
  };
  gc: { count: number; totalMs: number; maxMs: number };
  query: { count: number; p50Ms: number; p95Ms: number; p99Ms: number; maxMs: number };
}

/* ---------- Multi-user administration (§3.2) ---------- */

/** User roles accepted by the multi-user API (aligned with the server `USER_ROLE`) */
export type RtdbUserRole = 'admin' | 'write' | 'readonly';

/** One user as returned by the admin API (no password material is ever returned) */
export interface UserInfo {
  username: string;
  role: RtdbUserRole;
  enabled: boolean;
  createdAt: number;
  updatedAt: number;
}

/** One API token as returned by the admin token endpoints (the plaintext only appears in `issueToken`) */
export interface TokenInfo {
  tokenId: string;
  user: string;
  role: RtdbUserRole;
  label: string;
  createdAt: number;
  expiresAt: number | null;
  revokedAt: number | null;
}

export interface CreateUserRequest {
  username: string;
  password: string;
  role?: RtdbUserRole;
  /** Defaults to `true` on the server */
  enabled?: boolean;
}

export interface UpdateUserRequest {
  role?: RtdbUserRole;
  password?: string;
  enabled?: boolean;
}

export interface IssueTokenRequest {
  user: string;
  role?: RtdbUserRole;
  label?: string;
  /** Time to live in ms; omit for a token that never expires */
  ttlMs?: number;
}

/** Result of `issueToken`: the plaintext token (returned once) and its stored metadata */
export interface IssuedTokenResult {
  token: string;
  tokenRecord: TokenInfo;
}

/* ---------- Client ---------- */

export class RtdbClient {
  private readonly baseUrl: string;
  private readonly token: string;
  private readonly timeoutMs: number;
  private readonly maxRetries: number;
  private readonly maxBatchPoints: number;
  private readonly retryDelayMs: number;

  constructor(options: RtdbClientOptions) {
    if (typeof options.baseUrl !== 'string' || options.baseUrl.trim().length === 0) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'RtdbClient.options.baseUrl must be a non-empty string');
    }
    this.baseUrl = options.baseUrl.trim().replace(/\/+$/, '');
    this.token = options.token ?? '';
    this.timeoutMs = clampInteger(options.timeoutMs ?? DEFAULT_TIMEOUT_MS, MIN_TIMEOUT_MS, MAX_TIMEOUT_MS);
    this.maxRetries = clampInteger(options.maxRetries ?? DEFAULT_MAX_RETRIES, 0, MAX_RETRIES_LIMIT);
    this.maxBatchPoints = Math.max(1, Math.trunc(options.maxBatchPoints ?? DEFAULT_MAX_BATCH_POINTS));
    this.retryDelayMs = Math.max(0, Math.trunc(options.retryDelayMs ?? DEFAULT_RETRY_DELAY_MS));
  }

  /* ---------- Write ---------- */

  /**
   * Write points; when the input exceeds `maxBatchPoints` it is split into ordered chunks and sent sequentially.
   *
   * A whole chunk is either accepted or rejected (the server applies no partial success), so a failure aborts the
   * remaining chunks and propagates the server error; `accepted` sums only the chunks that already succeeded.
   */
  async writeBatch(database: string, points: readonly ClientWritePoint[]): Promise<WriteBatchResult> {
    const databaseName = requireDatabaseName(database);
    let accepted = 0;
    for (let offset = 0; offset < points.length; offset += this.maxBatchPoints) {
      const chunk = points.slice(offset, offset + this.maxBatchPoints);
      const body = await this.request('POST', `/api/v1/write?db=${encodeURIComponent(databaseName)}`, chunk.map(encodeWritePoint));
      accepted += readIntegerField(requireObject(body, 'write response body'), 'accepted');
    }
    return { accepted };
  }

  /**
   * Write one snapshot: many metrics sharing a single timestamp in one request. The batch is accepted
   * or rejected as a whole (no partial success), keeping the fields aligned in time.
   */
  async writeSnapshot(
    database: string,
    timestamp: number,
    fields: Readonly<Record<string, ClientWritePoint['value']>>,
  ): Promise<WriteBatchResult> {
    if (!Number.isInteger(timestamp)) {
      throw new RtdbClientError(
        CLIENT_ERROR_CODE.InvalidArgument,
        `writeSnapshot.timestamp must be an integer ms epoch: ${String(timestamp)}`,
      );
    }
    const metricNames = Object.keys(fields);
    if (metricNames.length === 0) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'writeSnapshot.fields must contain at least one metric');
    }
    return this.writeBatch(
      database,
      metricNames.map((metricName) => ({ metricName, timestamp, value: fields[metricName] })),
    );
  }

  /* ---------- Query ---------- */

  async queryRange(database: string, metricName: string, options: RangeQueryOptions): Promise<ClientSeries> {
    const body = await this.request('POST', '/api/v1/query/range', {
      db: requireDatabaseName(database),
      metricName: requireMetricName(metricName),
      ...options,
    });
    return decodeSeries(readSeriesField(body));
  }

  async queryLast(database: string, metricName: string, options: LastQueryOptions = {}): Promise<ClientPoint | null> {
    const requestBody: Record<string, unknown> = {
      db: requireDatabaseName(database),
      metricName: requireMetricName(metricName),
    };
    if (options.before !== undefined) requestBody.before = options.before;
    const body = await this.request('POST', '/api/v1/query/last', requestBody);
    const record = requireObject(body, 'query/last response body');
    if (record.point === null || record.point === undefined) return null;
    return decodePoint(requireJsonPoint(record.point, 'query/last response point'));
  }

  /**
   * Latest point of **many** metrics in one round trip (`POST /api/v1/query/last-batch`).
   *
   * The returned `Map` keeps the response (= request) order so a caller can zip it with its own list; a metric with
   * no point (or a name the server no longer knows) maps to `null`. At most 1000 names per call.
   */
  async queryLastBatch(
    database: string,
    metricNames: readonly string[],
    options: LastQueryOptions = {},
  ): Promise<Map<string, ClientPoint | null>> {
    const databaseName = requireDatabaseName(database);
    if (metricNames.length === 0) {
      throw new RtdbClientError(
        CLIENT_ERROR_CODE.InvalidArgument,
        'queryLastBatch.metricNames must contain at least one metric name',
      );
    }
    const requestBody: Record<string, unknown> = {
      db: databaseName,
      metricNames: metricNames.map((metricName) => requireMetricName(metricName)),
    };
    if (options.before !== undefined) requestBody.before = options.before;
    const body = await this.request('POST', '/api/v1/query/last-batch', requestBody);
    const record = requireObject(body, 'query/last-batch response body');
    if (!Array.isArray(record.points)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/last-batch response body.points must be an array');
    }
    const latest = new Map<string, ClientPoint | null>();
    for (const entry of record.points) {
      const item = requireObject(entry, 'query/last-batch response entry');
      const metricName = item.metricName;
      if (typeof metricName !== 'string') {
        throw new RtdbClientError(
          CLIENT_ERROR_CODE.Transport,
          `query/last-batch response entry.metricName must be a string: ${String(metricName)}`,
        );
      }
      latest.set(
        metricName,
        item.point === null || item.point === undefined
          ? null
          : decodePoint(requireJsonPoint(item.point, 'query/last-batch response point')),
      );
    }
    return latest;
  }

  /**
   * Batch query (`POST /api/v1/query/batch`): run one primitive over many metrics selected by
   * `metricNames` and/or metadata `tagFilter`, optionally grouped by a metadata tag (`groupBy`).
   * Unknown metrics are listed in `missing` instead of failing the whole request.
   */
  async queryBatch(database: string, request: BatchQueryRequest): Promise<BatchQueryResponse> {
    const requestBody: Record<string, unknown> = {
      ...request,
      db: requireDatabaseName(database),
    };
    if (request.metricNames !== undefined) {
      requestBody.metricNames = request.metricNames.map((metricName) => requireMetricName(metricName));
    }
    const body = await this.request('POST', '/api/v1/query/batch', requestBody);
    const record = requireObject(body, 'query/batch response body');
    const op = record.op;
    if (op !== 'range' && op !== 'last' && op !== 'count' && op !== 'aggregate' && op !== 'at') {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `query/batch response op is invalid: ${String(op)}`);
    }
    if (!Array.isArray(record.groups)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch response body.groups must be an array');
    }
    const groups: BatchQueryGroup[] = record.groups.map((rawGroup): BatchQueryGroup => {
      const group = requireObject(rawGroup, 'query/batch group');
      const tags: Record<string, string> = {};
      const tagsRaw = group.tags;
      if (tagsRaw !== undefined && tagsRaw !== null) {
        if (typeof tagsRaw !== 'object' || Array.isArray(tagsRaw)) {
          throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch group.tags must be an object');
        }
        for (const [key, value] of Object.entries(tagsRaw as Record<string, unknown>)) {
          if (typeof value !== 'string') {
            throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch group tag values must be strings');
          }
          tags[key] = value;
        }
      }
      if (!Array.isArray(group.results)) {
        throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch group.results must be an array');
      }
      const results = group.results.map((rawResult): BatchQueryMetricResult => {
        const item = requireObject(rawResult, 'query/batch result');
        if (typeof item.metricName !== 'string') {
          throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch result.metricName must be a string');
        }
        const result: BatchQueryMetricResult = { metricName: item.metricName };
        if (op === 'range') {
          result.series = decodeSeries(requireObject(item.series, 'query/batch result.series') as unknown as JsonSeries);
        } else if (op === 'last') {
          result.point =
            item.point === null || item.point === undefined
              ? null
              : decodePoint(requireJsonPoint(item.point, 'query/batch result.point'));
        } else if (op === 'count') {
          result.count = readIntegerField(item, 'count');
        } else if (op === 'aggregate') {
          if (!Array.isArray(item.windows)) {
            throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch result.windows must be an array');
          }
          result.windows = decodeAggregateWindows(item.windows.map((value) => requireJsonWindow(value)));
        } else {
          if (!Array.isArray(item.points)) {
            throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/batch result.points must be an array');
          }
          result.points = decodeAtPoints(item.points.map((value) => requireJsonAtPoint(value)));
        }
        return result;
      });
      return { tags, results };
    });
    const missing = Array.isArray(record.missing) ? record.missing.map((value) => String(value)) : [];
    return { op, groups, missing };
  }

  async queryCount(database: string, metricName: string, options: CountQueryOptions): Promise<number> {
    const requestBody: Record<string, unknown> = {
      db: requireDatabaseName(database),
      metricName: requireMetricName(metricName),
      start: options.start,
      end: options.end,
    };
    if (options.exact !== undefined) requestBody.exact = options.exact;
    const body = await this.request('POST', '/api/v1/query/count', requestBody);
    return readIntegerField(requireObject(body, 'query/count response body'), 'count');
  }

  async queryAggregate(
    database: string,
    metricName: string,
    options: AggregateQueryOptions,
  ): Promise<AggregateWindowResult[]> {
    const body = await this.request('POST', '/api/v1/query/aggregate', {
      db: requireDatabaseName(database),
      metricName: requireMetricName(metricName),
      ...options,
    });
    const record = requireObject(body, 'query/aggregate response body');
    const windows = record.windows;
    if (!Array.isArray(windows)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/aggregate response is missing the windows array');
    }
    return decodeAggregateWindows(windows.map((item) => requireJsonWindow(item)));
  }

  /** Batch point-in-time lookup (`POST /api/v1/query/at`; Interpolation Detailed Design §4.3) */
  async queryAt(database: string, metricName: string, options: AtQueryOptions): Promise<ClientAtPoint[]> {
    if (!Array.isArray(options.timestamps) || options.timestamps.length === 0) {
      throw new RtdbClientError(
        CLIENT_ERROR_CODE.InvalidArgument,
        'queryAt requires a non-empty timestamps array',
      );
    }
    const body = await this.request('POST', '/api/v1/query/at', {
      db: requireDatabaseName(database),
      metricName: requireMetricName(metricName),
      ...options,
    });
    const record = requireObject(body, 'query/at response body');
    const points = record.points;
    if (!Array.isArray(points)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/at response is missing the points array');
    }
    return decodeAtPoints(points.map((item) => requireJsonAtPoint(item)));
  }

  /* ---------- Management ---------- */

  async status(): Promise<StatusReport> {
    const body = await this.request('GET', '/api/v1/status');
    const record = requireObject(body, 'status response body');
    const write = requireObject(record.write, 'status.write');
    const wal = requireObject(record.wal, 'status.wal');
    const segments = requireObject(record.segments, 'status.segments');
    const disk = record.disk === null || record.disk === undefined ? null : parseDiskReport(record.disk);
    const cpu = requireObject(record.cpu, 'status.cpu');
    const memory = requireObject(record.memory, 'status.memory');
    const cache = requireObject(record.cache, 'status.cache');
    const gc = requireObject(record.gc, 'status.gc');
    const query = requireObject(record.query, 'status.query');
    return {
      uptimeMs: readIntegerField(record, 'uptimeMs'),
      databases: readIntegerField(record, 'databases'),
      metrics: readIntegerField(record, 'metrics'),
      write: {
        pointsPerSec: readIntegerField(write, 'pointsPerSec'),
        buffered: readIntegerField(write, 'buffered'),
        duplicates: readIntegerField(write, 'duplicates'),
        backfilled: write.backfilled === undefined ? 0 : readIntegerField(write, 'backfilled'),
        qualityDropped: write.qualityDropped === undefined ? 0 : readIntegerField(write, 'qualityDropped'),
        tagsIgnored: readIntegerField(write, 'tagsIgnored'),
      },
      wal: {
        pendingBytes: readIntegerField(wal, 'pendingBytes'),
        outstandingBatches: readIntegerField(wal, 'outstandingBatches'),
        pendingPoints: readIntegerField(wal, 'pendingPoints'),
        lastFsyncMs: readIntegerField(wal, 'lastFsyncMs'),
      },
      segments: {
        openFiles: readIntegerField(segments, 'openFiles'),
        bytesToday: readIntegerField(segments, 'bytesToday'),
      },
      disk,
      cpu: {
        percent: readNumberField(cpu, 'percent'),
        systemPercent: readNumberField(cpu, 'systemPercent'),
        userMs: readNumberField(cpu, 'userMs'),
        systemMs: readNumberField(cpu, 'systemMs'),
      },
      memory: {
        rssMb: readNumberField(memory, 'rssMb'),
        heapTotalMb: readNumberField(memory, 'heapTotalMb'),
        heapUsedMb: readNumberField(memory, 'heapUsedMb'),
        externalMb: readNumberField(memory, 'externalMb'),
        systemTotalMb: readNumberField(memory, 'systemTotalMb'),
        systemPercent: readNumberField(memory, 'systemPercent'),
        heapPercent: readNumberField(memory, 'heapPercent'),
      },
      cache: {
        blocks: readIntegerField(cache, 'blocks'),
        blockHitRate: readNumberField(cache, 'blockHitRate'),
        heapUsedMb: readNumberField(cache, 'heapUsedMb'),
        externalMb: readNumberField(cache, 'externalMb'),
      },
      gc: {
        count: readIntegerField(gc, 'count'),
        totalMs: readNumberField(gc, 'totalMs'),
        maxMs: readNumberField(gc, 'maxMs'),
      },
      query: {
        count: readIntegerField(query, 'count'),
        p50Ms: readNumberField(query, 'p50Ms'),
        p95Ms: readNumberField(query, 'p95Ms'),
        p99Ms: readNumberField(query, 'p99Ms'),
        maxMs: readNumberField(query, 'maxMs'),
      },
    };
  }

  /** Known databases (server `GET /api/v1/databases`) */
  async listDatabases(): Promise<string[]> {
    const body = await this.request('GET', '/api/v1/databases');
    const record = requireObject(body, 'databases response body');
    if (!Array.isArray(record.databases)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'databases response is missing the databases array');
    }
    return record.databases.map((name) => String(name));
  }

  /** Metric summaries of a database (server `GET /api/v1/metrics/:db`; `valueType` follows the JSON `vt` marker) */
  async listMetrics(
    database: string,
  ): Promise<Array<{ metricName: string; firstTs: number; lastTs: number; valueType: number | null }>> {
    const databaseName = requireDatabaseName(database);
    const body = await this.request('GET', `/api/v1/metrics/${encodeURIComponent(databaseName)}`);
    const record = requireObject(body, 'metrics response body');
    if (!Array.isArray(record.metrics)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'metrics response is missing the metrics array');
    }
    return record.metrics.map((item) => {
      const summary = requireObject(item, 'metric summary');
      return {
        metricName: String(summary.metricName),
        firstTs: readIntegerField(summary, 'firstTs'),
        lastTs: readIntegerField(summary, 'lastTs'),
        valueType: summary.valueType === null ? null : readIntegerField(summary, 'valueType'),
      };
    });
  }

  /** Per-metric metadata from `metrics.json` (name / valueType / label / unit / tags) */
  async listMetricMetadata(database: string): Promise<RtdbMetricMetadata[]> {
    const databaseName = requireDatabaseName(database);
    const body = await this.request('GET', `/api/v1/metrics/${encodeURIComponent(databaseName)}/metadata`);
    const record = requireObject(body, 'metric metadata response body');
    if (!Array.isArray(record.metrics)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'metric metadata response is missing the metrics array');
    }
    return record.metrics.map((item) => {
      const entry = requireObject(item, 'metric metadata entry');
      const tags = requireObject(entry.tags, 'metric metadata tags');
      const stringTags: Record<string, string> = {};
      for (const [key, value] of Object.entries(tags)) stringTags[key] = String(value);
      return {
        name: String(entry.name),
        valueType: entry.valueType === null ? null : readIntegerField(entry, 'valueType'),
        label: String(entry.label),
        unit: String(entry.unit),
        tags: stringTags,
      };
    });
  }

  /** Merge label / unit / tags into `metrics.json` (server `PUT /api/v1/metrics/:db/metadata`) */
  async updateMetricMetadata(
    database: string,
    updates: ReadonlyArray<{ name: string; label?: string; unit?: string; tags?: Record<string, string> }>,
  ): Promise<RtdbMetricMetadata[]> {
    const databaseName = requireDatabaseName(database);
    const body = await this.request(
      'PUT',
      `/api/v1/metrics/${encodeURIComponent(databaseName)}/metadata`,
      { metrics: updates },
    );
    const record = requireObject(body, 'metric metadata response body');
    if (!Array.isArray(record.metrics)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'metric metadata response is missing the metrics array');
    }
    return record.metrics.map((item) => {
      const entry = requireObject(item, 'metric metadata entry');
      const tags = requireObject(entry.tags, 'metric metadata tags');
      const stringTags: Record<string, string> = {};
      for (const [key, value] of Object.entries(tags)) stringTags[key] = String(value);
      return {
        name: String(entry.name),
        valueType: entry.valueType === null ? null : readIntegerField(entry, 'valueType'),
        label: String(entry.label),
        unit: String(entry.unit),
        tags: stringTags,
      };
    });
  }

  /** Set the database retention policy in days (server `PUT /api/v1/retention/:db`) */
  async setRetention(database: string, days: number): Promise<void> {
    const databaseName = requireDatabaseName(database);
    await this.request('PUT', `/api/v1/retention/${encodeURIComponent(databaseName)}`, { days });
  }

  /**
   * Back up a database to `{targetDir}/{database}` (server `POST /api/v1/backup/:db`)
   *
   * With `options.startDay` / `options.endDay` (`yyyy-MM-dd` or `yyyyMMdd`, inclusive, server local time) only
   * those day directories are copied and the result becomes a *range backup*: restoring it merges the days into
   * the target database instead of replacing it.
   */
  async backup(
    database: string,
    targetDirectory: string,
    options?: BackupRangeOptions,
  ): Promise<BackupReport> {
    const databaseName = requireDatabaseName(database);
    if (typeof targetDirectory !== 'string' || targetDirectory.length === 0) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'backup targetDirectory must be a non-empty string');
    }
    const body = await this.request('POST', `/api/v1/backup/${encodeURIComponent(databaseName)}`, {
      targetDir: targetDirectory,
      ...(options?.startDay !== undefined ? { startDay: options.startDay } : {}),
      ...(options?.endDay !== undefined ? { endDay: options.endDay } : {}),
    });
    const record = requireObject(body, 'backup response body');
    const range = record.range === undefined || record.range === null ? null : (record.range as BackupReport['range']);
    return {
      database: String(record.database ?? databaseName),
      targetDirectory: String(record.targetDirectory ?? ''),
      files: readIntegerField(record, 'files'),
      totalBytes: readIntegerField(record, 'totalBytes'),
      partial: record.partial === true,
      range,
      days: Array.isArray(record.days) ? (record.days as number[]) : null,
    };
  }

  /* ---------- Multi-user administration (§3.2; the server enforces the admin scope) ---------- */

  /** List users (server `GET /api/v1/admin/users`) */
  async listUsers(): Promise<UserInfo[]> {
    const body = await this.request('GET', '/api/v1/admin/users');
    const record = requireObject(body, 'admin/users response body');
    if (!Array.isArray(record.users)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'admin/users response is missing the users array');
    }
    return record.users.map((item) => readUserInfo(item, 'admin/users user'));
  }

  /** Create a user (server `POST /api/v1/admin/users`) */
  async createUser(input: CreateUserRequest): Promise<UserInfo> {
    const body = await this.request('POST', '/api/v1/admin/users', input);
    return readUserInfo(requireObject(body, 'admin/users create response body').user, 'admin/users create user');
  }

  /** Update a user (role / password / enabled) (server `PUT /api/v1/admin/users/:name`) */
  async updateUser(username: string, patch: UpdateUserRequest): Promise<UserInfo> {
    const path = `/api/v1/admin/users/${encodeURIComponent(requireUserName(username))}`;
    const body = await this.request('PUT', path, patch);
    return readUserInfo(requireObject(body, 'admin/users update response body').user, 'admin/users update user');
  }

  /** Remove a user (server `DELETE /api/v1/admin/users/:name`) */
  async removeUser(username: string): Promise<void> {
    await this.request('DELETE', `/api/v1/admin/users/${encodeURIComponent(requireUserName(username))}`);
  }

  /** Issue an API token; the returned `token` is plaintext and shown only once (server `POST /api/v1/admin/tokens`) */
  async issueToken(input: IssueTokenRequest): Promise<IssuedTokenResult> {
    const body = await this.request('POST', '/api/v1/admin/tokens', input);
    const record = requireObject(body, 'admin/tokens issue response body');
    if (typeof record.token !== 'string' || record.token.length === 0) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'admin/tokens issue response is missing the plaintext token');
    }
    return { token: record.token, tokenRecord: readTokenInfo(record.tokenRecord, 'admin/tokens issue record') };
  }

  /** List API tokens (server `GET /api/v1/admin/tokens`) */
  async listTokens(): Promise<TokenInfo[]> {
    const body = await this.request('GET', '/api/v1/admin/tokens');
    const record = requireObject(body, 'admin/tokens response body');
    if (!Array.isArray(record.tokens)) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'admin/tokens response is missing the tokens array');
    }
    return record.tokens.map((item) => readTokenInfo(item, 'admin/tokens token'));
  }

  /** Revoke an API token (server `DELETE /api/v1/admin/tokens/:tokenId`) */
  async revokeToken(tokenId: string): Promise<void> {
    if (typeof tokenId !== 'string' || tokenId.length === 0) {
      throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'tokenId must be a non-empty string');
    }
    await this.request('DELETE', `/api/v1/admin/tokens/${encodeURIComponent(tokenId)}`);
  }

  /* ---------- Transport with retry ---------- */

  /**
   * Send one request with retry: `429` and transport failures back off exponentially up to `maxRetries` extra
   * attempts; every other outcome (including 4xx / 5xx business errors) returns or throws immediately.
   */
  private async request(method: string, path: string, body?: unknown): Promise<unknown> {
    let attempt = 0;
    for (;;) {
      try {
        const response = await this.sendOnce(method, path, body);
        if (response.status === RETRYABLE_STATUS && attempt < this.maxRetries) {
          await delayMs(this.backoffMs(attempt));
          attempt += 1;
          continue;
        }
        if (!response.ok) throw await toResponseError(response, path);
        return await readResponseBody(response, path);
      } catch (error) {
        // Business errors are final; only transport-level failures are retried.
        if (error instanceof RtdbClientError) throw error;
        if (attempt < this.maxRetries) {
          await delayMs(this.backoffMs(attempt));
          attempt += 1;
          continue;
        }
        throw toTransportError(error, path);
      }
    }
  }

  private sendOnce(method: string, path: string, body: unknown): Promise<Response> {
    const headers: Record<string, string> = {};
    if (body !== undefined) headers['Content-Type'] = 'application/json; charset=utf-8';
    if (this.token.length > 0) headers['Authorization'] = `Bearer ${this.token}`;
    const init: RequestInit = { method, headers, signal: AbortSignal.timeout(this.timeoutMs) };
    if (body !== undefined) init.body = JSON.stringify(body);
    return fetch(`${this.baseUrl}${path}`, init);
  }

  private backoffMs(attempt: number): number {
    return this.retryDelayMs * 2 ** attempt;
  }
}

/* ---------- Internals: response handling ---------- */

async function toResponseError(response: Response, path: string): Promise<RtdbClientError> {
  const parsed = await readJsonSafely(response);
  const record = isPlainObject(parsed) ? parsed : {};
  const code = typeof record.error === 'string' ? record.error : `E_HTTP_${response.status}`;
  const message = typeof record.message === 'string' ? record.message : `Request ${path} failed with HTTP ${response.status}`;
  const details = Array.isArray(record.details) ? (record.details as readonly unknown[]) : [];
  return new RtdbClientError(code, message, response.status, details);
}

async function readResponseBody(response: Response, path: string): Promise<unknown> {
  const text = await response.text();
  if (text.length === 0) return null;
  try {
    return JSON.parse(text) as unknown;
  } catch (error) {
    throw new RtdbClientError(
      CLIENT_ERROR_CODE.Transport,
      `Failed to parse the response body of ${path}: ${(error as Error).message}`,
    );
  }
}

async function readJsonSafely(response: Response): Promise<unknown> {
  try {
    const text = await response.text();
    return text.length === 0 ? null : (JSON.parse(text) as unknown);
  } catch {
    return null;
  }
}

function toTransportError(error: unknown, path: string): RtdbClientError {
  const isTimeout = error instanceof Error && (error.name === 'TimeoutError' || error.name === 'AbortError');
  if (isTimeout) {
    return new RtdbClientError(
      CLIENT_ERROR_CODE.Timeout,
      `Request ${path} timed out (exceeded the SDK request timeout)`,
      0,
    );
  }
  const message = error instanceof Error ? error.message : String(error);
  return new RtdbClientError(CLIENT_ERROR_CODE.Transport, `Request ${path} failed: ${message}`, 0);
}

/* ---------- Internals: validation ---------- */

function requireDatabaseName(database: string): string {
  if (typeof database !== 'string' || database.length === 0) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'Database name must be a non-empty string');
  }
  return database;
}

function requireMetricName(metricName: string): string {
  if (typeof metricName !== 'string' || metricName.length === 0) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'Metric name must be a non-empty string');
  }
  return metricName;
}

function requireUserName(username: string): string {
  if (typeof username !== 'string' || username.length === 0) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.InvalidArgument, 'User name must be a non-empty string');
  }
  return username;
}

function readUserInfo(value: unknown, label: string): UserInfo {
  const record = requireObject(value, label);
  return {
    username: String(record.username ?? ''),
    role: readRole(record.role, label),
    enabled: record.enabled === true,
    createdAt: readIntegerField(record, 'createdAt'),
    updatedAt: readIntegerField(record, 'updatedAt'),
  };
}

function readTokenInfo(value: unknown, label: string): TokenInfo {
  const record = requireObject(value, label);
  return {
    tokenId: String(record.tokenId ?? ''),
    user: String(record.user ?? ''),
    role: readRole(record.role, label),
    label: typeof record.label === 'string' ? record.label : '',
    createdAt: readIntegerField(record, 'createdAt'),
    expiresAt: readNullableIntegerField(record, 'expiresAt'),
    revokedAt: readNullableIntegerField(record, 'revokedAt'),
  };
}

/** Validate and decode the status `disk` section (used only when the server reports it) */
function parseDiskReport(value: unknown): DiskStatusReport {
  const record = requireObject(value, 'status.disk');
  const state = record.state;
  if (state !== 'ok' && state !== 'warning' && state !== 'critical') {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `Response field status.disk.state is not a valid state: ${String(state)}`);
  }
  if (typeof record.path !== 'string') {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `Response field status.disk.path must be a string: ${String(record.path)}`);
  }
  return {
    path: record.path,
    totalBytes: readIntegerField(record, 'totalBytes'),
    usedBytes: readIntegerField(record, 'usedBytes'),
    availableBytes: readIntegerField(record, 'availableBytes'),
    usedPercent: readNumberField(record, 'usedPercent'),
    warnPercent: readIntegerField(record, 'warnPercent'),
    criticalPercent: readIntegerField(record, 'criticalPercent'),
    state,
  };
}

function readRole(value: unknown, label: string): RtdbUserRole {
  if (value === 'admin' || value === 'write' || value === 'readonly') return value;
  throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `${label}.role is not a valid role: ${String(value)}`);
}

function requireObject(value: unknown, label: string): Record<string, unknown> {
  if (!isPlainObject(value)) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `${label} must be a JSON object`);
  }
  return value;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function readIntegerField(container: Record<string, unknown>, fieldName: string): number {
  const value = container[fieldName];
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `Response field ${fieldName} must be an integer: ${String(value)}`);
  }
  return value;
}

/** Read a finite (possibly fractional) numeric field (used by the status float metrics: hit rate / MiB / ms) */
function readNumberField(container: Record<string, unknown>, fieldName: string): number {
  const value = container[fieldName];
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `Response field ${fieldName} must be a number: ${String(value)}`);
  }
  return value;
}

/** Read an optional integer field: `null` / `undefined` map to `null`, a non-integer is a transport error */
function readNullableIntegerField(container: Record<string, unknown>, fieldName: string): number | null {
  const value = container[fieldName];
  if (value === null || value === undefined) return null;
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    throw new RtdbClientError(
      CLIENT_ERROR_CODE.Transport,
      `Response field ${fieldName} must be an integer or null: ${String(value)}`,
    );
  }
  return value;
}

function readSeriesField(body: unknown): JsonSeries {
  const record = requireObject(body, 'query/range response body');
  const series = requireObject(record.series, 'query/range response series');
  const points = series.points;
  if (!Array.isArray(points)) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/range response series.points must be an array');
  }
  const decoded: JsonSeries = {
    metricName: String(series.metricName ?? ''),
    points: points.map((item) => requireJsonPoint(item, 'query/range point')),
  };
  const received = series.received;
  if (
    typeof received === 'object' &&
    received !== null &&
    typeof (received as { min?: unknown }).min === 'number' &&
    typeof (received as { max?: unknown }).max === 'number'
  ) {
    const window = received as { min: number; max: number };
    decoded.received = { min: window.min, max: window.max };
  }
  return decoded;
}

function requireJsonPoint(value: unknown, label: string): JsonPoint {
  const record = requireObject(value, label);
  const timestamp = record.t;
  const marker = record.vt;
  if (typeof timestamp !== 'number' || !Number.isInteger(timestamp)) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `${label}.t must be an integer timestamp`);
  }
  if (typeof marker !== 'number') {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, `${label}.vt must carry a value type marker`);
  }
  const point: JsonPoint = { t: timestamp, v: record.v as JsonPoint['v'], vt: marker as JsonPoint['vt'] };
  if (typeof record.q === 'number') point.q = record.q;
  return point;
}

function requireJsonAtPoint(value: unknown): JsonAtPoint {
  const record = requireObject(value, 'query/at point');
  const timestamp = record.t;
  const marker = record.vt;
  if (typeof timestamp !== 'number' || !Number.isInteger(timestamp)) {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/at point.t must be an integer timestamp');
  }
  if (typeof marker !== 'number') {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/at point.vt must carry a value type marker');
  }
  if (typeof record.state !== 'string') {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/at point.state must be a string');
  }
  const point: JsonAtPoint = { t: timestamp, v: record.v as JsonAtPoint['v'], vt: marker as JsonAtPoint['vt'], state: record.state };
  if (typeof record.q === 'number') point.q = record.q;
  return point;
}

function requireJsonWindow(value: unknown): JsonWindow {
  const record = requireObject(value, 'query/aggregate window');
  const marker = record.vt;
  if (typeof record.start !== 'number' || typeof record.end !== 'number' || typeof marker !== 'number') {
    throw new RtdbClientError(CLIENT_ERROR_CODE.Transport, 'query/aggregate window is missing start/end/vt');
  }
  return {
    start: record.start,
    end: record.end,
    v: record.v as JsonWindow['v'],
    vt: marker as JsonWindow['vt'],
    count: typeof record.count === 'number' ? record.count : 0,
  };
}

function clampInteger(value: number, min: number, max: number): number {
  const truncated = Math.trunc(value);
  if (!Number.isFinite(truncated)) return min;
  if (truncated < min) return min;
  if (truncated > max) return max;
  return truncated;
}

function delayMs(milliseconds: number): Promise<void> {
  if (milliseconds <= 0) return Promise.resolve();
  return new Promise<void>((resolvePromise) => {
    setTimeout(resolvePromise, milliseconds);
  });
}
