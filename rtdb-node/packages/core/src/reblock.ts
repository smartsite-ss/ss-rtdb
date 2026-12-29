// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Offline day reblock (§9.2.2 / reblock P1): rewrites the segments of selected day directories so
 * each metric's points are re-split into target-size blocks (default `write.blockTargetPoints`) and
 * re-encoded through the normal write path.
 *
 * Safety model: the command requires the data root lock (`E_DB_LOCKED` while a server runs); days
 * whose WAL is non-empty or that carry a backfill sidecar (`yyyyMMdd.bfill.seg`) are skipped so
 * unflushed or backfilled points are never dropped; the new
 * segments are built in a hidden temporary directory inside the database directory (same volume)
 * and swapped in with an in-process backup/rollback; derived metadata (`{yyyyMMdd}.metrics`,
 * `metrics.json`, `tag-index.json`) is refreshed for the rewritten days. Reblocked blocks omit the
 * 16 B receive-time window and clear block backfill flags (points are re-sequenced in timestamp
 * order). With `apply=false` the command only plans and reports the exact encoded output sizes
 * (temp files are removed, no data-root file is modified).
 */

import { existsSync, readdirSync, renameSync, rmSync, statSync, unlinkSync } from 'node:fs';
import { randomUUID } from 'node:crypto';
import { join } from 'node:path';

import { refreshDatabaseMetrics } from './database-metrics.ts';
import { ERROR_CODE, RtdbError } from './errors.ts';
import {
  SEGMENT_HEADER_SIZE,
  formatBackfillSegmentFileName,
  formatDateFolderName,
  nextDayTimestampFromDateNumber,
  parseSegmentHeader,
  timestampFromDateNumber,
} from './format.ts';
import { DataRootLock } from './lock.ts';
import { SegmentReader } from './segment-reader.ts';
import { SegmentStore } from './segment-store.ts';
import { SegmentWriter } from './segment-writer.ts';
import { ENGINE_DEFAULTS, clampEngineOption } from './types.ts';
import type { WritePoint } from './types.ts';

/* ---------- Public types ---------- */

export interface ReblockOptions {
  /** When false the run is a dry run: reports the planned outcome without modifying any file */
  apply: boolean;
  /** Restrict the rewrite to one `yyyyMMdd` day directory (null/undefined = every day) */
  dateNumber?: number | null;
  /** Target points per rewritten block (clamped to 4096..65536; default `blockTargetPoints`) */
  targetPoints?: number;
  /** Written segment format version (1 or 2); omitted = preserve the day's source version */
  formatVersion?: 1 | 2;
}

export interface ReblockSummary {
  database: string;
  dryRun: boolean;
  dateNumber: number | null;
  targetPoints: number;
  scannedDays: number;
  rewrittenDays: number[];
  skippedDays: number[];
  scannedSegments: number;
  scannedBlocks: number;
  scannedPoints: number;
  writtenSegments: number;
  writtenBlocks: number;
  beforeBytes: number;
  afterBytes: number;
  savedBytes: number;
}

/* ---------- Public entry point ---------- */

/**
 * Reblock one database offline under the data root lock. Returns the summary (same JSON fields on
 * Node and Go). Throws `E_DB_LOCKED` while a server holds the data root lock.
 */
