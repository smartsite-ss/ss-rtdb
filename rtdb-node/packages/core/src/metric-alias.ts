// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Metric alias mapping: `{dataDir}/{database}/aliases.json` (read-side type-migration helper, §9.3.3)
 *
 * A value type is locked by the first write, so changing the type of an existing metric is done by
 * writing a new metric with the new type and recording an alias `old -> new`. Queries issued with the
 * old name are redirected to the target metric at read time; stored segment bytes are never rewritten.
 * Aliases are operator-managed configuration (not a derived cache) and are applied transitively with a
 * hop limit; a cycle or over-long chain leaves the requested name unresolved.
 *
 * File content (compact single-line UTF-8 JSON + trailing newline):
 *   {"version":1,"database":"db","aliases":{"old.metric":"new.metric"}}
 */

import { existsSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';

import { compareUtf8Bytes, writeFileAtomic } from './day-metrics.ts';

/* ---------- Constants ---------- */

/** File name under the database directory */
export const METRIC_ALIASES_FILE_NAME = 'aliases.json';

/** Alias file format version written by this implementation */
export const METRIC_ALIASES_VERSION = 1;

/** Upper bound for reading the alias file (larger files are ignored) */
export const METRIC_ALIASES_MAX_BYTES = 4 * 1024 * 1024;

/** Maximum alias hops followed while resolving one metric name */
export const METRIC_ALIAS_MAX_HOPS = 16;

const METRIC_ALIASES_PATTERN = /^[a-zA-Z][a-zA-Z0-9_]{0,62}$/;

/* ---------- Public types ---------- */

/** Parsed alias document */
export interface MetricAliasRecord {
  version: number;
  database: string;
  /** Legacy metric name -> target metric name (sorted by UTF-8 byte order) */
  aliases: Record<string, string>;
}

/* ---------- Public functions ---------- */

/** Path of `{databaseDirectory}/aliases.json` */
export function metricAliasesFilePath(databaseDirectory: string): string {
  return join(databaseDirectory, METRIC_ALIASES_FILE_NAME);
}

/** Canonical single-line JSON encoding (sorted alias keys, trailing newline; matches Go) */
export function encodeMetricAliasesFile(record: MetricAliasRecord): string {
  const keys = Object.keys(record.aliases).sort(compareUtf8Bytes);
  const entries = keys.map((key) => `${JSON.stringify(key)}:${JSON.stringify(record.aliases[key])}`).join(',');
  return `{"version":${record.version},"database":${JSON.stringify(record.database)},"aliases":{${entries}}}\n`;
}

/** Validate a parsed alias map (sorted copy, non-empty names, no self mapping) */
export function normalizeAliases(aliases: Record<string, string>): Record<string, string> {
  const sorted: Record<string, string> = {};
  for (const key of Object.keys(aliases).sort(compareUtf8Bytes)) sorted[key] = aliases[key];
  return sorted;
}

/** Read and validate `{databaseDirectory}/aliases.json`; returns null when missing, unreadable or invalid */
export function readMetricAliases(databaseDirectory: string, database: string): MetricAliasRecord | null {
  try {
    const filePath = join(databaseDirectory, METRIC_ALIASES_FILE_NAME);
    if (!existsSync(filePath)) return null;
    const stats = statSync(filePath);
    if (!stats.isFile() || stats.size > METRIC_ALIASES_MAX_BYTES) return null;
    const parsed: unknown = JSON.parse(readFileSync(filePath, 'utf8'));
    return validateMetricAliasesRecord(parsed, database);
  } catch {
    return null;
  }
}

/** Validate a parsed JSON value as an alias record for `database` */
export function validateMetricAliasesRecord(parsed: unknown, database: string): MetricAliasRecord | null {
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return null;
  const record = parsed as Record<string, unknown>;
  if (record.version !== METRIC_ALIASES_VERSION) return null;
  if (typeof record.database !== 'string' || record.database !== database) return null;
  if (typeof record.aliases !== 'object' || record.aliases === null || Array.isArray(record.aliases)) return null;
  const aliases: Record<string, string> = {};
  for (const [key, value] of Object.entries(record.aliases as Record<string, unknown>)) {
    if (key.length === 0 || key.length > 512) return null;
    if (typeof value !== 'string' || value.length === 0 || value.length > 512) return null;
    if (key === value) return null;
    aliases[key] = value;
  }
  return { version: METRIC_ALIASES_VERSION, database, aliases: normalizeAliases(aliases) };
}

/**
 * Write `aliases.json` atomically (tmp + fsync + rename); returns true on success.
 * The caller must have validated the record (e.g. through `validateMetricAliasesRecord`).
 */
export function writeMetricAliases(databaseDirectory: string, record: MetricAliasRecord): boolean {
  return writeFileAtomic(metricAliasesFilePath(databaseDirectory), encodeMetricAliasesFile(record), 'metric alias file');
}

/**
 * Resolve a metric name through an alias map: follow `name -> target -> ...` up to
 * `METRIC_ALIAS_MAX_HOPS`. Unknown names, cycles and over-long chains return the requested name unchanged.
 */
export function resolveMetricAlias(aliases: Readonly<Record<string, string>>, metricName: string): string {
  let current = metricName;
  const visited = new Set<string>();
  for (let hop = 0; hop < METRIC_ALIAS_MAX_HOPS; hop += 1) {
    const next = aliases[current];
    if (next === undefined) return current;
    if (visited.has(current) || next === metricName) return metricName;
    visited.add(current);
    current = next;
  }
  return metricName;
}

/** Whether the alias map contains a cycle (a self mapping is rejected at validation time) */
export function hasMetricAliasCycle(aliases: Readonly<Record<string, string>>): boolean {
  for (const start of Object.keys(aliases)) {
    const seen = new Set<string>([start]);
    let current = start;
    for (let hop = 0; hop < METRIC_ALIAS_MAX_HOPS + 1; hop += 1) {
      const next = aliases[current];
      if (next === undefined) break;
      if (seen.has(next)) return true;
      seen.add(next);
      current = next;
    }
  }
  return false;
}

/** Whether a string is a valid database name (used by CLI validation helpers) */
export function isValidDatabaseName(name: string): boolean {
  return METRIC_ALIASES_PATTERN.test(name);
}
