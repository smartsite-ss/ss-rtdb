// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Offline fine-grained retention compaction (§9.3.4): rewrites day segments dropping blocks whose
 * metric retention has expired for that day.
 *
 * Retention rules (see `retention.ts`): the longest matching `retention.json` prefix rule wins,
 * otherwise the database-level `retentionDays` override, otherwise the caller-supplied global default.
 * A day directory is deleted whole when no segment remains; days whose WAL is non-empty are skipped so
 * unflushed accepted points are never dropped. With `expire=false` the command only plans the drops
 * (dry run: no file is modified). All rewrites are tmp + fsync + rename; a rewritten segment keeps the
 * remaining blocks byte-for-byte, recomputes header flags / Footer CRC / index region and rewrites the
 * `.idx` mirror. Derived metadata (`{yyyyMMdd}.metrics`, `metrics.json`, `tag-index.json`) is refreshed
 * for the changed days after the rewrite.
 */

import {
  closeSync,
  fsyncSync,
  openSync,
  renameSync,
  unlinkSync,
  writeSync,
} from 'node:fs';
import { refreshDatabaseMetrics } from './database-metrics.ts';
import { ERROR_CODE, RtdbError } from './errors.ts';
import {
  BLOCK_FLAG,
  SEGMENT_FOOTER_SIZE,
  SEGMENT_HEADER_FLAG,
  SEGMENT_HEADER_SIZE,
  encodeIndexRegion,
  encodeSegmentFooter,
  parseSegmentHeader,
  tryParseBlockHeader,
} from './format.ts';
import type { SegmentBlockIndexEntry } from './format.ts';
import { DataRootLock } from './lock.ts';
import {
  deleteDayDirectory,
  directoryExists,
  effectiveRetentionDays,
  isDayDirectoryExpired,
  readRetentionPolicyFile,
} from './retention.ts';
import { SegmentReader } from './segment-reader.ts';
import { SegmentStore } from './segment-store.ts';

/* ---------- Public types ---------- */

export interface CompactionOptions {
  /** When false the run is a dry run: it reports planned drops without modifying any file */
  expire: boolean;
  /** Restrict the rewrite to one `yyyyMMdd` day directory (null/undefined = every day) */
  dateNumber?: number | null;
  /** Global default retention days used when `retention.json` has no valid `retentionDays` */
  defaultRetentionDays?: number;
  /** Clock override for tests (ms epoch) */
  nowMs?: number;
}

export interface CompactionSummary {
  database: string;
  expire: boolean;
  dryRun: boolean;
  dateNumber: number | null;
  scannedDays: number;
  rewrittenSegments: number;
  deletedSegments: number;
  droppedBlocks: number;
  droppedPoints: number;
  deletedDays: number[];
  skippedDays: number[];
  freedBytes: number;
}

/* ---------- Public entry point ---------- */

/**
 * Compact one database offline under the data root lock. Returns the summary (same JSON fields on
 * Node and Go). Throws `E_DB_LOCKED` while a server holds the data root lock.
 */
