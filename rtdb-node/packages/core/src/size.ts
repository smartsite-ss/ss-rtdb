// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * On-disk measurement of a database (whole directory + per-day detail) and the retention-policy read.
 *
 * Why this lives in `core`: both `rtdbctl size` (offline) and the server's management API (online, see
 * `GET /api/v1/databases/{db}`) need the same arithmetic. Keeping it in `cli` would force `server -> cli`,
 * which inverts the dependency direction (`cli` already depends on `server`).
 *
 * Scope: pure filesystem arithmetic — **no data-root lock is taken**. It is intentionally safe to run while
 * the server is writing: sizes are a point-in-time snapshot (an active segment may grow right after the
 * measurement), which matches the "statistics are cacheable" contract of the management console.
 */

import { readFileSync, readdirSync, statSync } from 'node:fs';
import type { Dirent } from 'node:fs';
import { join, resolve } from 'node:path';

import { ERROR_CODE, RtdbError } from './errors.ts';
import {
  DATABASE_METRICS_FILE_NAME,
  INDEX_EXTENSION,
  SEGMENT_EXTENSION,
  WAL_EXTENSION,
  formatDateFolderName,
} from './format.ts';
import { directoryExists, measureDirectory } from './retention.ts';
import { SegmentStore } from './segment-store.ts';

/* ---------- Public types ---------- */

/** One regular file inside a day directory; `name` is relative to that directory (`/` for nested files) */
export interface DayFileEntry {
  name: string;
  bytes: number;
  /**
   * Modification time (ms epoch). The console lists it next to the size so an operator can tell a long-sealed
   * day from one that is still being appended to.
   */
  modifiedAt: number;
}

/** One database-level metadata file at the database root; `name` is the file name */
export interface MetadataFileEntry {
  name: string;
  bytes: number;
  modifiedAt: number;
}

/** Footprint of one day directory (`yyyyMMdd/`) */
export interface DaySizeEntry {
  dateNumber: number;
  /** `yyyyMMdd` label */
  dayLabel: string;
  fileCount: number;
  totalBytes: number;
  /** Every regular file under the day directory, sorted by relative name */
  files: DayFileEntry[];
}

/** Byte split by file role (management console shows segments / WAL / index separately) */
export interface DatabaseSizeBreakdown {
  segmentBytes: number;
  indexBytes: number;
  walBytes: number;
  otherBytes: number;
}

/** On-disk footprint of a database */
export interface DatabaseSizeReport {
  database: string;
  /** Absolute database directory */
  directory: string;
  fileCount: number;
  totalBytes: number;
  /** Byte split by file role */
  breakdown: DatabaseSizeBreakdown;
  /** Database-level retention override from `retention.json`; `null` = absent (global default applies) */
  retentionDays: number | null;
  /** Per-day detail (`yyyyMMdd` ascending) */
  days: DaySizeEntry[];
  /** Database-level metadata files at the database root (`metrics.json`, `quality.json`, `retention.json`) */
  metadataFiles: MetadataFileEntry[];
}

/* ---------- Measurement ---------- */

