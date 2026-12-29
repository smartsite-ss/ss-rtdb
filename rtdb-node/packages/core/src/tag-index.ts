// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Persistent inverted tag index: `{dataDir}/{database}/tag-index.json` (§9.3.1)
 *
 * A derived cache built from the `metricInfo` tags of `metrics.json`: for every `(tagKey, tagValue)`
 * pair it stores the sorted list of metrics carrying that pair. The file embeds the `metrics.json`
 * fingerprint it was built from, so any metadata change (tags, metric set, day set) makes the cache
 * stale and triggers a rebuild from the current `metrics.json`. Deleting the file is safe: the next
 * tag-filtered batch query rebuilds it.
 *
 * File content (compact single-line UTF-8 JSON, no trailing newline; matches Go):
 *   {"version":1,"database":"db","fingerprint":"<metrics fp>",
 *    "entries":[{"key":"site","value":"a","metrics":["m1","m2"]}]}
 */

import { existsSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';

import { compareUtf8Bytes, writeFileAtomic } from './day-metrics.ts';
import type { DatabaseMetricsFileRecord } from './database-metrics.ts';

/* ---------- Constants ---------- */

/** File name under the database directory */
export const TAG_INDEX_FILE_NAME = 'tag-index.json';

/** Tag index format version written by this implementation */
export const TAG_INDEX_VERSION = 1;

/** Upper bound for reading the tag index file (larger files are ignored and rebuilt) */
export const TAG_INDEX_MAX_BYTES = 64 * 1024 * 1024;

const HEX_FINGERPRINT_PATTERN = /^[0-9a-f]{64}$/;

/* ---------- Public types ---------- */

/** One inverted index entry: all metrics whose metadata tags contain `key = value` */
export interface TagIndexEntry {
  key: string;
  value: string;
  /** Metric names sorted by UTF-8 byte order */
  metrics: string[];
}

/** Parsed tag index document */
export interface TagIndexRecord {
  version: number;
  database: string;
  /** Fingerprint of the `metrics.json` this cache was built from */
  fingerprint: string;
  /** Entries sorted by (key, value) UTF-8 byte order */
  entries: TagIndexEntry[];
}

/* ---------- Public functions ---------- */

/** Path of `{databaseDirectory}/tag-index.json` */
export function tagIndexFilePath(databaseDirectory: string): string {
  return join(databaseDirectory, TAG_INDEX_FILE_NAME);
}

/** Build the inverted index from a validated database metrics record */
export function buildTagIndex(record: DatabaseMetricsFileRecord): TagIndexRecord {
  const buckets = new Map<string, { key: string; value: string; metrics: Set<string> }>();
  for (const info of record.metricInfo) {
    for (const [key, value] of Object.entries(info.tags)) {
      const bucketKey = `${key}\u0000${value}`;
      let bucket = buckets.get(bucketKey);
      if (bucket === undefined) {
        bucket = { key, value, metrics: new Set<string>() };
        buckets.set(bucketKey, bucket);
      }
      bucket.metrics.add(info.name);
    }
  }
  const entries = [...buckets.values()]
    .sort((left, right) => compareUtf8Bytes(left.key, right.key) || compareUtf8Bytes(left.value, right.value))
    .map((bucket) => ({
      key: bucket.key,
      value: bucket.value,
      metrics: [...bucket.metrics].sort(compareUtf8Bytes),
    }));
  return {
    version: TAG_INDEX_VERSION,
    database: record.database,
    fingerprint: record.fingerprint,
    entries,
  };
}

/** Canonical compact JSON encoding (field order fixed; matches Go) */
export function encodeTagIndexFile(record: TagIndexRecord): string {
  return JSON.stringify({
    version: record.version,
    database: record.database,
    fingerprint: record.fingerprint,
    entries: record.entries.map((entry) => ({
      key: entry.key,
      value: entry.value,
      metrics: entry.metrics,
    })),
  });
}

/** Read and validate `{databaseDirectory}/tag-index.json`; returns null when missing, unreadable or invalid */
export function readValidTagIndexFile(databaseDirectory: string, database: string): TagIndexRecord | null {
  try {
    const filePath = join(databaseDirectory, TAG_INDEX_FILE_NAME);
    if (!existsSync(filePath)) return null;
    const stats = statSync(filePath);
    if (!stats.isFile() || stats.size > TAG_INDEX_MAX_BYTES) return null;
    const parsed: unknown = JSON.parse(readFileSync(filePath, 'utf8'));
    return validateTagIndexRecord(parsed, database);
  } catch {
    return null;
  }
}

/** Validate a parsed JSON value as a tag index record for `database` */
export function validateTagIndexRecord(parsed: unknown, database: string): TagIndexRecord | null {
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return null;
  const record = parsed as Record<string, unknown>;
  if (record.version !== TAG_INDEX_VERSION) return null;
  if (typeof record.database !== 'string' || record.database !== database) return null;
  if (typeof record.fingerprint !== 'string' || !HEX_FINGERPRINT_PATTERN.test(record.fingerprint)) return null;
  if (!Array.isArray(record.entries)) return null;
  const entries: TagIndexEntry[] = [];
  let previousKey: string | null = null;
  let previousValue: string | null = null;
  for (const item of record.entries) {
    if (typeof item !== 'object' || item === null || Array.isArray(item)) return null;
    const entry = item as Record<string, unknown>;
    if (typeof entry.key !== 'string' || typeof entry.value !== 'string') return null;
    if (previousKey !== null) {
      const order = compareUtf8Bytes(previousKey, entry.key);
      if (order > 0 || (order === 0 && previousValue !== null && compareUtf8Bytes(previousValue, entry.value) >= 0)) {
        return null;
      }
    }
    if (!Array.isArray(entry.metrics)) return null;
    const metrics: string[] = [];
    let previousMetric: string | null = null;
    for (const metric of entry.metrics) {
      if (typeof metric !== 'string') return null;
      if (previousMetric !== null && compareUtf8Bytes(previousMetric, metric) >= 0) return null;
      metrics.push(metric);
      previousMetric = metric;
    }
    entries.push({ key: entry.key, value: entry.value, metrics });
    previousKey = entry.key;
    previousValue = entry.value;
  }
  return { version: TAG_INDEX_VERSION, database, fingerprint: record.fingerprint, entries };
}

/**
 * Write `tag-index.json` atomically when its content differs from the canonical encoding; returns true
 * when the file is up to date on disk. Write failures are logged and reported as false (derived cache).
 */
export function writeTagIndexFile(filePath: string, record: TagIndexRecord): boolean {
  const content = encodeTagIndexFile(record);
  try {
    if (existsSync(filePath)) {
      const stats = statSync(filePath);
      if (stats.isFile() && stats.size === Buffer.byteLength(content, 'utf8') && readFileSync(filePath, 'utf8') === content) {
        return true;
      }
    }
  } catch {
    // Unreadable existing file: overwrite atomically.
  }
  return writeFileAtomic(filePath, content, 'tag index file');
}

/**
 * Return the metric names matching all `(key, value)` tag pairs (AND semantics), sorted by UTF-8 bytes.
 *
 * Uses `tag-index.json` when it is valid and matches the supplied `metrics.json` fingerprint;
 * otherwise rebuilds it from `record` and writes it back next to `metrics.json` (best effort).
 */
export function queryTagIndex(
  databaseDirectory: string,
  record: DatabaseMetricsFileRecord,
  filter: ReadonlyArray<readonly [string, string]>,
): string[] {
  let index = readValidTagIndexFile(databaseDirectory, record.database);
  if (index === null || index.fingerprint !== record.fingerprint) {
    index = buildTagIndex(record);
    if (existsSync(databaseDirectory)) {
      writeTagIndexFile(tagIndexFilePath(databaseDirectory), index);
    }
  }
  const lookup = new Map<string, string[]>();
  for (const entry of index.entries) lookup.set(`${entry.key}\u0000${entry.value}`, entry.metrics);
  let candidates: string[] | null = null;
  for (const [key, value] of filter) {
    const matches = lookup.get(`${key}\u0000${value}`);
    if (matches === undefined) return [];
    if (candidates === null) {
      candidates = [...matches];
    } else {
      const allowed = new Set(matches);
      candidates = candidates.filter((name) => allowed.has(name));
    }
    if (candidates.length === 0) return [];
  }
  return (candidates ?? []).sort(compareUtf8Bytes);
}
