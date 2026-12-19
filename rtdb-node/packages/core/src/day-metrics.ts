// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Day metric inventory sidecar: `{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}.metrics`.
 *
 * Design: `docs-e/03-详细设计/存储结构详细设计.md` §8.3 (level 1 of the two-level derived metadata).
 *
 * The sidecar is a derived, rebuildable cache of the distinct metric names present in one day directory.
 * It is never a source of truth: a missing, unreadable, corrupt, version-mismatched, day-mismatched or
 * fingerprint-mismatched file is ignored and rebuilt from the day's segment files. The segment files
 * (`.seg`) remain the only truth, so retention (whole-day deletion), backup, archive and restore need no
 * extra bookkeeping. Database-level aggregation lives in `database-metrics.ts` (`metrics.json`).
 *
 * File content (compact UTF-8 JSON, no BOM, no trailing newline):
 *   {"version":1,"day":20261219,"fingerprint":"<sha256hex>","metrics":["a","b"]}
 *
 * `metrics` is deduplicated and sorted ascending by **UTF-8 byte order** (Node's default string compare
 * is UTF-16 code-unit order and would disagree with Go's `sort.Strings`).
 *
 * Fingerprint scope: the day's primary segments `yyyyMMdd-NNN.seg` and the reserved backfill segment
 * `yyyyMMdd.bfill.seg`, sorted by the UTF-8 byte order of their file names; for each file append
 * `name \0 size \0 mtimeMs \n` (mtimeMs truncated to an integer) and take the SHA-256 as lowercase hex.
 * `.idx`, `.wal`, `.metrics` and unknown files are excluded.
 */

import { createHash } from 'node:crypto';
import type { Dirent } from 'node:fs';
import {
  closeSync,
  fsyncSync,
  openSync,
  readFileSync,
  readdirSync,
  renameSync,
  statSync,
  unlinkSync,
  writeSync,
} from 'node:fs';
import { join } from 'node:path';

import { ERROR_CODE, RtdbError, isRtdbError } from './errors.ts';
import {
  formatBackfillSegmentFileName,
  formatDayMetricsFileName,
  indexFileNameOfSegmentFileName,
  parseSegmentFileName,
} from './format.ts';
import type { SegmentReader } from './segment-reader.ts';
import type { SegmentStore } from './segment-store.ts';

/* ---------- Constants ---------- */

/** Sidecar format version written by this implementation */
export const DAY_METRICS_VERSION = 1;

/** Upper bound for reading a sidecar (larger files are treated as corrupt and rebuilt) */
export const DAY_METRICS_MAX_BYTES = 64 * 1024 * 1024;

/* ---------- Public types ---------- */

/** One segment file entering the day fingerprint */
export interface DayMetricsSegmentEntry {
  /** File name inside the day directory (`yyyyMMdd-NNN.seg` or `yyyyMMdd.bfill.seg`) */
  name: string;
  /** File byte size */
  size: number;
  /** Modification time (ms epoch; truncated to an integer before hashing) */
  mtimeMs: number;
}

/** Parsed sidecar document */
export interface DayMetricsFileRecord {
  version: number;
  /** yyyyMMdd */
  day: number;
  fingerprint: string;
  metrics: string[];
}

export interface DayMetricsLoadOptions {
  store: SegmentStore;
  reader: SegmentReader;
  database: string;
  /** yyyyMMdd */
  dateNumber: number;
  /** Whether a rebuilt sidecar may be persisted (false for today's / an active segment's day) */
  persist: boolean;
  /**
   * Ignore any existing sidecar and always rebuild from the segment files (used by the forced range
   * rebuild `rebuildMetricMetadata`).
   */
  forceRebuild?: boolean;
  /**
   * Metric names known from the write buffer for this day. They are stable keys only (never values or
   * timestamps) and are merged into the sidecar so a newly seen metric is persisted immediately instead
   * of waiting for its first flush / day rollover.
   */
  extraMetrics?: readonly string[];
}

export interface DayMetricsSnapshot {
  dateNumber: number;
  /** Deduplicated metric names (ascending by UTF-8 bytes) */
  metrics: string[];
  fingerprint: string;
  /** True when rebuilt from segment files because the sidecar was missing or invalid */
  rebuilt: boolean;
  /** True when a rebuilt sidecar was written to disk */
  persisted: boolean;
}

/* ---------- Public functions ---------- */

/** Compare two strings by UTF-8 byte order (matches Go `sort.Strings` / UTF-8 ordering) */
export function compareUtf8Bytes(left: string, right: string): number {
  if (left === right) return 0;
  return Buffer.compare(Buffer.from(left, 'utf8'), Buffer.from(right, 'utf8'));
}

/**
 * Compute the day segment fingerprint: SHA-256 over `name \0 size \0 mtimeMs \n` of every entry, sorted
 * ascending by the UTF-8 byte order of the name.
 */
export function computeDayMetricsFingerprint(entries: readonly DayMetricsSegmentEntry[]): string {
  const ordered = [...entries].sort((left, right) => compareUtf8Bytes(left.name, right.name));
  const hash = createHash('sha256');
  for (const entry of ordered) {
    hash.update(Buffer.from(entry.name, 'utf8'));
    hash.update(Buffer.from([0]));
    hash.update(Buffer.from(String(Math.trunc(entry.size)), 'utf8'));
    hash.update(Buffer.from([0]));
    hash.update(Buffer.from(String(Math.trunc(entry.mtimeMs)), 'utf8'));
    hash.update(Buffer.from([10]));
  }
  return hash.digest('hex');
}

/** Canonical compact JSON serialization of a sidecar record (field order fixed; matches the Go writer) */
export function encodeDayMetricsFile(record: DayMetricsFileRecord): string {
  return JSON.stringify({
    version: record.version,
    day: record.day,
    fingerprint: record.fingerprint,
    metrics: record.metrics,
  });
}

/**
 * Load the distinct metric names of one day directory.
 *
 * When a valid sidecar (version / day / fingerprint match) exists, its metric list is returned directly;
 * otherwise the names are rebuilt from the day's segment files (sealed: `.idx` mirror; unsealed or corrupt
 * mirror: tolerant block-header scan) and, when `persist` is true and the result is non-empty, written back
 * atomically. A write failure is logged and ignored; the computed result is still returned.
 */
export function loadDayMetrics(options: DayMetricsLoadOptions): DayMetricsSnapshot {
  const { store, reader, database, dateNumber, persist } = options;
  const extraMetrics = options.extraMetrics ?? [];
  const dayDirectory = store.dayDirectoryPath(database, dateNumber);
  const files = collectDaySegmentFiles(dayDirectory, dateNumber);
  const fingerprint = computeDayMetricsFingerprint(files);
  const sidecarPath = join(dayDirectory, formatDayMetricsFileName(dateNumber));

  if (files.length === 0) {
    // A freshly opened day can hold only WAL (no segment yet). An existing sidecar with the empty-file
    // fingerprint is still valid, and buffered keys are stable metadata: create/update it once instead of
    // waiting for the first block flush.
    const existing = options.forceRebuild === true
      ? null
      : readValidDayMetricsFile(sidecarPath, dateNumber, fingerprint);
    if (existing !== null) {
      const merged = mergeMetricNames(existing, extraMetrics);
      if (!merged.changed) return { dateNumber, metrics: existing, fingerprint, rebuilt: false, persisted: false };
      if (persist) {
        const persisted = writeFileAtomic(
          sidecarPath,
          encodeDayMetricsFile({ version: DAY_METRICS_VERSION, day: dateNumber, fingerprint, metrics: merged.metrics }),
          'day metric sidecar',
        );
        return { dateNumber, metrics: merged.metrics, fingerprint, rebuilt: false, persisted };
      }
      return { dateNumber, metrics: merged.metrics, fingerprint, rebuilt: false, persisted: false };
    }
    if (extraMetrics.length === 0 || !persist) {
      if (persist) removeFileQuietly(sidecarPath);
      return { dateNumber, metrics: [], fingerprint, rebuilt: false, persisted: false };
    }
    const metrics = [...new Set(extraMetrics)].sort(compareUtf8Bytes);
    const persisted = writeFileAtomic(
      sidecarPath,
      encodeDayMetricsFile({ version: DAY_METRICS_VERSION, day: dateNumber, fingerprint, metrics }),
      'day metric sidecar',
    );
    return { dateNumber, metrics, fingerprint, rebuilt: true, persisted };
  }

  const existing = options.forceRebuild === true
    ? null
    : readValidDayMetricsFile(sidecarPath, dateNumber, fingerprint);
  if (existing !== null) {
    const merged = mergeMetricNames(existing, extraMetrics);
    if (!merged.changed) {
      return { dateNumber, metrics: existing, fingerprint, rebuilt: false, persisted: false };
    }
    const persisted = persist
      ? writeFileAtomic(
          sidecarPath,
          encodeDayMetricsFile({ version: DAY_METRICS_VERSION, day: dateNumber, fingerprint, metrics: merged.metrics }),
          'day metric sidecar',
        )
      : false;
    return { dateNumber, metrics: merged.metrics, fingerprint, rebuilt: false, persisted };
  }

  const names = new Set<string>();
  for (const file of files) {
    const segmentNames = reader.metricNamesOfSegmentFile(file.segmentFilePath, file.indexFilePath);
    for (const metricName of segmentNames) names.add(metricName);
  }
  const metrics = mergeMetricNames([...names], extraMetrics).metrics;
  let persisted = false;
  if (persist && metrics.length > 0) {
    const content = encodeDayMetricsFile({
      version: DAY_METRICS_VERSION,
      day: dateNumber,
      fingerprint,
      metrics,
    });
    persisted = writeFileAtomic(sidecarPath, content, 'day metric sidecar');
  }
  return { dateNumber, metrics, fingerprint, rebuilt: true, persisted };
}

/**
 * Merge stable metric keys into a base list. Only names are stored — never real-time values, timestamps or
 * counters — so a write that does not introduce a new key cannot change the persisted metadata body.
 */
function mergeMetricNames(base: readonly string[], extra: readonly string[]): { metrics: string[]; changed: boolean } {
  const names = new Set(base);
  let changed = false;
  for (const name of extra) {
    if (!names.has(name)) {
      names.add(name);
      changed = true;
    }
  }
  return { metrics: [...names].sort(compareUtf8Bytes), changed };
}

/** Whether the day directory contains at least one primary or backfill segment file (false when missing) */
export function dayDirectoryHasSegmentFiles(dayDirectory: string, dateNumber: number): boolean {
  let entries: Dirent[];
  try {
    entries = readdirSync(dayDirectory, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') return false;
    throw toIoError(`Failed to read the day directory ${dayDirectory}`, error);
  }
  const backfillName = formatBackfillSegmentFileName(dateNumber);
  for (const entry of entries) {
    if (!entry.isFile()) continue;
    if (entry.name === backfillName) return true;
    const parsed = parseSegmentFileName(entry.name);
    if (parsed !== null && parsed.dateNumber === dateNumber) return true;
  }
  return false;
}

/**
 * Whether the day directory can contribute a persisted inventory: it has segment files, or a WAL-only
 * day already carries a sidecar created from buffered/replayed keys.
 */
export function dayDirectoryHasPersistableInventory(dayDirectory: string, dateNumber: number): boolean {
  if (dayDirectoryHasSegmentFiles(dayDirectory, dateNumber)) return true;
  try {
    return statSync(join(dayDirectory, formatDayMetricsFileName(dateNumber))).isFile();
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') return false;
    throw toIoError(`Failed to inspect the day inventory ${dayDirectory}`, error);
  }
}

export interface DayMetricsSegmentReadOptions {
  store: SegmentStore;
  reader: SegmentReader;
  database: string;
  /** yyyyMMdd */
  dateNumber: number;
}

/**
 * Rebuild one day's metric inventory from its segment files only: any existing sidecar is ignored and
 * nothing is written. Used for the runtime overlay of today / the active segment's day and by the
 * forced range rebuild.
 */
export function readDayMetricsFromSegments(options: DayMetricsSegmentReadOptions): DayMetricsSnapshot {
  const { store, reader, database, dateNumber } = options;
  const dayDirectory = store.dayDirectoryPath(database, dateNumber);
  const files = collectDaySegmentFiles(dayDirectory, dateNumber);
  const fingerprint = computeDayMetricsFingerprint(files);
  const names = new Set<string>();
  for (const file of files) {
    const segmentNames = reader.metricNamesOfSegmentFile(file.segmentFilePath, file.indexFilePath);
    for (const metricName of segmentNames) names.add(metricName);
  }
  return {
    dateNumber,
    metrics: [...names].sort(compareUtf8Bytes),
    fingerprint,
    rebuilt: true,
    persisted: false,
  };
}

/* ---------- Internals ---------- */

interface DaySegmentFile {
  name: string;
  segmentFilePath: string;
  indexFilePath: string;
  size: number;
  mtimeMs: number;
}

/** Enumerate the day's primary and backfill segment files with their size and mtime (missing dir = empty) */
function collectDaySegmentFiles(dayDirectory: string, dateNumber: number): DaySegmentFile[] {
  let entries: Dirent[];
  try {
    entries = readdirSync(dayDirectory, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') return [];
    throw toIoError(`Failed to read the day directory ${dayDirectory}`, error);
  }
  const backfillName = formatBackfillSegmentFileName(dateNumber);
  const files: DaySegmentFile[] = [];
  for (const entry of entries) {
    if (!entry.isFile()) continue;
    const name = entry.name;
    let indexName: string;
    if (name === backfillName) {
      indexName = indexFileNameOfSegmentFileName(name);
    } else {
      const parsed = parseSegmentFileName(name);
      if (parsed === null || parsed.dateNumber !== dateNumber) continue;
      indexName = indexFileNameOfSegmentFileName(name);
    }
    const segmentFilePath = join(dayDirectory, name);
    let stats;
    try {
      stats = statSync(segmentFilePath);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') continue;
      throw toIoError(`Failed to read the segment file size ${segmentFilePath}`, error);
    }
    if (!stats.isFile()) continue;
    files.push({
      name,
      segmentFilePath,
      indexFilePath: join(dayDirectory, indexName),
      size: stats.size,
      mtimeMs: Math.trunc(stats.mtimeMs),
    });
  }
  files.sort((left, right) => compareUtf8Bytes(left.name, right.name));
  return files;
}

/** Read and validate a sidecar; returns its metric list, or null when missing/invalid (triggers rebuild) */
function readValidDayMetricsFile(
  filePath: string,
  dateNumber: number,
  fingerprint: string,
): string[] | null {
  try {
    const stats = statSync(filePath);
    if (!stats.isFile() || stats.size > DAY_METRICS_MAX_BYTES) return null;
    const text = readFileSync(filePath, 'utf8');
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return null;
    const record = parsed as Record<string, unknown>;
    if (record.version !== DAY_METRICS_VERSION) return null;
    if (record.day !== dateNumber) return null;
    if (record.fingerprint !== fingerprint) return null;
    if (!Array.isArray(record.metrics)) return null;
    const metrics: string[] = [];
    for (const item of record.metrics) {
      if (typeof item !== 'string') return null;
      metrics.push(item);
    }
    return metrics;
  } catch {
    // Missing, unreadable or corrupt sidecar: ignore and rebuild from the segments.
    return null;
  }
}

/** Atomic write (`tmp + fsync + rename`); on failure logs a warning and returns false */
export function writeFileAtomic(filePath: string, content: string, label = 'file'): boolean {
  const temporaryFilePath = `${filePath}.tmp`;
  try {
    const bytes = Buffer.from(content, 'utf8');
    const fileDescriptor = openSync(temporaryFilePath, 'w');
    try {
      let written = 0;
      while (written < bytes.length) {
        const chunk = writeSync(fileDescriptor, bytes, written, bytes.length - written);
        if (chunk <= 0) throw new Error('write made no progress');
        written += chunk;
      }
      fsyncSync(fileDescriptor);
    } finally {
      closeSync(fileDescriptor);
    }
    renameSync(temporaryFilePath, filePath);
    return true;
  } catch (error) {
    removeFileQuietly(temporaryFilePath);
    console.warn(
      `[ss-rtdb] Failed to write the ${label} ${filePath}: ${error instanceof Error ? error.message : String(error)}`,
    );
    return false;
  }
}

function removeFileQuietly(filePath: string): void {
  try {
    unlinkSync(filePath);
  } catch {
    // Cleanup failure does not affect the main flow (missing file or Windows sharing violation)
  }
}

function toIoError(action: string, error: unknown): RtdbError {
  if (isRtdbError(error)) return error;
  const code = (error as NodeJS.ErrnoException).code;
  const message = error instanceof Error ? error.message : String(error);
  return new RtdbError(ERROR_CODE.Io, `${action}: ${code === undefined ? message : `${code} ${message}`}`);
}