/** Measure the on-disk footprint of a database (recursive; the whole database directory plus the per-day detail) */
export function measureDatabaseSize(dataDir: string, database: string): DatabaseSizeReport {
  const store = new SegmentStore({ dataDir });
  const directory = store.databaseDirectoryPath(database);
  if (!directoryExists(directory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${directory}`);
  }
  try {
    const total = measureDirectory(directory);
    const days: DaySizeEntry[] = store.listDayDirectories(database).map((dateNumber) => {
      const files = measureDayFiles(store.dayDirectoryPath(database, dateNumber));
      return {
        dateNumber,
        dayLabel: formatDateFolderName(dateNumber),
        fileCount: files.length,
        totalBytes: files.reduce((sum, file) => sum + file.bytes, 0),
        files,
      };
    });
    return {
      database,
      directory,
      fileCount: total.fileCount,
      totalBytes: total.totalBytes,
      breakdown: measureBreakdown(directory, store.listDayDirectories(database)),
      retentionDays: readDatabaseRetentionDays(dataDir, database),
      days,
      metadataFiles: measureMetadataFiles(directory),
    };
  } finally {
    store.close();
  }
}

/** List every regular file below one day directory, sorted by its relative name */
function measureDayFiles(dayDirectory: string): DayFileEntry[] {
  const files: DayFileEntry[] = [];
  const collect = (currentDirectory: string, prefix: string): void => {
    let entries: Dirent[];
    try {
      entries = readdirSync(currentDirectory, { withFileTypes: true });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') return;
      throw error;
    }
    for (const entry of entries) {
      const name = prefix.length === 0 ? entry.name : `${prefix}/${entry.name}`;
      const entryPath = join(currentDirectory, entry.name);
      if (entry.isDirectory()) collect(entryPath, name);
      else if (entry.isFile()) {
        // One stat call serves both the size and the modification time the console displays.
        const stats = statSync(entryPath);
        files.push({ name, bytes: stats.size, modifiedAt: stats.mtimeMs });
      }
    }
  };
  collect(dayDirectory, '');
  files.sort((left, right) => (left.name < right.name ? -1 : left.name > right.name ? 1 : 0));
  return files;
}

/**
 * List database-level metadata files at the database root. Only the three known metadata files are reported:
 * a stray WAL or a user note is not metadata, and the console needs a stable, understandable set of rows.
 */
function measureMetadataFiles(databaseDirectory: string): MetadataFileEntry[] {
  const names = [DATABASE_METRICS_FILE_NAME, QUALITY_FILE_NAME, RETENTION_FILE_NAME];
  const files: MetadataFileEntry[] = [];
  for (const name of names) {
    const filePath = join(databaseDirectory, name);
    let stats;
    try {
      stats = statSync(filePath);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') continue;
      throw error;
    }
    if (stats.isFile()) files.push({ name, bytes: stats.size, modifiedAt: stats.mtimeMs });
  }
  return files;
}

/** Split a database's bytes by file role (`.seg` / `.idx` / `.wal` / everything else) */
function measureBreakdown(databaseDirectory: string, dayNumbers: readonly number[]): DatabaseSizeBreakdown {
  const breakdown: DatabaseSizeBreakdown = {
    segmentBytes: 0,
    indexBytes: 0,
    walBytes: 0,
    otherBytes: 0,
  };
  const collect = (directory: string): void => {
    let entries: Dirent[];
    try {
      entries = readdirSync(directory, { withFileTypes: true });
    } catch {
      return;
    }
    for (const entry of entries) {
      if (!entry.isFile()) continue;
      let bytes = 0;
      try {
        bytes = statSync(join(directory, entry.name)).size;
      } catch {
        continue;
      }
      if (entry.name.endsWith(SEGMENT_EXTENSION)) breakdown.segmentBytes += bytes;
      else if (entry.name.endsWith(INDEX_EXTENSION)) breakdown.indexBytes += bytes;
      else if (entry.name.endsWith(WAL_EXTENSION)) breakdown.walBytes += bytes;
      else breakdown.otherBytes += bytes;
    }
  };
  collect(databaseDirectory);
  for (const dateNumber of dayNumbers) {
    collect(join(databaseDirectory, formatDateFolderName(dateNumber)));
  }
  return breakdown;
}

/**
 * Read the database-level retention override from `{dataDir}/{database}/retention.json`; `null` when absent.
 *
 * The file name is duplicated from `engine.ts` on purpose: `engine.ts` imports this module, so importing the
 * constant back would create a cycle.
 */
export function readDatabaseRetentionDays(dataDir: string, database: string): number | null {
  return readRetentionDaysFromDirectory(join(resolve(dataDir), database));
}

const RETENTION_FILE_NAME = 'retention.json';
const QUALITY_FILE_NAME = 'quality.json';

function readRetentionDaysFromDirectory(directory: string): number | null {
  let text: string;
  try {
    text = readFileSync(join(directory, RETENTION_FILE_NAME), 'utf8');
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === 'ENOENT') return null;
    throw new RtdbError(
      ERROR_CODE.Io,
      `Failed to read the retention policy file under ${directory}: ${(error as Error).message}`,
    );
  }
  let parsed: { retentionDays?: unknown };
  try {
    parsed = JSON.parse(text) as { retentionDays?: unknown };
  } catch {
    return null;
  }
  const days = parsed.retentionDays;
  if (typeof days !== 'number' || !Number.isInteger(days)) return null;
  return days;
}