export function reblockDatabase(dataDir: string, database: string, options: ReblockOptions): ReblockSummary {
  if (!/^[a-zA-Z][a-zA-Z0-9_]{0,62}$/.test(database)) {
    throw new RtdbError(ERROR_CODE.InvalidPoint, `Invalid database name: ${database}`);
  }
  const store = new SegmentStore({ dataDir });
  const databaseDirectory = store.databaseDirectoryPath(database);
  if (!existsSync(databaseDirectory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${databaseDirectory}`);
  }
  if (options.formatVersion !== undefined && options.formatVersion !== 1 && options.formatVersion !== 2) {
    throw new RtdbError(ERROR_CODE.InvalidPoint, `Unsupported segment format version: ${String(options.formatVersion)}`);
  }
  const lock = new DataRootLock({ dataDir: store.dataDir });
  lock.acquire();
  try {
    return runReblock(store, database, options);
  } finally {
    store.close();
    lock.release();
  }
}

function runReblock(store: SegmentStore, database: string, options: ReblockOptions): ReblockSummary {
  const targetPoints = clampEngineOption(
    'blockTargetPoints',
    options.targetPoints ?? ENGINE_DEFAULTS.blockTargetPoints,
  );
  const selectedDate = options.dateNumber ?? null;
  const reader = new SegmentReader({ store });
  const summary: ReblockSummary = {
    database,
    dryRun: !options.apply,
    dateNumber: selectedDate,
    targetPoints,
    scannedDays: 0,
    rewrittenDays: [],
    skippedDays: [],
    scannedSegments: 0,
    scannedBlocks: 0,
    scannedPoints: 0,
    writtenSegments: 0,
    writtenBlocks: 0,
    beforeBytes: 0,
    afterBytes: 0,
    savedBytes: 0,
  };
  const changedDays = new Set<number>();
  const databaseDirectory = store.databaseDirectoryPath(database);

  const days = store.listDayDirectories(database).filter((day) => selectedDate === null || day === selectedDate);
  for (const day of days) {
    summary.scannedDays += 1;
    const walBytes = store.segmentFileBytes(store.walFilePath(database, day));
    if (walBytes !== null && walBytes > 0) {
      summary.skippedDays.push(day);
      continue;
    }
    const dayDirectory = store.dayDirectoryPath(database, day);
    // The reserved backfill sidecar (`yyyyMMdd.bfill.seg`) is not part of the normal segment
    // sequences; skip such days rather than dropping or duplicating their data.
    if (existsSync(join(dayDirectory, formatBackfillSegmentFileName(day)))) {
      summary.skippedDays.push(day);
      continue;
    }
    const sequences = store.listSegmentSequences(database, day);
    if (sequences.length === 0) continue;

    const oldFiles: string[] = [];
    const metricNames = new Set<string>();
    let dayVersion: 1 | 2 = 1;
    for (const sequence of sequences) {
      const segmentFilePath = store.segmentFilePath(database, day, sequence);
      const indexFilePath = store.indexFilePathOfSegment(database, day, sequence);
      const segmentBytes = store.segmentFileBytes(segmentFilePath);
      if (segmentBytes !== null) oldFiles.push(segmentFilePath);
      const indexBytes = store.segmentFileBytes(indexFilePath);
      if (indexBytes !== null) oldFiles.push(indexFilePath);
      const inspection = reader.inspectSegment(database, day, sequence);
      if (inspection === null || inspection.entries.length === 0) continue;
      summary.scannedSegments += 1;
      const headerBytes = store.readSegmentSlice(segmentFilePath, 0, SEGMENT_HEADER_SIZE);
      const header = parseSegmentHeader(headerBytes, 0);
      if (header.version === 2) dayVersion = 2;
      summary.scannedBlocks += inspection.entries.length;
      for (const entry of inspection.entries) {
        summary.scannedPoints += entry.pointCount;
        metricNames.add(entry.metricName);
      }
    }
    if (oldFiles.length === 0 || metricNames.size === 0) continue;
    const beforeBytes = oldFiles.reduce((total, filePath) => total + (store.segmentFileBytes(filePath) ?? 0), 0);
    summary.beforeBytes += beforeBytes;

    const version = options.formatVersion ?? dayVersion;
    const tempRoot = join(databaseDirectory, `.reblock-tmp-${process.pid}-${randomUUID().slice(0, 8)}`);
    try {
      const tempStore = new SegmentStore({ dataDir: tempRoot, formatVersion: version });
      const tempWriter = new SegmentWriter({
        store: tempStore,
        database,
        blockTargetPoints: targetPoints,
        formatVersion: version,
        receivedTime: false,
        maxBufferBytes: 2_147_483_648,
        maxPendingPoints: 10_000_000,
      });
      let writtenBlocks = 0;
      try {
        const startTimestamp = timestampFromDateNumber(day);
        const endTimestamp = nextDayTimestampFromDateNumber(day) - 1;
        const chunkSize = Math.max(64_000, targetPoints);
        for (const metricName of [...metricNames].sort()) {
          const points = reader.readMetricPoints(database, metricName, {
            start: startTimestamp,
            end: endTimestamp,
            limit: Number.MAX_SAFE_INTEGER,
          });
          for (let offset = 0; offset < points.length; offset += chunkSize) {
            const chunk: WritePoint[] = [];
            for (let index = offset; index < offset + chunkSize && index < points.length; index += 1) {
              const point = points[index];
              chunk.push(
                point.quality === undefined
                  ? { metricName, timestamp: point.timestamp, value: point.value }
                  : { metricName, timestamp: point.timestamp, value: point.value, quality: point.quality },
              );
            }
            const result = tempWriter.append(chunk);
            writtenBlocks += result.blockCount;
          }
        }
        writtenBlocks += tempWriter.close().blockCount;
      } finally {
        tempWriter.dispose();
        tempStore.close();
      }

      const tempDayDirectory = join(tempRoot, database, formatDateFolderName(day));
      const newFileNames = existsSync(tempDayDirectory)
        ? readdirSync(tempDayDirectory).filter((name) => name.endsWith('.seg') || name.endsWith('.idx')).sort()
        : [];
      const newFiles = newFileNames.map((name) => join(tempDayDirectory, name));
      const afterBytes = newFiles.reduce((total, filePath) => total + statSync(filePath).size, 0);
      summary.writtenSegments += newFileNames.filter((name) => name.endsWith('.seg')).length;
      summary.writtenBlocks += writtenBlocks;
      summary.afterBytes += afterBytes;
      summary.rewrittenDays.push(day);

      if (options.apply) {
        replaceDayFiles(dayDirectory, oldFiles, newFiles, newFileNames);
        changedDays.add(day);
      }
    } finally {
      rmSync(tempRoot, { recursive: true, force: true });
    }
  }

  summary.savedBytes = summary.beforeBytes - summary.afterBytes;
  if (options.apply && changedDays.size > 0) {
    store.closeDescriptorsUnder(databaseDirectory);
    reader.evictDatabase(database);
    refreshDatabaseMetrics({
      store,
      reader,
      database,
      excludedDays: new Set<number>(),
      forcedDays: changedDays,
      persist: true,
    });
  }
  return summary;
}

/** Swap a day's segment/index files with the freshly written set; restores the backup on failure */
function replaceDayFiles(
  dayDirectory: string,
  oldFiles: readonly string[],
  newFiles: readonly string[],
  newFileNames: readonly string[],
): void {
  const backups: Array<{ original: string; backup: string }> = [];
  const placed: string[] = [];
  try {
    for (const filePath of oldFiles) {
      const backup = `${filePath}.reblock-old`;
      renameSync(filePath, backup);
      backups.push({ original: filePath, backup });
    }
    for (let index = 0; index < newFiles.length; index += 1) {
      const target = join(dayDirectory, newFileNames[index]);
      renameSync(newFiles[index], target);
      placed.push(target);
    }
  } catch (error) {
    for (const filePath of placed) {
      try {
        unlinkSync(filePath);
      } catch {
        // Ignore cleanup failures; the backup restore below is what protects the data.
      }
    }
    for (const { original, backup } of backups.reverse()) {
      try {
        if (existsSync(backup)) renameSync(backup, original);
      } catch {
        // Best-effort restore; the original error is reported below.
      }
    }
    throw new RtdbError(
      ERROR_CODE.Io,
      `Failed to replace the day segment files in ${dayDirectory}: ${(error as Error).message}`,
    );
  }
  for (const { backup } of backups) {
    try {
      unlinkSync(backup);
    } catch {
      // The `.reblock-old` backup is ignored by scanners; a leftover is harmless.
    }
  }
}