export function compactDatabase(dataDir: string, database: string, options: CompactionOptions): CompactionSummary {
  if (!/^[a-zA-Z][a-zA-Z0-9_]{0,62}$/.test(database)) {
    throw new RtdbError(ERROR_CODE.InvalidPoint, `Invalid database name: ${database}`);
  }
  const store = new SegmentStore({ dataDir });
  const databaseDirectory = store.databaseDirectoryPath(database);
  if (!directoryExists(databaseDirectory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${databaseDirectory}`);
  }
  const lock = new DataRootLock({ dataDir: store.dataDir });
  lock.acquire();
  try {
    return runCompaction(store, database, options);
  } finally {
    store.close();
    lock.release();
  }
}

function runCompaction(store: SegmentStore, database: string, options: CompactionOptions): CompactionSummary {
  const reader = new SegmentReader({ store });
  const databaseDirectory = store.databaseDirectoryPath(database);
  const policy = readRetentionPolicyFile(databaseDirectory);
  const fallbackDays = options.defaultRetentionDays ?? 0;
  const databaseDays = policy?.retentionDays ?? fallbackDays;
  const effectivePolicy = { retentionDays: databaseDays, prefixes: policy?.prefixes ?? [] };
  const now = options.nowMs ?? Date.now();
  const selectedDate = options.dateNumber ?? null;
  const summary: CompactionSummary = {
    database,
    expire: options.expire,
    dryRun: !options.expire,
    dateNumber: selectedDate,
    scannedDays: 0,
    rewrittenSegments: 0,
    deletedSegments: 0,
    droppedBlocks: 0,
    droppedPoints: 0,
    deletedDays: [],
    skippedDays: [],
    freedBytes: 0,
  };

  const allDays = store.listDayDirectories(database).filter((day) => selectedDate === null || day === selectedDate);
  const changedDays = new Set<number>();
  for (const day of allDays) {
    summary.scannedDays += 1;
    const walBytes = store.segmentFileBytes(store.walFilePath(database, day));
    if (walBytes !== null && walBytes > 0) {
      summary.skippedDays.push(day);
      continue;
    }
    const sequences = store.listSegmentSequences(database, day);
    if (sequences.length === 0) continue;
    const dayDirectory = store.dayDirectoryPath(database, day);
    let dayChanged = false;
    for (const sequence of sequences) {
      const inspection = reader.inspectSegment(database, day, sequence);
      if (inspection === null) continue;
      const expiredEntries: boolean[] = inspection.entries.map((entry) =>
        isDayDirectoryExpired(day, effectiveRetentionDays(effectivePolicy, entry.metricName, fallbackDays), now),
      );
      const droppedIndexes: number[] = [];
      for (let index = 0; index < expiredEntries.length; index += 1) {
        if (expiredEntries[index]) droppedIndexes.push(index);
      }
      if (droppedIndexes.length === 0) continue;
      const keptEntries: SegmentBlockIndexEntry[] = [];
      for (let index = 0; index < inspection.entries.length; index += 1) {
        if (!expiredEntries[index]) keptEntries.push(inspection.entries[index]);
      }
      let droppedPoints = 0;
      for (const index of droppedIndexes) droppedPoints += inspection.entries[index].pointCount;
      summary.droppedBlocks += droppedIndexes.length;
      summary.droppedPoints += droppedPoints;
      if (keptEntries.length === 0) summary.deletedSegments += 1;
      else summary.rewrittenSegments += 1;
      if (!options.expire) continue;

      store.closeDescriptorsUnder(dayDirectory);
      const segmentBytes = store.readSegmentSlice(inspection.segmentFilePath, 0, inspection.fileBytes);
      const originalHeaderBytes = segmentBytes.subarray(0, SEGMENT_HEADER_SIZE);
      const oldIdxSize = store.segmentFileBytes(inspection.indexFilePath) ?? 0;
      const oldTotalBytes = segmentBytes.length + oldIdxSize;

      if (keptEntries.length === 0) {
        store.closeDescriptorsUnder(dayDirectory);
        removeFileQuietly(inspection.segmentFilePath);
        removeFileQuietly(inspection.indexFilePath);
        summary.freedBytes += oldTotalBytes;
        dayChanged = true;
        continue;
      }

      const rebuilt = rebuildSegment(store, inspection.segmentFilePath, originalHeaderBytes, keptEntries, inspection.sealed);
      // Close every reader descriptor under the day directory before replacing files: Windows refuses
      // to rename over or unlink a file that still has an open handle.
      store.closeDescriptorsUnder(dayDirectory);
      const newTotalBytes =
        rebuilt.segmentBytes.length + (rebuilt.indexMirrorBytes === null ? 0 : rebuilt.indexMirrorBytes.length);
      writeBytesAtomic(inspection.segmentFilePath, rebuilt.segmentBytes);
      if (rebuilt.indexMirrorBytes !== null) {
        writeBytesAtomic(inspection.indexFilePath, rebuilt.indexMirrorBytes);
      } else {
        removeFileQuietly(inspection.indexFilePath);
      }
      summary.freedBytes += oldTotalBytes - newTotalBytes;
      dayChanged = true;
    }

    if (!options.expire || !dayChanged) continue;
    if (store.listSegmentSequences(database, day).length === 0) {
      summary.freedBytes += deleteDayDirectory(dayDirectory);
      summary.deletedDays.push(day);
    } else {
      changedDays.add(day);
    }
  }

  if (options.expire && (changedDays.size > 0 || summary.deletedDays.length > 0)) {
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

interface RebuiltSegment {
  segmentBytes: Uint8Array;
  /** `.idx` mirror bytes to write; null when the format version seals without a mirror (v2, or unsealed) */
  indexMirrorBytes: Uint8Array | null;
}

/**
 * Rebuild a segment from the kept index entries: copies each block's raw bytes in original order,
 * recomputes header flags (whole-block zlib / backfill), offsets, Footer CRC and the index region.
 */
function rebuildSegment(
  store: SegmentStore,
  segmentFilePath: string,
  originalHeaderBytes: Uint8Array,
  keptEntries: readonly SegmentBlockIndexEntry[],
  sealed: boolean,
): RebuiltSegment {
  const headerBytes = new Uint8Array(originalHeaderBytes);
  const segmentHeader = parseSegmentHeader(headerBytes, 0);
  const version = segmentHeader.version;
  const view = new DataView(headerBytes.buffer, headerBytes.byteOffset, headerBytes.byteLength);
  let flags = 0;
  const blocks: Uint8Array[] = [];
  const newEntries: SegmentBlockIndexEntry[] = [];
  let offset = SEGMENT_HEADER_SIZE;
  for (const entry of keptEntries) {
    const blockBytes = store.readSegmentSlice(segmentFilePath, entry.offset, entry.length);
    const blockHeader = tryParseBlockHeader(blockBytes, 0, blockBytes.length);
    if (blockHeader === null) {
      throw new RtdbError(ERROR_CODE.CorruptBlock, `Invalid block header during compaction: ${segmentFilePath}@${entry.offset}`);
    }
    if (blockHeader.valueCodecId === 4) flags |= SEGMENT_HEADER_FLAG.zlibBlock;
    if ((blockHeader.flags & BLOCK_FLAG.backfill) !== 0) flags |= SEGMENT_HEADER_FLAG.hasBackfillBlock;
    blocks.push(blockBytes);
    newEntries.push({
      metricName: blockHeader.metricName,
      offset,
      length: blockBytes.length,
      pointCount: entry.pointCount,
      timestampMin: entry.timestampMin,
      timestampMax: entry.timestampMax,
    });
    offset += blockBytes.length;
  }
  view.setUint16(0x0a, flags, true);

  if (!sealed) {
    return { segmentBytes: concatBytes([headerBytes, ...blocks]), indexMirrorBytes: null };
  }
  const footerStart = offset;
  const indexOffset = footerStart + SEGMENT_FOOTER_SIZE;
  const footerBytes = encodeSegmentFooter(headerBytes, indexOffset);
  const indexRegionBytes = encodeIndexRegion(newEntries, version);
  return {
    segmentBytes: concatBytes([headerBytes, ...blocks, footerBytes, indexRegionBytes]),
    // Format v2 deliberately omits the `.idx` mirror (dictionary index inside the segment only).
    indexMirrorBytes: version === 1 ? indexRegionBytes : null,
  };
}

function concatBytes(parts: readonly Uint8Array[]): Uint8Array {
  let total = 0;
  for (const part of parts) total += part.length;
  const out = new Uint8Array(total);
  let cursor = 0;
  for (const part of parts) {
    out.set(part, cursor);
    cursor += part.length;
  }
  return out;
}

function writeBytesAtomic(filePath: string, bytes: Uint8Array): void {
  const temporaryFilePath = `${filePath}.tmp`;
  try {
    const fileDescriptor = openSync(temporaryFilePath, 'w');
    try {
      let written = 0;
      while (written < bytes.length) {
        const chunk = writeSync(fileDescriptor, bytes, written, bytes.length - written, written);
        if (chunk <= 0) throw new Error('write made no progress');
        written += chunk;
      }
      fsyncSync(fileDescriptor);
    } finally {
      closeSync(fileDescriptor);
    }
    renameSync(temporaryFilePath, filePath);
  } catch (error) {
    try {
      unlinkSync(temporaryFilePath);
    } catch {
      // Ignore cleanup failures (the temporary file is ignored by scanners)
    }
    throw new RtdbError(ERROR_CODE.Io, `Failed to rewrite the segment file ${filePath}: ${(error as Error).message}`);
  }
}

function removeFileQuietly(filePath: string): void {
  try {
    unlinkSync(filePath);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== 'ENOENT') {
      throw new RtdbError(ERROR_CODE.Io, `Failed to delete the file ${filePath}: ${(error as Error).message}`);
    }
  }
}

