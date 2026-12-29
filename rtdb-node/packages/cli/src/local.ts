// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * `rtdbctl` offline operations against a local data root (aligned with "Detailed Design v2.2" §5)
 *
 * Why offline: the S8 HTTP surface has **no** `restore` / `size` / `repair` / `archive` routes (only `backup` is
 * exposed). These commands therefore open the local data root directly and reuse core primitives, which also keeps
 * them usable when no server is running:
 *   - `size`: `SegmentStore` path scope + `measureDirectory` (pure filesystem arithmetic, no locking)
 *   - `repair`: `DataRootLock` + `recoverDataRoot` (idempotent half-block truncation + `.idx` mirror rebuild)
 *   - `restore`: `RtdbEngine.open()` + `RtdbEngine.restore()` (that database's startup recovery is rerun)
 *   - `archive`: `DataRootLock` + `archiveDayDirectory` (whole day packed to `{dataDir}/archive/{db}/yyyyMMdd.tar.gz`)
 *   - `restore --archive`: `DataRootLock` + `extractTarGzipArchive` + `recoverDataRoot` (byte-exact day restoration)
 *   - `metadata rebuild`: `RtdbEngine.open()` + `RtdbEngine.rebuildMetricMetadata()` (day + database metadata)
 *
 * Constraint: every offline command needs exclusive access to the data root — the server holds the data root
 * lock while running, so these commands fail with `E_DB_LOCKED` in that case (an intentional safety gate).
 */

import { existsSync } from 'node:fs';
import { join, resolve } from 'node:path';

import { RtdbEngine } from '../../core/src/engine.ts';
import { ERROR_CODE, RtdbError } from '../../core/src/errors.ts';
import { formatDateFolderName } from '../../core/src/format.ts';
import { DataRootLock } from '../../core/src/lock.ts';
import { recoverDataRoot } from '../../core/src/recovery.ts';
import {
  ARCHIVE_DIRECTORY_NAME,
  ARCHIVE_FILE_EXTENSION,
  archiveDayDirectory,
  directoryExists,
  extractTarGzipArchive,
  listArchivedDays,
} from '../../core/src/retention.ts';
import {
  hasMetricAliasCycle,
  metricAliasesFilePath,
  normalizeAliases,
  readMetricAliases,
  writeMetricAliases,
} from '../../core/src/metric-alias.ts';
import type { MetricAliasRecord } from '../../core/src/metric-alias.ts';
import { compactDatabase } from '../../core/src/compaction.ts';
import type { CompactionOptions, CompactionSummary } from '../../core/src/compaction.ts';
import { reblockDatabase } from '../../core/src/reblock.ts';
import type { ReblockOptions, ReblockSummary } from '../../core/src/reblock.ts';
import { SegmentStore } from '../../core/src/segment-store.ts';

/* ---------- Public types ---------- */

/* Size-report types live in `core/size.ts` (shared with the server management API) */
export type { DatabaseSizeReport, DayFileEntry, DaySizeEntry } from '../../core/src/size.ts';

export interface RepairSummary {
  database: string;
  /** `null` = the whole database is reported; a date number = the report was filtered to that day */
  dateNumber: number | null;
  segmentCount: number;
  truncatedSegmentCount: number;
  truncatedBytes: number;
  rebuiltIndexCount: number;
  rebuiltSegmentIndexes: number[];
  replayedEntryCount: number;
  discardedWalTailBytes: number;
  /** Complete records salvaged from malformed WAL lines (`--recover-wal` only) */
  recoveredWalEntries: number;
  /** Bytes of malformed WAL lines dropped (`--recover-wal` only) */
  discardedCorruptWalBytes: number;
}

export interface RestoreSummary {
  database: string;
  /** Absolute directory the backup was read from */
  sourceDirectory: string;
  /** Absolute database directory that was replaced (or merged into) */
  targetDirectory: string;
  fileCount: number;
  totalBytes: number;
  /** `replace` = whole-database replacement; `merge` = a range backup merged into the existing database */
  mode: 'replace' | 'merge';
  /** Day directories written by a merge restore (`yyyyMMdd`, ascending; empty for a full restore) */
  days: number[];
}

/** One already-landed day archive of a database */
export interface ArchivedDaySummary {
  dateNumber: number;
  /** `yyyyMMdd` label */
  dayLabel: string;
  archiveFilePath: string;
  totalBytes: number;
}

/** Result of manually archiving one day directory */
export interface ArchiveDaySummary {
  database: string;
  dateNumber: number;
  dayLabel: string;
  archiveFilePath: string;
  /** Number of files packed */
  entryCount: number;
  totalBytes: number;
}

/** Result of restoring one archived day directory */
export interface RestoreDaySummary {
  database: string;
  dateNumber: number;
  dayLabel: string;
  /** Absolute archive file the day was extracted from */
  sourceArchiveFilePath: string;
  /** Absolute day directory that was replaced */
  targetDayDirectory: string;
  fileCount: number;
  totalBytes: number;
}

/* ---------- size ---------- */

/* Implemented in core so the server management API can reuse it without a `server -> cli` dependency */
export { measureDatabaseSize } from '../../core/src/size.ts';

/* ---------- repair ---------- */

/**
 * Run startup-style recovery on a database (rebuild the `.idx` mirror from the scanned block region, truncate
 * a trailing half block, and truncate a trailing partial WAL line)
 *
 * `dateNumber` only narrows the **reported** detail: recovery itself is database-scoped and idempotent, so a
 * filtered run repairs exactly the same bytes as an unfiltered one.
 */
export function repairDatabase(
  dataDir: string,
  database: string,
  dateNumber: number | null,
  recoverWal = false,
): RepairSummary {
  const store = new SegmentStore({ dataDir });
  const directory = store.databaseDirectoryPath(database);
  if (!directoryExists(directory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${directory}`);
  }

  const lock = new DataRootLock({ dataDir: store.dataDir });
  lock.acquire();
  try {
    const report = recoverDataRoot({ store, databases: [database], recoverWal });
    const databaseReport = report.databases[0];
    const segments =
      databaseReport === undefined
        ? []
        : dateNumber === null
          ? databaseReport.segments
          : databaseReport.segments.filter((segment) => segment.dateNumber === dateNumber);
    const walFiles =
      databaseReport === undefined
        ? []
        : dateNumber === null
          ? databaseReport.walFiles
          : databaseReport.walFiles.filter((walFile) => walFile.dateNumber === dateNumber);

    const rebuiltSegmentIndexes: number[] = [];
    let truncatedSegmentCount = 0;
    let truncatedBytes = 0;
    let rebuiltIndexCount = 0;
    for (const segment of segments) {
      if (segment.truncatedBytes > 0) truncatedSegmentCount += 1;
      truncatedBytes += segment.truncatedBytes;
      if (segment.indexRebuilt) {
        rebuiltIndexCount += 1;
        rebuiltSegmentIndexes.push(segment.dateNumber * 1000 + segment.sequence);
      }
    }

    let replayedEntryCount = 0;
    let discardedWalTailBytes = 0;
    let recoveredWalEntries = 0;
    let discardedCorruptWalBytes = 0;
    for (const walFile of walFiles) {
      replayedEntryCount += walFile.entryCount;
      discardedWalTailBytes += walFile.discardedTailBytes;
      recoveredWalEntries += walFile.recoveredEntryCount;
      discardedCorruptWalBytes += walFile.discardedCorruptBytes;
    }

    return {
      database,
      dateNumber,
      segmentCount: segments.length,
      truncatedSegmentCount,
      truncatedBytes,
      rebuiltIndexCount,
      rebuiltSegmentIndexes,
      replayedEntryCount,
      discardedWalTailBytes,
      recoveredWalEntries,
      discardedCorruptWalBytes,
    };
  } finally {
    store.close();
    lock.release();
  }
}

/* ---------- restore ---------- */

/**
 * Restore a database from `{backupDirectory}/{database}` into the local data root (whole-directory replacement)
 *
 * The engine is opened only for the duration of the restore: opening acquires the data root lock and reruns the
 * database's startup recovery, so restored data is immediately consistent.
 */
export async function restoreDatabase(
  dataDir: string,
  database: string,
  backupDirectory: string,
): Promise<RestoreSummary> {
  const engine = new RtdbEngine({ dataDir });
  await engine.open();
  try {
    const result = await engine.restore(backupDirectory, database);
    return {
      database: result.database,
      sourceDirectory: result.sourceDirectory,
      targetDirectory: engine.dataDir,
      fileCount: result.fileCount,
      totalBytes: result.totalBytes,
      mode: result.mode ?? 'replace',
      days: result.days ?? [],
    };
  } finally {
    await engine.close();
  }
}

/* ---------- metadata (offline) ---------- */

/** Result of rebuilding of the derived metric metadata (day `.metrics` + database `metrics.json`) */
export interface MetricMetadataRebuildSummary {
  database: string;
  startDay: number | null;
  endDay: number | null;
  rebuiltDays: number[];
  metricCount: number;
}

/**
 * Rebuild the derived metric metadata of a database offline (day sidecars + `metrics.json`), optionally
 * limited to an inclusive day range. Opens the engine for the duration, which acquires the data root
 * lock and reruns the database's startup recovery.
 */
export async function rebuildDatabaseMetricMetadata(
  dataDir: string,
  database: string,
  startDay: number | null,
  endDay: number | null,
): Promise<MetricMetadataRebuildSummary> {
  const databaseDirectory = join(resolve(dataDir), database);
  if (!directoryExists(databaseDirectory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${databaseDirectory}`);
  }
  const engine = new RtdbEngine({ dataDir });
  await engine.open();
  try {
    const result = await engine.rebuildMetricMetadata(database, {
      ...(startDay === null ? {} : { startDay }),
      ...(endDay === null ? {} : { endDay }),
    });
    return {
      database: result.database,
      startDay: result.startDay,
      endDay: result.endDay,
      rebuiltDays: result.rebuiltDays,
      metricCount: result.metricCount,
    };
  } finally {
    await engine.close();
  }
}

/* ---------- archive (offline) ---------- */

/** Archive root of a data root (`{dataDir}/archive`, the same default landing point as the engine) */
export function archiveDirectoryPath(dataDir: string): string {
  return join(resolve(dataDir), ARCHIVE_DIRECTORY_NAME);
}

/** List a database's already-landed day archives (ascending by date; reading the directory needs no data root lock) */
export function listDatabaseArchives(dataDir: string, database: string): ArchivedDaySummary[] {
  return listArchivedDays(archiveDirectoryPath(dataDir), database).map((entry) => ({
    dateNumber: entry.dateNumber,
    dayLabel: formatDateFolderName(entry.dateNumber),
    archiveFilePath: entry.archiveFilePath,
    totalBytes: entry.totalBytes,
  }));
}

/**
 * Manually archive one day directory to `{dataDir}/archive/{database}/yyyyMMdd.tar.gz`
 *
 * Takes the data root lock: the day being archived may still hold the database's active segment, and packing it
 * while writes are in flight would tear the archive.
 */
export function archiveDatabaseDay(dataDir: string, database: string, dateNumber: number): ArchiveDaySummary {
  const store = new SegmentStore({ dataDir });
  const databaseDirectory = store.databaseDirectoryPath(database);
  if (!directoryExists(databaseDirectory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${databaseDirectory}`);
  }
  const dayDirectory = store.dayDirectoryPath(database, dateNumber);
  if (!directoryExists(dayDirectory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Day directory does not exist: ${dayDirectory}`);
  }

  const lock = new DataRootLock({ dataDir: store.dataDir });
  lock.acquire();
  try {
    const result = archiveDayDirectory({
      database,
      dateNumber,
      sourceDayDirectory: dayDirectory,
      archiveDirectory: archiveDirectoryPath(store.dataDir),
    });
    return {
      database,
      dateNumber,
      dayLabel: formatDateFolderName(dateNumber),
      archiveFilePath: result.archiveFilePath,
      entryCount: result.entryCount,
      totalBytes: result.totalBytes,
    };
  } finally {
    store.close();
    lock.release();
  }
}

/**
 * Restore one archived day directory back into the data root (whole-day replacement)
 *
 * Byte-exact extraction followed by that database's recovery pass, so the restored day directory is immediately
 * consistent (a half block left by an interrupted extraction is truncated and a missing `.idx` is rebuilt).
 */
export function restoreDatabaseDayFromArchive(
  dataDir: string,
  database: string,
  dateNumber: number,
): RestoreDaySummary {
  const store = new SegmentStore({ dataDir });
  const databaseDirectory = store.databaseDirectoryPath(database);
  if (!directoryExists(databaseDirectory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${databaseDirectory}`);
  }
  const dayLabel = formatDateFolderName(dateNumber);
  const archiveFilePath = join(
    archiveDirectoryPath(store.dataDir),
    database,
    `${dayLabel}${ARCHIVE_FILE_EXTENSION}`,
  );
  if (!existsSync(archiveFilePath)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Day archive does not exist: ${archiveFilePath}`);
  }

  const lock = new DataRootLock({ dataDir: store.dataDir });
  lock.acquire();
  try {
    const targetDayDirectory = store.dayDirectoryPath(database, dateNumber);
    const extracted = extractTarGzipArchive({ archiveFilePath, targetDayDirectory });
    recoverDataRoot({ store, databases: [database] });
    return {
      database,
      dateNumber,
      dayLabel,
      sourceArchiveFilePath: archiveFilePath,
      targetDayDirectory,
      fileCount: extracted.fileCount,
      totalBytes: extracted.totalBytes,
    };
  } finally {
    store.close();
    lock.release();
  }
}

/* ---------- compaction (offline, fine-grained retention) ---------- */

export type { CompactionOptions, CompactionSummary } from '../../core/src/compaction.ts';

/** Rewrite day segments dropping expired metric blocks (offline, data root lock acquired in core) */
export function compactDatabaseOffline(
  dataDir: string,
  database: string,
  options: CompactionOptions,
): CompactionSummary {
  return compactDatabase(dataDir, database, options);
}

/* ---------- reblock (offline, day re-encoding) ---------- */

/** Reblock one database offline under the data root lock (same summary shape on Node and Go) */
export function reblockDatabaseOffline(
  dataDir: string,
  database: string,
  options: ReblockOptions,
): ReblockSummary {
  return reblockDatabase(dataDir, database, options);
}

/* ---------- aliases (offline) ---------- */
/** Alias listing text; `aliases` is sorted by UTF-8 bytes (empty object when the file is absent) */
export interface MetricAliasSummary {
  database: string;
  aliases: Record<string, string>;
}

function requireAliasDatabaseDirectory(dataDir: string, database: string): string {
  const directory = join(resolve(dataDir), database);
  if (!directoryExists(directory)) {
    throw new RtdbError(ERROR_CODE.DatabaseNotFound, `Database does not exist: ${directory}`);
  }
  return directory;
}

function readAliasesOrThrow(directory: string, database: string): MetricAliasRecord {
  const record = readMetricAliases(directory, database);
  if (record !== null) return record;
  if (existsSync(metricAliasesFilePath(directory))) {
    throw new RtdbError(ERROR_CODE.Io, `Metric alias file is invalid: ${metricAliasesFilePath(directory)}`);
  }
  return { version: 1, database, aliases: {} };
}

function validateAliasName(name: string, field: string): void {
  if (name.length === 0 || Buffer.byteLength(name, 'utf8') > 512) {
    throw new RtdbError(ERROR_CODE.BadMetricName, `Invalid ${field} metric name: ${name}`);
  }
}

/** List a database's metric aliases (read-only, no data root lock needed) */
export function listMetricAliases(dataDir: string, database: string): MetricAliasSummary {
  const directory = requireAliasDatabaseDirectory(dataDir, database);
  const record = readAliasesOrThrow(directory, database);
  return { database, aliases: record.aliases };
}

/** Set one alias `old -> target` offline under the data root lock (rejects self mappings and cycles) */
export function setMetricAlias(
  dataDir: string,
  database: string,
  oldName: string,
  targetName: string,
): MetricAliasSummary {
  validateAliasName(oldName, 'source');
  validateAliasName(targetName, 'target');
  if (oldName === targetName) {
    throw new RtdbError(ERROR_CODE.InvalidPoint, 'Alias source and target must differ');
  }
  const directory = requireAliasDatabaseDirectory(dataDir, database);
  const lock = new DataRootLock({ dataDir: resolve(dataDir) });
  lock.acquire();
  try {
    const record = readAliasesOrThrow(directory, database);
    const aliases: Record<string, string> = { ...record.aliases, [oldName]: targetName };
    if (hasMetricAliasCycle(aliases)) {
      throw new RtdbError(ERROR_CODE.InvalidPoint, `Alias ${oldName} -> ${targetName} would create a cycle`);
    }
    const next: MetricAliasRecord = { version: 1, database, aliases: normalizeAliases(aliases) };
    if (!writeMetricAliases(directory, next)) {
      throw new RtdbError(ERROR_CODE.Io, `Failed to write the metric alias file: ${metricAliasesFilePath(directory)}`);
    }
    return { database, aliases: next.aliases };
  } finally {
    lock.release();
  }
}

/** Remove one alias offline under the data root lock; returns `removed=false` when it was not mapped */
export function removeMetricAlias(
  dataDir: string,
  database: string,
  oldName: string,
): MetricAliasSummary & { removed: boolean } {
  validateAliasName(oldName, 'source');
  const directory = requireAliasDatabaseDirectory(dataDir, database);
  const lock = new DataRootLock({ dataDir: resolve(dataDir) });
  lock.acquire();
  try {
    const record = readAliasesOrThrow(directory, database);
    const removed = record.aliases[oldName] !== undefined;
    if (removed) {
      const aliases: Record<string, string> = { ...record.aliases };
      delete aliases[oldName];
      const next: MetricAliasRecord = { version: 1, database, aliases: normalizeAliases(aliases) };
      if (!writeMetricAliases(directory, next)) {
        throw new RtdbError(ERROR_CODE.Io, `Failed to write the metric alias file: ${metricAliasesFilePath(directory)}`);
      }
      return { database, aliases: next.aliases, removed };
    }
    return { database, aliases: record.aliases, removed };
  } finally {
    lock.release();
  }
}

/* ---------- retention (read-only) ---------- */

/** Read the database-level retention override from `{dataDir}/{database}/retention.json`; `null` when absent */
export { readDatabaseRetentionDays as readRetentionDays } from '../../core/src/size.ts';
