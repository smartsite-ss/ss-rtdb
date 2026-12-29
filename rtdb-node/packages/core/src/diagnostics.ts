// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Read-only storage diagnostics: walk day directories / segment files and summarize block-level
 * layout (points per block, block-header and index overhead, codec/value-type mix, block flags).
 *
 * Used by `rtdbctl diagnose` to answer "where do the bytes go" before tuning block size or
 * enabling format-level optimizations. It never opens the engine, acquires no lock, and writes
 * nothing; files that cannot be parsed are counted as corrupt and skipped.
 */

import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { join, resolve } from 'node:path';

import {
  BLOCK_FLAG,
  BLOCK_HEADER_FIXED_SIZE,
  SEGMENT_FOOTER_SIZE,
  SEGMENT_HEADER_SIZE,
  footerCrc32,
  parseDateFolderName,
  parseSegmentHeader,
  tryParseBlockHeader,
} from './format.ts';

/* ---------- Public types ---------- */

export interface DiagnosticsTotals {
  segments: number;
  sealedSegments: number;
  unsealedSegments: number;
  corruptSegments: number;
  blocks: number;
  points: number;
  avgPointsPerBlock: number;
  segmentBytes: number;
  blockBytes: number;
  blockHeaderBytes: number;
  indexRegionBytes: number;
  indexMirrorBytes: number;
  trailingBytes: number;
  blockHeaderRatio: number;
  indexRegionRatio: number;
  indexMirrorRatio: number;
  qualityBlocks: number;
  receivedTimeBlocks: number;
  backfillBlocks: number;
  timestampCodecs: Record<string, number>;
  valueCodecs: Record<string, number>;
  valueTypes: Record<string, number>;
}

export interface DayDiagnostics extends DiagnosticsTotals {
  /** yyyyMMdd */
  day: number;
  segmentFiles: string[];
}

export interface DatabaseDiagnostics {
  database: string;
  days: DayDiagnostics[];
  totals: DiagnosticsTotals;
}

export interface DiagnosticsReport {
  dataDir: string;
  databases: DatabaseDiagnostics[];
  totals: DiagnosticsTotals;
}

/* ---------- Helpers ---------- */

function emptyTotals(): DiagnosticsTotals {
  return {
    segments: 0,
    sealedSegments: 0,
    unsealedSegments: 0,
    corruptSegments: 0,
    blocks: 0,
    points: 0,
    avgPointsPerBlock: 0,
    segmentBytes: 0,
    blockBytes: 0,
    blockHeaderBytes: 0,
    indexRegionBytes: 0,
    indexMirrorBytes: 0,
    trailingBytes: 0,
    blockHeaderRatio: 0,
    indexRegionRatio: 0,
    indexMirrorRatio: 0,
    qualityBlocks: 0,
    receivedTimeBlocks: 0,
    backfillBlocks: 0,
    timestampCodecs: {},
    valueCodecs: {},
    valueTypes: {},
  };
}

function addInto(target: DiagnosticsTotals, source: DiagnosticsTotals): void {
  target.segments += source.segments;
  target.sealedSegments += source.sealedSegments;
  target.unsealedSegments += source.unsealedSegments;
  target.corruptSegments += source.corruptSegments;
  target.blocks += source.blocks;
  target.points += source.points;
  target.segmentBytes += source.segmentBytes;
  target.blockBytes += source.blockBytes;
  target.blockHeaderBytes += source.blockHeaderBytes;
  target.indexRegionBytes += source.indexRegionBytes;
  target.indexMirrorBytes += source.indexMirrorBytes;
  target.trailingBytes += source.trailingBytes;
  target.qualityBlocks += source.qualityBlocks;
  target.receivedTimeBlocks += source.receivedTimeBlocks;
  target.backfillBlocks += source.backfillBlocks;
  for (const [key, count] of Object.entries(source.timestampCodecs)) {
    target.timestampCodecs[key] = (target.timestampCodecs[key] ?? 0) + count;
  }
  for (const [key, count] of Object.entries(source.valueCodecs)) {
    target.valueCodecs[key] = (target.valueCodecs[key] ?? 0) + count;
  }
  for (const [key, count] of Object.entries(source.valueTypes)) {
    target.valueTypes[key] = (target.valueTypes[key] ?? 0) + count;
  }
}

function round6(value: number): number {
  return Math.round(value * 1_000_000) / 1_000_000;
}

function finalizeTotals(target: DiagnosticsTotals): void {
  target.avgPointsPerBlock = target.blocks === 0 ? 0 : Math.round((target.points / target.blocks) * 100) / 100;
  target.blockHeaderRatio = target.segmentBytes === 0 ? 0 : round6(target.blockHeaderBytes / target.segmentBytes);
  target.indexRegionRatio = target.segmentBytes === 0 ? 0 : round6(target.indexRegionBytes / target.segmentBytes);
  target.indexMirrorRatio = target.segmentBytes === 0 ? 0 : round6(target.indexMirrorBytes / target.segmentBytes);
  target.timestampCodecs = sortRecord(target.timestampCodecs);
  target.valueCodecs = sortRecord(target.valueCodecs);
  target.valueTypes = sortRecord(target.valueTypes);
}

function sortRecord(input: Record<string, number>): Record<string, number> {
  const output: Record<string, number> = {};
  for (const key of Object.keys(input).sort()) output[key] = input[key];
  return output;
}

function increment(record: Record<string, number>, key: string): void {
  record[key] = (record[key] ?? 0) + 1;
}

/* ---------- Segment / day / database scan ---------- */

