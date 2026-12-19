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
 *   {"version":1,"database":"db","days":[{"day":20261205,"fingerprint":"<day fp>"}],"metrics":["a"],"fingerprint":"<64hex>"}
 */

import { createHash } from 'node:crypto';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';

import { compareUtf8Bytes, loadDayMetrics, writeFileAtomic } from './day-metrics.ts';
import { DATABASE_METRICS_FILE_NAME, parseDateFolderName } from './format.ts';
import type { SegmentReader } from './segment-reader.ts';
import type { SegmentStore } from './segment-store.ts';

/* ---------- Constants ---------- */

/** Database-level format version written by this implementation */
export const DATABASE_METRICS_VERSION = 1;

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

/** Parsed database-level document */
export interface DatabaseMetricsFileRecord {
  version: number;
  database: string;
  days: DatabaseMetricsDayEntry[];
  metrics: string[];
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
 * Compute the database-level fingerprint: SHA-256 over `decimal(day) \0 dayFingerprint \n` of every
 * day entry, sorted ascending by day.
 */
export function computeDatabaseMetricsFingerprint(days: readonly DatabaseMetricsDayEntry[]): string {
  const ordered = [...days].sort((left, right) => left.day - right.day);
  const hash = createHash('sha256');
  for (const entry of ordered) {
    hash.update(Buffer.from(String(entry.day), 'utf8'));
    hash.update(Buffer.from([0]));
    hash.update(Buffer.from(entry.fingerprint, 'ascii'));
    hash.update(Buffer.from([10]));
  }
  return hash.digest('hex');
}

/** Canonical compact JSON serialization of the database-level record (field order fixed; matches Go) */
export function encodeDatabaseMetricsFile(record: DatabaseMetricsFileRecord): string {
  return JSON.stringify({
    version: record.version,
    database: record.database,
    days: record.days.map((entry) => ({ day: entry.day, fingerprint: entry.fingerprint })),
    metrics: record.metrics,
    fingerprint: record.fingerprint,
  });
}

/** Build the canonical record from day snapshots (sorted by day; metrics union sorted by UTF-8 bytes) */
export function buildDatabaseMetricsRecord(
  database: string,
  days: ReadonlyArray<{ day: number; fingerprint: string; metrics: readonly string[] }>,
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
  return {
    version: DATABASE_METRICS_VERSION,
    database,
    days: dayEntries,
    metrics,
    fingerprint: computeDatabaseMetricsFingerprint(dayEntries),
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

  if (record.fingerprint !== computeDatabaseMetricsFingerprint(days)) return null;
  return {
    version: DATABASE_METRICS_VERSION,
    database,
    days,
    metrics,
    fingerprint: record.fingerprint,
  };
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
        return true;
      }
    }
  } catch {
    // Unreadable existing file: fall through and overwrite it atomically.
  }
  return writeFileAtomic(filePath, content, 'database metrics file');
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

  const record = buildDatabaseMetricsRecord(database, daySnapshots);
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
