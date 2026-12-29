// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Database-level metric metadata: `{dataDir}/{database}/metrics.json`.
 *
 * Design: `docs-e/03-详细设计/存储结构详细设计.md` §8.4 (level 2 of the two-level derived metadata).
 *
 * It is the aggregation of every persisted day sidecar (`{yyyyMMdd}/{yyyyMMdd}.metrics`): the day
 * fingerprint list, the union of all day metric names and a database-level fingerprint over the day
 * entries. Forced writes happen in the same engine operation as the day sidecar updates (day files
 * first, then this file). Missing/corrupt/structure/fingerprint-mismatched files are ignored and
 * rebuilt from the day sidecars (and, for invalid day sidecars, from the day's segment files).
 *
 * File content (compact UTF-8 JSON, no BOM, no trailing newline):
 *   {"version":2,"database":"db","days":[{"day":20261205,"fingerprint":"<day fp>"}],"metrics":["a"],
 *    "metricInfo":[{"name":"a","valueType":1,"label":"","unit":"","tags":{}}],"fingerprint":"<64hex>"}
 *
 * `metrics` stays the sorted name union used by `metricCount`; `metricInfo` carries the per-metric
 * value type (locked on first write) and the operator-supplied display name / unit / tags.
 */

import { createHash } from 'node:crypto';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { dirname, join } from 'node:path';

import { compareUtf8Bytes, loadDayMetrics, writeFileAtomic } from './day-metrics.ts';
import { DATABASE_METRICS_FILE_NAME, parseDateFolderName } from './format.ts';
import { buildTagIndex, tagIndexFilePath, writeTagIndexFile } from './tag-index.ts';
import type { SegmentReader } from './segment-reader.ts';
import type { SegmentStore } from './segment-store.ts';

/* ---------- Constants ---------- */

/** Database-level format version written by this implementation */
export const DATABASE_METRICS_VERSION = 2;

/** Upper bound for reading the database-level file (larger files are treated as corrupt and rebuilt) */
export const DATABASE_METRICS_MAX_BYTES = 64 * 1024 * 1024;

const HEX_FINGERPRINT_PATTERN = /^[0-9a-f]{64}$/;

/* ---------- Public types ---------- */

/** One persisted day sidecar summarized in the database-level file */
export interface DatabaseMetricsDayEntry {
  /** yyyyMMdd */
  day: number;
  /** Day-level segment fingerprint of `{yyyyMMdd}.metrics` */
  fingerprint: string;
}

/**
 * Per-metric metadata persisted at the database root. `valueType` is `null` until the first block is
 * committed (same rule as `MetricSummary.valueType`). `tags` is a flat string→string map with keys
 * sorted by UTF-8 bytes; `label` / `unit` are operator-supplied display data.
 */
export interface DatabaseMetricInfo {
  name: string;
  valueType: number | null;
  label: string;
  unit: string;
  tags: Record<string, string>;
}

/** Parsed database-level document */
export interface DatabaseMetricsFileRecord {
  version: number;
  database: string;
  days: DatabaseMetricsDayEntry[];
  /** Sorted name union (kept for the `metricCount` fast path) */
  metrics: string[];
  /** Per-metric metadata, sorted by `name` with the same UTF-8 byte order as `metrics` */
  metricInfo: DatabaseMetricInfo[];
  fingerprint: string;
}

export interface DatabaseMetricsRefreshOptions {
  store: SegmentStore;
  reader: SegmentReader;
  database: string;
  /** Day numbers excluded from persistence (today and the active segment's day) */
  excludedDays: ReadonlySet<number>;
  /** Day numbers whose day sidecars must be rebuilt from segments, ignoring existing sidecars */
  forcedDays?: ReadonlySet<number>;
  /** Newly seen metric keys still held in the write buffer, keyed by data day; merged into that day's sidecar */
  overlayMetrics?: ReadonlyMap<number, readonly string[]>;
  /** Whether rebuilt day sidecars and `metrics.json` may be persisted (default true) */
  persist?: boolean;
  /** Existing metric info to preserve across rebuilds (label / unit / tags / probed value types) */
  previousMetricInfo?: readonly DatabaseMetricInfo[];
  /** Value types probed from segments / the write buffer, keyed by metric name */
  valueTypes?: ReadonlyMap<string, number | null>;
}

export interface DatabaseMetricsRefreshResult {
  record: DatabaseMetricsFileRecord;
  /** Day numbers whose day inventory was rebuilt from segments during this refresh (sorted) */
  rebuiltDays: number[];
  /** True when `metrics.json` is up to date on disk (written, unchanged, or intentionally not needed) */
  persisted: boolean;
}

/* ---------- Public functions ---------- */

/** Path of `{dataDir}/{database}/metrics.json` */
export function databaseMetricsFilePath(store: SegmentStore, database: string): string {
  return join(store.databaseDirectoryPath(database), DATABASE_METRICS_FILE_NAME);
}

/**
 * Canonical JSON of `metricInfo`: fixed field order, tags sorted by UTF-8 bytes, no whitespace.
 * The same bytes are embedded in the fingerprint, so display data changes are tamper-evident.
 */
export function encodeDatabaseMetricInfo(info: readonly DatabaseMetricInfo[]): string {
  const ordered = [...info].sort((left, right) => compareUtf8Bytes(left.name, right.name));
  return `[${ordered
    .map((entry) => {
      const tags = Object.keys(entry.tags)
        .sort(compareUtf8Bytes)
        .map((key) => `${JSON.stringify(key)}:${JSON.stringify(entry.tags[key])}`)
        .join(',');
      return `{"name":${JSON.stringify(entry.name)},"valueType":${entry.valueType === null ? 'null' : entry.valueType},"label":${JSON.stringify(entry.label)},"unit":${JSON.stringify(entry.unit)},"tags":{${tags}}}`;
    })
    .join(',')}]`;
}

/** Normalize a metric-info entry: sorted tags, empty strings for absent display data */
export function normalizeDatabaseMetricInfo(name: string, valueType: number | null, label = '', unit = '', tags: Record<string, string> = {}): DatabaseMetricInfo {
  const sortedTags: Record<string, string> = {};
  for (const key of Object.keys(tags).sort(compareUtf8Bytes)) sortedTags[key] = tags[key];
  return { name, valueType, label, unit, tags: sortedTags };
}

/**
 * Compute the database-level fingerprint: SHA-256 over `decimal(day) \0 dayFingerprint \n` of every
 * day entry (ascending), followed by the canonical `metricInfo` JSON.
 */
export function computeDatabaseMetricsFingerprint(
  days: readonly DatabaseMetricsDayEntry[],
  metricInfo: readonly DatabaseMetricInfo[] = [],
): string {
  const ordered = [...days].sort((left, right) => left.day - right.day);
  const hash = createHash('sha256');
  for (const entry of ordered) {
    hash.update(Buffer.from(String(entry.day), 'utf8'));
    hash.update(Buffer.from([0]));
    hash.update(Buffer.from(entry.fingerprint, 'ascii'));
    hash.update(Buffer.from([10]));
  }
  hash.update(Buffer.from(encodeDatabaseMetricInfo(metricInfo), 'utf8'));
  return hash.digest('hex');
}

/** Canonical compact JSON serialization of the database-level record (field order fixed; matches Go) */
export function encodeDatabaseMetricsFile(record: DatabaseMetricsFileRecord): string {
  return JSON.stringify({
    version: record.version,
    database: record.database,
    days: record.days.map((entry) => ({ day: entry.day, fingerprint: entry.fingerprint })),
    metrics: record.metrics,
    metricInfo: record.metricInfo,
    fingerprint: record.fingerprint,
  });
}

/** Build the canonical record from day snapshots (sorted by day; metrics union sorted by UTF-8 bytes) */
export function buildDatabaseMetricsRecord(
  database: string,
  days: ReadonlyArray<{ day: number; fingerprint: string; metrics: readonly string[] }>,
  options: {
    /** Existing per-metric metadata (label / unit / tags / valueType) preserved by name */
    previous?: readonly DatabaseMetricInfo[];
    /** Value types probed from segments or the write buffer, keyed by metric name */
    valueTypes?: ReadonlyMap<string, number | null>;
  } = {},
): DatabaseMetricsFileRecord {
  const ordered = [...days].sort((left, right) => left.day - right.day);
  const dayEntries: DatabaseMetricsDayEntry[] = ordered.map((entry) => ({
    day: entry.day,
    fingerprint: entry.fingerprint,
  }));
  const union = new Set<string>();
  for (const entry of ordered) {
    for (const metric of entry.metrics) union.add(metric);
  }
  const metrics = [...union].sort(compareUtf8Bytes);
  const previous = new Map((options.previous ?? []).map((entry) => [entry.name, entry]));
  const metricInfo = metrics.map((name) => {
    const prior = previous.get(name);
    const valueType = options.valueTypes?.get(name) ?? prior?.valueType ?? null;
    return normalizeDatabaseMetricInfo(name, valueType, prior?.label ?? '', prior?.unit ?? '', prior?.tags ?? {});
  });
  return {
    version: DATABASE_METRICS_VERSION,
    database,
    days: dayEntries,
    metrics,
    metricInfo,
    fingerprint: computeDatabaseMetricsFingerprint(dayEntries, metricInfo),
  };
}

/**
 * Read and validate `{databaseDirectory}/metrics.json`; returns null when missing, unreadable, too large,
 * malformed, or failing structure / version / database / sort-order / fingerprint validation.
 */
export function readValidDatabaseMetricsFile(
  databaseDirectory: string,
  database: string,
): DatabaseMetricsFileRecord | null {
  try {
    const filePath = join(databaseDirectory, DATABASE_METRICS_FILE_NAME);
    const stats = statSync(filePath);
    if (!stats.isFile() || stats.size > DATABASE_METRICS_MAX_BYTES) return null;
    const text = readFileSync(filePath, 'utf8');
    const parsed: unknown = JSON.parse(text);
    return validateDatabaseMetricsRecord(parsed, database);
  } catch {
    return null;
  }
}

/** Validate a parsed JSON value as a database-level record for `database` */
export function validateDatabaseMetricsRecord(
  parsed: unknown,
  database: string,
): DatabaseMetricsFileRecord | null {
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return null;
  const record = parsed as Record<string, unknown>;
  if (record.version !== DATABASE_METRICS_VERSION) return null;
  if (typeof record.database !== 'string' || record.database !== database) return null;
  if (typeof record.fingerprint !== 'string' || !HEX_FINGERPRINT_PATTERN.test(record.fingerprint)) return null;
  if (!Array.isArray(record.days)) return null;
  if (!Array.isArray(record.metrics)) return null;
  if (!Array.isArray(record.metricInfo)) return null;

  const days: DatabaseMetricsDayEntry[] = [];
  let previousDay = 0;
  for (const item of record.days) {
    if (typeof item !== 'object' || item === null || Array.isArray(item)) return null;
    const entry = item as Record<string, unknown>;
    const day = entry.day;
    if (typeof day !== 'number' || !Number.isInteger(day)) return null;
    if (day <= previousDay || parseDateFolderName(String(day)) === null) return null;
    if (typeof entry.fingerprint !== 'string' || !HEX_FINGERPRINT_PATTERN.test(entry.fingerprint)) return null;
    days.push({ day, fingerprint: entry.fingerprint });
    previousDay = day;
  }

  const metrics: string[] = [];
  let previousMetric: string | null = null;
  for (const item of record.metrics) {
    if (typeof item !== 'string') return null;
    if (previousMetric !== null && compareUtf8Bytes(previousMetric, item) >= 0) return null;
    metrics.push(item);
    previousMetric = item;
  }

  const metricInfo: DatabaseMetricInfo[] = [];
  let previousInfoName: string | null = null;
  for (const item of record.metricInfo) {
    const info = validateDatabaseMetricInfo(item);
    if (info === null) return null;
    if (previousInfoName !== null && compareUtf8Bytes(previousInfoName, info.name) >= 0) return null;
    metricInfo.push(info);
    previousInfoName = info.name;
  }
  // `metricInfo` must describe exactly the same metric set as `metrics`; no ghost entries.
  if (metricInfo.length !== metrics.length) return null;
  for (let index = 0; index < metrics.length; index += 1) {
    if (metricInfo[index].name !== metrics[index]) return null;
  }

  if (record.fingerprint !== computeDatabaseMetricsFingerprint(days, metricInfo)) return null;
  return {
    version: DATABASE_METRICS_VERSION,
    database,
    days,
    metrics,
    metricInfo,
    fingerprint: record.fingerprint,
  };
}

/** Validate one `metricInfo` entry; unknown value types and non-string tag values are rejected */
function validateDatabaseMetricInfo(item: unknown): DatabaseMetricInfo | null {
  if (typeof item !== 'object' || item === null || Array.isArray(item)) return null;
  const entry = item as Record<string, unknown>;
  if (typeof entry.name !== 'string' || entry.name.length === 0) return null;
  if (entry.valueType !== null && ![1, 2, 3, 4].includes(entry.valueType as number)) return null;
  if (typeof entry.label !== 'string' || typeof entry.unit !== 'string') return null;
  if (typeof entry.tags !== 'object' || entry.tags === null || Array.isArray(entry.tags)) return null;
  const tags: Record<string, string> = {};
  for (const [key, value] of Object.entries(entry.tags)) {
    if (typeof value !== 'string') return null;
    tags[key] = value;
  }
  return normalizeDatabaseMetricInfo(entry.name, entry.valueType as number | null, entry.label, entry.unit, tags);
}

/**
 * Write `metrics.json` atomically when its content differs from the canonical encoding; a write
 * failure logs a warning and returns false. Returns true when the file is up to date on disk.
 */
export function writeDatabaseMetricsFile(filePath: string, record: DatabaseMetricsFileRecord): boolean {
  const content = encodeDatabaseMetricsFile(record);
  try {
    if (existsSync(filePath)) {
      const stats = statSync(filePath);
      if (stats.isFile() && stats.size === Buffer.byteLength(content, 'utf8') && readFileSync(filePath, 'utf8') === content) {
        writeTagIndexFile(tagIndexFilePath(dirname(filePath)), buildTagIndex(record));
        return true;
      }
    }
  } catch {
    // Unreadable existing file: fall through and overwrite it atomically.
  }
  const written = writeFileAtomic(filePath, content, 'database metrics file');
  if (written) writeTagIndexFile(tagIndexFilePath(dirname(filePath)), buildTagIndex(record));
  return written;
}

/**
 * Rebuild the database-level record from the current day directories.
 *
 * Every non-excluded day with segment files is loaded via `loadDayMetrics` (valid sidecars are reused;
 * missing/corrupt/fingerprint-mismatched sidecars are rebuilt from segments and persisted; `forcedDays`
 * ignore existing sidecars). Excluded days (today / active segment's day) are skipped. Day files are
 * written before `metrics.json`; the database file is written only when the record differs.
 */
export function refreshDatabaseMetrics(options: DatabaseMetricsRefreshOptions): DatabaseMetricsRefreshResult {
  const { store, reader, database, excludedDays } = options;
  const persist = options.persist !== false;
  const existingDays = store.listDayDirectories(database);
  const rebuiltSet = new Set<number>();
  const daySnapshots: Array<{ day: number; fingerprint: string; metrics: string[] }> = [];

  for (const dateNumber of existingDays) {
    if (excludedDays.has(dateNumber)) continue;
    const forced = options.forcedDays?.has(dateNumber) ?? false;
    const snapshot = loadDayMetrics({
      store,
      reader,
      database,
      dateNumber,
      persist,
      ...(forced ? { forceRebuild: true } : {}),
      ...(options.overlayMetrics?.get(dateNumber) === undefined
        ? {}
        : { extraMetrics: options.overlayMetrics.get(dateNumber) }),
    });
    if (snapshot.rebuilt || forced) rebuiltSet.add(dateNumber);
    if (snapshot.metrics.length > 0) {
      daySnapshots.push({ day: dateNumber, fingerprint: snapshot.fingerprint, metrics: snapshot.metrics });
    }
  }

  const previousMetricInfo =
    options.previousMetricInfo ?? readValidDatabaseMetricsFile(store.databaseDirectoryPath(database), database)?.metricInfo;
  const record = buildDatabaseMetricsRecord(database, daySnapshots, {
    previous: previousMetricInfo,
    valueTypes: options.valueTypes,
  });
  const databaseDirectory = store.databaseDirectoryPath(database);
  const filePath = join(databaseDirectory, DATABASE_METRICS_FILE_NAME);
  let persisted = true;
  if (persist && existsSync(databaseDirectory) && (record.days.length > 0 || existsSync(filePath))) {
    persisted = writeDatabaseMetricsFile(filePath, record);
  }
  return {
    record,
    rebuiltDays: [...rebuiltSet].sort((left, right) => left - right),
    persisted,
  };
}