function scanSegment(
  segmentPath: string,
  indexPath: string,
  totals: DiagnosticsTotals,
): void {
  let bytes: Buffer;
  try {
    bytes = readFileSync(segmentPath);
  } catch {
    totals.corruptSegments += 1;
    return;
  }
  const segmentBytes = bytes.length;
  totals.segmentBytes += segmentBytes;
  if (existsSync(indexPath)) {
    try {
      totals.indexMirrorBytes += statSync(indexPath).size;
    } catch {
      // An unreadable mirror only affects the ratio; the segment scan still proceeds.
    }
  }
  if (segmentBytes < SEGMENT_HEADER_SIZE) {
    totals.corruptSegments += 1;
    return;
  }
  const view = new Uint8Array(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  let header;
  try {
    header = parseSegmentHeader(view);
  } catch {
    totals.corruptSegments += 1;
    return;
  }
  void header;

  let sealed = false;
  let blockRegionEnd = segmentBytes;
  let indexRegionBytes = 0;
  const headerBytes = view.subarray(0, SEGMENT_HEADER_SIZE);
  const footerView = new DataView(view.buffer, view.byteOffset, view.byteLength);
  const footerMatchesAt = (offset: number): boolean => {
    if (offset < SEGMENT_HEADER_SIZE || offset + SEGMENT_FOOTER_SIZE > segmentBytes) return false;
    const indexOffset = Number(footerView.getBigUint64(offset, true));
    if (indexOffset !== offset + SEGMENT_FOOTER_SIZE) return false;
    return footerCrc32(headerBytes, indexOffset) === footerView.getUint32(offset + 8, true);
  };
  totals.segments += 1;

  let cursor = SEGMENT_HEADER_SIZE;
  while (cursor < blockRegionEnd) {
    if (footerMatchesAt(cursor)) {
      sealed = true;
      blockRegionEnd = cursor;
      indexRegionBytes = Math.max(0, segmentBytes - cursor - SEGMENT_FOOTER_SIZE);
      break;
    }
    if (cursor + BLOCK_HEADER_FIXED_SIZE > blockRegionEnd) break;
    const block = tryParseBlockHeader(view, cursor, blockRegionEnd);
    if (block === null) break;
    totals.blocks += 1;
    totals.points += block.pointCount;
    totals.blockBytes += block.totalLength;
    totals.blockHeaderBytes += BLOCK_HEADER_FIXED_SIZE + block.metricLength;
    if ((block.flags & BLOCK_FLAG.qualityPresent) !== 0) totals.qualityBlocks += 1;
    if ((block.flags & BLOCK_FLAG.receivedTime) !== 0) totals.receivedTimeBlocks += 1;
    if ((block.flags & BLOCK_FLAG.backfill) !== 0) totals.backfillBlocks += 1;
    increment(totals.timestampCodecs, String(block.timestampCodecId));
    increment(totals.valueCodecs, String(block.valueCodecId));
    increment(totals.valueTypes, String(block.valueType));
    cursor += block.totalLength;
  }
  if (sealed) totals.sealedSegments += 1;
  else totals.unsealedSegments += 1;
  totals.indexRegionBytes += indexRegionBytes;
  totals.trailingBytes += Math.max(0, blockRegionEnd - cursor);
}

function scanDayDirectory(
  dayDirectory: string,
  day: number,
): DayDiagnostics {
  const totals = emptyTotals();
  const segmentFiles: string[] = [];
  let entries: string[];
  try {
    entries = readdirSync(dayDirectory);
  } catch {
    entries = [];
  }
  for (const name of entries.sort()) {
    if (!name.endsWith('.seg')) continue;
    const segmentPath = join(dayDirectory, name);
    const indexPath = join(dayDirectory, `${name.slice(0, -4)}.idx`);
    segmentFiles.push(name);
    scanSegment(segmentPath, indexPath, totals);
  }
  finalizeTotals(totals);
  return { day, segmentFiles, ...totals };
}

/**
 * Diagnose one database (or all databases when `database` is omitted) under a local data root.
 * Read-only; the data root does not need to be unlocked (only `.seg` / `.idx` files are read).
 */
export function diagnoseDataRoot(dataDir: string, database?: string): DiagnosticsReport {
  const resolvedRoot = resolve(dataDir);
  const report: DiagnosticsReport = {
    dataDir: resolvedRoot,
    databases: [],
    totals: emptyTotals(),
  };
  let databaseNames: string[];
  try {
    databaseNames = readdirSync(resolvedRoot).filter((name) => {
      if (database !== undefined && name !== database) return false;
      try {
        return statSync(join(resolvedRoot, name)).isDirectory();
      } catch {
        return false;
      }
    });
  } catch {
    databaseNames = [];
  }
  databaseNames.sort();
  for (const name of databaseNames) {
    const databaseDirectory = join(resolvedRoot, name);
    const dayTotals = emptyTotals();
    const days: DayDiagnostics[] = [];
    let dayEntries: string[];
    try {
      dayEntries = readdirSync(databaseDirectory);
    } catch {
      dayEntries = [];
    }
    const parsedDays = dayEntries
      .map((entry) => ({ entry, day: parseDateFolderName(entry) }))
      .filter((item): item is { entry: string; day: number } => item.day !== null)
      .sort((left, right) => left.day - right.day);
    for (const { entry, day } of parsedDays) {
      const diagnostics = scanDayDirectory(join(databaseDirectory, entry), day);
      days.push(diagnostics);
      const dayCopy = emptyTotals();
      addInto(dayCopy, diagnostics);
      addInto(dayTotals, dayCopy);
    }
    finalizeTotals(dayTotals);
    addInto(report.totals, dayTotals);
    report.databases.push({ database: name, days, totals: dayTotals });
  }
  finalizeTotals(report.totals);
  return report;
}
