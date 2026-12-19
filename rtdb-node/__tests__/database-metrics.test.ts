// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Database-level metric metadata tests (`{database}/metrics.json`): canonical encoding and
 * fingerprint, strict validation, cascade updates on day sidecar changes/deletions, the engine
 * `metricCount` fast path and runtime overlay, range/full `rebuildMetricMetadata`, retention/restore
 * refreshes, and the offline `rtdbctl metadata rebuild` command.
 */

import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  truncateSync,
  utimesSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { runCli } from '../packages/cli/src/index.ts';
import type { CliIo } from '../packages/cli/src/index.ts';
import {
  DATABASE_METRICS_MAX_BYTES,
  DATABASE_METRICS_VERSION,
  buildDatabaseMetricsRecord,
  computeDatabaseMetricsFingerprint,
  encodeDatabaseMetricInfo,
  encodeDatabaseMetricsFile,
  readValidDatabaseMetricsFile,
  refreshDatabaseMetrics,
  validateDatabaseMetricsRecord,
} from '../packages/core/src/database-metrics.ts';
import type { DatabaseMetricsFileRecord } from '../packages/core/src/database-metrics.ts';
import { compareUtf8Bytes } from '../packages/core/src/day-metrics.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import { ERROR_CODE } from '../packages/core/src/errors.ts';
import {
  DATABASE_METRICS_FILE_NAME,
  dateNumberFromTimestamp,
  formatDateFolderName,
  formatDayMetricsFileName,
} from '../packages/core/src/format.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { WriteAheadLog } from '../packages/core/src/wal.ts';
import type { EngineOptions, WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-database-metrics-'));
const DAY_A = new Date(2020, 0, 10, 10, 0, 0).getTime();
const DAY_B = new Date(2020, 0, 11, 10, 0, 0).getTime();
const DAY_C = new Date(2020, 0, 12, 10, 0, 0).getTime();
const DAY_A_NUMBER = dateNumberFromTimestamp(DAY_A);
const DAY_B_NUMBER = dateNumberFromTimestamp(DAY_B);
const DAY_C_NUMBER = dateNumberFromTimestamp(DAY_C);
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function createDataDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

async function openEngine(dataDir: string, options: Omit<EngineOptions, 'dataDir'> = {}): Promise<RtdbEngine> {
  const engine = new RtdbEngine({ dataDir, ...options });
  await engine.open();
  return engine;
}

function point(metricName: string, timestamp: number, value = 1): WritePoint {
  return { metricName, timestamp, value };
}

/** Write points into a closed database (engine close flushes and seals everything) */
async function writeClosed(dataDir: string, database: string, points: WritePoint[]): Promise<void> {
  const engine = await openEngine(dataDir);
  try {
    await engine.writeBatch(database, points);
  } finally {
    await engine.close();
  }
}

function dayDirectoryOf(dataDir: string, database: string, dateNumber: number): string {
  return join(dataDir, database, formatDateFolderName(dateNumber));
}

function daySidecarPath(dataDir: string, database: string, dateNumber: number): string {
  return join(dayDirectoryOf(dataDir, database, dateNumber), formatDayMetricsFileName(dateNumber));
}

function metadataFilePath(dataDir: string, database: string): string {
  return join(dataDir, database, DATABASE_METRICS_FILE_NAME);
}

function readMetadata(dataDir: string, database: string): DatabaseMetricsFileRecord | null {
  return readValidDatabaseMetricsFile(join(dataDir, database), database);
}

function refreshDirect(
  dataDir: string,
  database: string,
  options: { excludedDays?: number[]; forcedDays?: number[]; persist?: boolean } = {},
) {
  const store = new SegmentStore({ dataDir });
  try {
    const reader = new SegmentReader({ store });
    return refreshDatabaseMetrics({
      store,
      reader,
      database,
      excludedDays: new Set(options.excludedDays ?? []),
      ...(options.forcedDays === undefined ? {} : { forcedDays: new Set(options.forcedDays) }),
      persist: options.persist ?? true,
    });
  } finally {
    store.close();
  }
}

function readSidecarFile(dataDir: string, database: string, dateNumber: number): {
  version: number;
  day: number;
  fingerprint: string;
  metrics: string[];
} {
  return JSON.parse(readFileSync(daySidecarPath(dataDir, database, dateNumber), 'utf8')) as {
    version: number;
    day: number;
    fingerprint: string;
    metrics: string[];
  };
}

/** Overwrite a day sidecar's metric list while keeping version/day/fingerprint valid */
function tamperSidecarMetrics(
  dataDir: string,
  database: string,
  dateNumber: number,
  metrics: string[],
): void {
  const current = readSidecarFile(dataDir, database, dateNumber);
  writeFileSync(
    daySidecarPath(dataDir, database, dateNumber),
    encodeDatabaseSidecarLike({
      version: current.version,
      day: current.day,
      fingerprint: current.fingerprint,
      metrics,
    }),
    'utf8',
  );
}

/** Same compact layout as the day sidecar (`version`, `day`, `fingerprint`, `metrics`) */
function encodeDatabaseSidecarLike(record: {
  version: number;
  day: number;
  fingerprint: string;
  metrics: string[];
}): string {
  return JSON.stringify({
    version: record.version,
    day: record.day,
    fingerprint: record.fingerprint,
    metrics: record.metrics,
  });
}

interface CapturedIo {
  lines: string[];
  errors: string[];
  io: CliIo;
}

function createIo(): CapturedIo {
  const lines: string[] = [];
  const errors: string[] = [];
  return {
    lines,
    errors,
    io: {
      stdout: (line: string): void => {
        lines.push(line);
      },
      stderr: (line: string): void => {
        errors.push(line);
      },
    },
  };
}

/* ---------- Format, fingerprint and validation ---------- */

describe('database metrics: file format, fingerprint and validation', () => {
  it('builds the canonical record with sorted days, UTF-8 sorted union and the documented fingerprint', () => {
    const fingerprintEarly = 'b'.repeat(64);
    const fingerprintLate = 'a'.repeat(64);
    const record = buildDatabaseMetricsRecord('db', [
      { day: 20261205, fingerprint: fingerprintLate, metrics: ['😀', '\uE000', 'alpha', '中文.指标'] },
      { day: 20261204, fingerprint: fingerprintEarly, metrics: ['alpha', 'quote"back\\slash', 'a<b&c'] },
    ]);

    assert.equal(record.version, DATABASE_METRICS_VERSION);
    assert.equal(record.version, 2);
    assert.equal(record.database, 'db');
    assert.deepEqual(record.days, [
      { day: 20261204, fingerprint: fingerprintEarly },
      { day: 20261205, fingerprint: fingerprintLate },
    ]);
    const expectedMetrics = ['a<b&c', 'alpha', 'quote"back\\slash', '中文.指标', '\uE000', '😀'];
    assert.deepEqual(record.metrics, expectedMetrics);
    for (let index = 1; index < record.metrics.length; index += 1) {
      assert.ok(compareUtf8Bytes(record.metrics[index - 1], record.metrics[index]) < 0);
    }

    const expectedFingerprint = createHash('sha256')
      .update(`20261204\0${fingerprintEarly}\n20261205\0${fingerprintLate}\n`, 'utf8')
      .update(encodeDatabaseMetricInfo(record.metricInfo), 'utf8')
      .digest('hex');
    assert.equal(computeDatabaseMetricsFingerprint(record.days, record.metricInfo), expectedFingerprint);
    assert.equal(record.fingerprint, expectedFingerprint);

    const encoded = encodeDatabaseMetricsFile(record);
    assert.equal(
      encoded,
      JSON.stringify({
        version: DATABASE_METRICS_VERSION,
        database: 'db',
        days: [
          { day: 20261204, fingerprint: fingerprintEarly },
          { day: 20261205, fingerprint: fingerprintLate },
        ],
        metrics: expectedMetrics,
        metricInfo: record.metricInfo,
        fingerprint: expectedFingerprint,
      }),
    );
    assert.ok(encoded.startsWith(`{"version":${DATABASE_METRICS_VERSION},"database":"db","days":[{"day":20261204,"fingerprint":"`));
    assert.ok(!encoded.includes('\n'));

    const parsed: unknown = JSON.parse(encoded);
    assert.deepEqual(validateDatabaseMetricsRecord(parsed, 'db'), record);
    // Unknown top-level fields are ignored per the compatibility rules.
    assert.deepEqual(validateDatabaseMetricsRecord({ ...(parsed as object), future: true }, 'db'), record);
  });

  it('rejects malformed records: structure, version, database, day order, metrics order and fingerprint', () => {
    const base = buildDatabaseMetricsRecord('db', [
      { day: 20261204, fingerprint: 'b'.repeat(64), metrics: ['m.a'] },
      { day: 20261205, fingerprint: 'a'.repeat(64), metrics: ['m.b'] },
    ]);
    const baseParsed = JSON.parse(encodeDatabaseMetricsFile(base)) as Record<string, unknown>;
    assert.notEqual(validateDatabaseMetricsRecord(baseParsed, 'db'), null);

    const clone = (): Record<string, unknown> => structuredClone(baseParsed);
    const cases: Array<[string, unknown]> = [
      ['null', null],
      ['array', []],
      ['string', 'metrics'],
      ['number', 42],
      ['missing version', (() => { const item = clone(); delete item.version; return item; })()],
      ['unsupported version', (() => { const item = clone(); item.version = DATABASE_METRICS_VERSION + 1; return item; })()],
      ['string version', (() => { const item = clone(); item.version = String(DATABASE_METRICS_VERSION); return item; })()],
      ['database mismatch', (() => { const item = clone(); item.database = 'other'; return item; })()],
      ['non-string database', (() => { const item = clone(); item.database = 7; return item; })()],
      ['missing days', (() => { const item = clone(); delete item.days; return item; })()],
      ['days not array', (() => { const item = clone(); item.days = {}; return item; })()],
      ['days unsorted', (() => {
        const item = clone();
        item.days = [...(item.days as unknown[])].reverse();
        return item;
      })()],
      ['duplicate day', (() => {
        const item = clone();
        const days = item.days as Array<{ day: number; fingerprint: string }>;
        item.days = [days[0], { ...days[0] }];
        return item;
      })()],
      ['day not integer', (() => {
        const item = clone();
        (item.days as Array<Record<string, unknown>>)[0].day = 20261204.5;
        return item;
      })()],
      ['day as string', (() => {
        const item = clone();
        (item.days as Array<Record<string, unknown>>)[0].day = '20261204';
        return item;
      })()],
      ['invalid calendar day', (() => {
        const item = clone();
        (item.days as Array<Record<string, unknown>>)[0].day = 20260230;
        return item;
      })()],
      ['entry fingerprint uppercase', (() => {
        const item = clone();
        (item.days as Array<Record<string, unknown>>)[0].fingerprint = 'B'.repeat(64);
        return item;
      })()],
      ['entry fingerprint short', (() => {
        const item = clone();
        (item.days as Array<Record<string, unknown>>)[0].fingerprint = 'b'.repeat(63);
        return item;
      })()],
      ['missing metrics', (() => { const item = clone(); delete item.metrics; return item; })()],
      ['metrics not array', (() => { const item = clone(); item.metrics = 'm.a'; return item; })()],
      ['non-string metric', (() => { const item = clone(); item.metrics = ['m.a', 7]; return item; })()],
      ['metrics descending', (() => { const item = clone(); item.metrics = ['m.b', 'm.a']; return item; })()],
      ['metrics duplicate', (() => { const item = clone(); item.metrics = ['m.a', 'm.a']; return item; })()],
      ['metrics in UTF-16 order instead of UTF-8', (() => {
        const item = clone();
        item.metrics = ['😀', '\uE000'];
        return item;
      })()],
      ['fingerprint uppercase', (() => { const item = clone(); item.fingerprint = 'A'.repeat(64); return item; })()],
      ['fingerprint mismatch', (() => { const item = clone(); item.fingerprint = 'f'.repeat(64); return item; })()],
      ['missing fingerprint', (() => { const item = clone(); delete item.fingerprint; return item; })()],
    ];
    for (const [label, value] of cases) {
      assert.equal(validateDatabaseMetricsRecord(value, 'db'), null, label);
    }
  });

  it('reads valid files and ignores missing, corrupt, oversized or mismatched files', () => {
    const dataDir = createDataDir();
    const databaseDirectory = join(dataDir, 'db');
    mkdirSync(databaseDirectory, { recursive: true });
    const record = buildDatabaseMetricsRecord('db', [
      { day: 20261204, fingerprint: 'b'.repeat(64), metrics: ['m.a', 'm.b'] },
    ]);
    const filePath = join(databaseDirectory, DATABASE_METRICS_FILE_NAME);

    assert.equal(readValidDatabaseMetricsFile(databaseDirectory, 'db'), null, 'missing');
    writeFileSync(filePath, encodeDatabaseMetricsFile(record), 'utf8');
    assert.deepEqual(readValidDatabaseMetricsFile(databaseDirectory, 'db'), record);
    assert.equal(readValidDatabaseMetricsFile(databaseDirectory, 'other'), null, 'database mismatch');
    writeFileSync(filePath, '{not-json', 'utf8');
    assert.equal(readValidDatabaseMetricsFile(databaseDirectory, 'db'), null, 'corrupt');
    writeFileSync(filePath, encodeDatabaseMetricsFile(record), 'utf8');
    truncateSync(filePath, DATABASE_METRICS_MAX_BYTES + 1);
    assert.equal(readValidDatabaseMetricsFile(databaseDirectory, 'db'), null, 'oversized');
  });
});

/* ---------- Store-level refresh / cascade ---------- */

describe('database metrics: refresh, cascade and idempotency', () => {
  it('aggregates day sidecars into metrics.json, is idempotent and honours excluded and forced days', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [
      point('m.a', DAY_A),
      point('m.b', DAY_A + 1000),
      point('m.b', DAY_B),
      point('m.c', DAY_B + 1000),
    ]);

    const first = refreshDirect(dataDir, 'db');
    assert.deepEqual(first.rebuiltDays, [DAY_A_NUMBER, DAY_B_NUMBER]);
    assert.equal(first.persisted, true);
    assert.deepEqual(first.record.days.map((entry) => entry.day), [DAY_A_NUMBER, DAY_B_NUMBER]);
    assert.deepEqual(first.record.metrics, ['m.a', 'm.b', 'm.c']);
    assert.equal(first.record.fingerprint, computeDatabaseMetricsFingerprint(first.record.days, first.record.metricInfo));
    const filePath = metadataFilePath(dataDir, 'db');
    assert.equal(readFileSync(filePath, 'utf8'), encodeDatabaseMetricsFile(first.record));
    assert.deepEqual(readMetadata(dataDir, 'db'), first.record);
    assert.ok(existsSync(daySidecarPath(dataDir, 'db', DAY_A_NUMBER)));
    assert.ok(existsSync(daySidecarPath(dataDir, 'db', DAY_B_NUMBER)));

    // Idempotent: nothing is rebuilt and the file is left untouched.
    const mtimeBefore = statSync(filePath).mtimeMs;
    const second = refreshDirect(dataDir, 'db');
    assert.deepEqual(second.rebuiltDays, []);
    assert.equal(second.persisted, true);
    assert.equal(encodeDatabaseMetricsFile(second.record), encodeDatabaseMetricsFile(first.record));
    assert.equal(statSync(filePath).mtimeMs, mtimeBefore);

    // Excluded day is omitted from the record but its sidecar stays untouched.
    const excluded = refreshDirect(dataDir, 'db', { excludedDays: [DAY_B_NUMBER] });
    assert.deepEqual(excluded.rebuiltDays, []);
    assert.deepEqual(excluded.record.days.map((entry) => entry.day), [DAY_A_NUMBER]);
    assert.deepEqual(excluded.record.metrics, ['m.a', 'm.b']);
    assert.equal(encodeDatabaseMetricsFile(readMetadata(dataDir, 'db')!), encodeDatabaseMetricsFile(excluded.record));

    // Restoring the full view reuses both valid sidecars again.
    const restoredView = refreshDirect(dataDir, 'db');
    assert.deepEqual(restoredView.rebuiltDays, []);
    assert.deepEqual(restoredView.record.days.map((entry) => entry.day), [DAY_A_NUMBER, DAY_B_NUMBER]);

    // Touching a segment changes the day fingerprint: only that day is rebuilt and the entry updates.
    const dayADirectory = dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER);
    const dayASegment = readdirSegmentName(dayADirectory);
    const future = new Date(Date.now() + 60_000);
    utimesSync(join(dayADirectory, dayASegment), future, future);
    const touched = refreshDirect(dataDir, 'db');
    assert.deepEqual(touched.rebuiltDays, [DAY_A_NUMBER]);
    assert.notEqual(
      touched.record.days[0].fingerprint,
      first.record.days[0].fingerprint,
    );
    assert.equal(touched.record.days[1].fingerprint, first.record.days[1].fingerprint);
    assert.deepEqual(touched.record.metrics, ['m.a', 'm.b', 'm.c']);
    assert.equal(readMetadata(dataDir, 'db')!.days[0].fingerprint, touched.record.days[0].fingerprint);

    // Adding a metric to a historical day creates a new segment and recomputes the union.
    await writeClosed(dataDir, 'db', [point('m.d', DAY_A + 5000)]);
    const added = refreshDirect(dataDir, 'db');
    assert.deepEqual(added.rebuiltDays, [DAY_A_NUMBER]);
    assert.deepEqual(added.record.metrics, ['m.a', 'm.b', 'm.c', 'm.d']);

    // Removing a day directory drops its entry and its day-only metric names.
    rmSync(dayDirectoryOf(dataDir, 'db', DAY_B_NUMBER), { recursive: true, force: true });
    const removed = refreshDirect(dataDir, 'db');
    assert.deepEqual(removed.rebuiltDays, []);
    assert.deepEqual(removed.record.days.map((entry) => entry.day), [DAY_A_NUMBER]);
    assert.deepEqual(removed.record.metrics, ['m.a', 'm.b', 'm.d']);

    // A tampered but fingerprint-valid sidecar is reused by a normal refresh; a forced day ignores it.
    tamperSidecarMetrics(dataDir, 'db', DAY_A_NUMBER, ['ghost.metric']);
    const tampered = refreshDirect(dataDir, 'db');
    assert.deepEqual(tampered.rebuiltDays, []);
    assert.deepEqual(tampered.record.metrics, ['ghost.metric']);
    const forced = refreshDirect(dataDir, 'db', { forcedDays: [DAY_A_NUMBER] });
    assert.deepEqual(forced.rebuiltDays, [DAY_A_NUMBER]);
    assert.deepEqual(forced.record.metrics, ['m.a', 'm.b', 'm.d']);
    assert.deepEqual(readSidecarFile(dataDir, 'db', DAY_A_NUMBER).metrics, ['m.a', 'm.b', 'm.d']);
    assert.deepEqual(readMetadata(dataDir, 'db')!.metrics, ['m.a', 'm.b', 'm.d']);
  });

  it('does not write sidecars or metrics.json when persistence is disabled', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A), point('m.b', DAY_A + 1000)]);
    const result = refreshDirect(dataDir, 'db', { persist: false });
    assert.deepEqual(result.rebuiltDays, [DAY_A_NUMBER]);
    assert.deepEqual(result.record.metrics, ['m.a', 'm.b']);
    assert.equal(existsSync(metadataFilePath(dataDir, 'db')), false);
    assert.equal(existsSync(daySidecarPath(dataDir, 'db', DAY_A_NUMBER)), false);
  });

  it('does not create metrics.json for a database without day directories', () => {
    const dataDir = createDataDir();
    mkdirSync(join(dataDir, 'db'), { recursive: true });
    const result = refreshDirect(dataDir, 'db');
    assert.deepEqual(result.record.days, []);
    assert.deepEqual(result.record.metrics, []);
    assert.equal(existsSync(metadataFilePath(dataDir, 'db')), false);
  });
});

function readdirSegmentName(dayDirectory: string): string {
  const segmentName = readdirSync(dayDirectory).find((name) => name.endsWith('.seg'));
  assert.ok(segmentName !== undefined, `no segment file in ${dayDirectory}`);
  return segmentName;
}

/* ---------- Engine integration ---------- */

describe('database metrics: engine metricCount and rebuildMetricMetadata', () => {
  it('preloads metric metadata during open without waiting for metricCount', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A), point('m.b', DAY_A + 1000)]);
    rmSync(daySidecarPath(dataDir, 'db', DAY_A_NUMBER), { force: true });
    rmSync(metadataFilePath(dataDir, 'db'), { force: true });

    const engine = await openEngine(dataDir);
    try {
      const record = readMetadata(dataDir, 'db');
      assert.ok(record !== null, 'open() must preload metrics.json');
      assert.deepEqual(record.days.map((entry) => entry.day), [DAY_A_NUMBER]);
      assert.deepEqual(record.metrics, ['m.a', 'm.b']);
      assert.deepEqual(readSidecarFile(dataDir, 'db', DAY_A_NUMBER).metrics, ['m.a', 'm.b']);
    } finally {
      await engine.close();
    }
  });

  it('preloads a WAL-only day sidecar by merging replayed stable keys', async () => {
    const dataDir = createDataDir();
    const todayTimestamp = Date.now();
    const todayNumber = dateNumberFromTimestamp(todayTimestamp);
    const store = new SegmentStore({ dataDir });
    const wal = new WriteAheadLog({ store, database: 'db' });
    try {
      wal.append([point('wal.today', todayTimestamp)]);
    } finally {
      wal.close();
    }

    const engine = await openEngine(dataDir);
    try {
      const record = readMetadata(dataDir, 'db');
      assert.ok(record !== null, 'open() must preload metrics.json for a WAL-only day');
      assert.deepEqual(record.days.map((entry) => entry.day), [todayNumber]);
      assert.deepEqual(record.metrics, ['wal.today']);
      assert.deepEqual(readSidecarFile(dataDir, 'db', todayNumber).metrics, ['wal.today']);
    } finally {
      await engine.close();
    }
  });

  it('cascades day sidecars into metrics.json and persists today when a new key appears', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [
      point('m.a', DAY_A),
      point('m.b', DAY_A + 1000),
      point('m.b', DAY_B),
      point('m.c', DAY_B + 1000),
    ]);
    const engine = await openEngine(dataDir);
    try {
      assert.equal(await engine.metricCount('db'), 3);
      const record = readMetadata(dataDir, 'db');
      assert.ok(record !== null);
      assert.deepEqual(record.days.map((entry) => entry.day), [DAY_A_NUMBER, DAY_B_NUMBER]);
      assert.deepEqual(record.metrics, ['m.a', 'm.b', 'm.c']);
      assert.ok(existsSync(daySidecarPath(dataDir, 'db', DAY_A_NUMBER)));
      assert.ok(existsSync(daySidecarPath(dataDir, 'db', DAY_B_NUMBER)));

      const todayTimestamp = Date.now();
      const todayNumber = dateNumberFromTimestamp(todayTimestamp);
      await engine.writeBatch('db', [point('m.today', todayTimestamp)]);
      assert.equal(await engine.metricCount('db'), 4);
      const afterToday = readMetadata(dataDir, 'db');
      assert.ok(afterToday !== null);
      assert.deepEqual(afterToday.days.map((entry) => entry.day), [DAY_A_NUMBER, DAY_B_NUMBER, todayNumber]);
      assert.deepEqual(afterToday.metrics, ['m.a', 'm.b', 'm.c', 'm.today']);
      assert.deepEqual(readSidecarFile(dataDir, 'db', todayNumber).metrics, ['m.today']);
    } finally {
      await engine.close();
    }
  });

  it('refreshes the sidecars when a new key appears and repairs tampered sidecars on a forced rebuild', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A), point('m.b', DAY_A + 1000)]);
    const engine = await openEngine(dataDir);
    try {
      assert.equal(await engine.metricCount('db'), 2);
      const original = readSidecarFile(dataDir, 'db', DAY_A_NUMBER);
      assert.deepEqual(original.metrics, ['m.a', 'm.b']);
      tamperSidecarMetrics(dataDir, 'db', DAY_A_NUMBER, ['ghost.metric']);

      // A new key triggers one refresh: the tampered sidecar is still trusted (its fingerprint matches),
      // and the buffered new key is persisted into today's sidecar immediately.
      await engine.writeBatch('db', [point('m.today', Date.now())]);
      assert.equal(await engine.metricCount('db'), 2);
      assert.deepEqual(readMetadata(dataDir, 'db')!.metrics, ['ghost.metric', 'm.today']);

      // A forced range rebuild ignores the tampered sidecar and repairs both files.
      const rangeResult = await engine.rebuildMetricMetadata('db', {
        startDay: DAY_A_NUMBER,
        endDay: DAY_A_NUMBER,
      });
      assert.deepEqual(rangeResult, {
        database: 'db',
        startDay: DAY_A_NUMBER,
        endDay: DAY_A_NUMBER,
        rebuiltDays: [DAY_A_NUMBER],
        metricCount: 3,
      });
      assert.deepEqual(readSidecarFile(dataDir, 'db', DAY_A_NUMBER).metrics, ['m.a', 'm.b']);
      assert.deepEqual(readMetadata(dataDir, 'db')!.metrics, ['m.a', 'm.b', 'm.today']);

      const fullResult = await engine.rebuildMetricMetadata('db');
      assert.equal(fullResult.startDay, null);
      assert.equal(fullResult.endDay, null);
      assert.ok(fullResult.rebuiltDays.includes(DAY_A_NUMBER));
      assert.equal(fullResult.metricCount, 3);
    } finally {
      await engine.close();
    }
  });

  it('range rebuilds only selected days, repairs invalid out-of-range sidecars and is idempotent', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [
      point('mex.a', DAY_A),
      point('mex.b', DAY_B),
      point('mex.c', DAY_C),
    ]);
    const engine = await openEngine(dataDir);
    try {
      assert.equal(await engine.metricCount('db'), 3);
      const fingerprintA = readSidecarFile(dataDir, 'db', DAY_A_NUMBER).fingerprint;
      const fingerprintB = readSidecarFile(dataDir, 'db', DAY_B_NUMBER).fingerprint;
      const fingerprintC = readSidecarFile(dataDir, 'db', DAY_C_NUMBER).fingerprint;

      // Manually corrupt day B's sidecar and rewrite metrics.json from the tampered view.
      tamperSidecarMetrics(dataDir, 'db', DAY_B_NUMBER, ['bogus.metric']);
      const tamperedRecord = buildDatabaseMetricsRecord('db', [
        { day: DAY_A_NUMBER, fingerprint: fingerprintA, metrics: ['mex.a'] },
        { day: DAY_B_NUMBER, fingerprint: fingerprintB, metrics: ['bogus.metric'] },
        { day: DAY_C_NUMBER, fingerprint: fingerprintC, metrics: ['mex.c'] },
      ]);
      writeFileSync(metadataFilePath(dataDir, 'db'), encodeDatabaseMetricsFile(tamperedRecord), 'utf8');

      const rangeB = await engine.rebuildMetricMetadata('db', {
        startDay: DAY_B_NUMBER,
        endDay: DAY_B_NUMBER,
      });
      assert.deepEqual(rangeB.rebuiltDays, [DAY_B_NUMBER]);
      assert.equal(rangeB.metricCount, 3);
      assert.deepEqual(readSidecarFile(dataDir, 'db', DAY_B_NUMBER).metrics, ['mex.b']);
      assert.deepEqual(readMetadata(dataDir, 'db')!.metrics, ['mex.a', 'mex.b', 'mex.c']);

      // Corrupt an out-of-range valid day: it is rebuilt as a fallback and reported.
      writeFileSync(daySidecarPath(dataDir, 'db', DAY_C_NUMBER), '{not-json', 'utf8');
      const rangeA = await engine.rebuildMetricMetadata('db', {
        startDay: DAY_A_NUMBER,
        endDay: DAY_A_NUMBER,
      });
      assert.deepEqual(rangeA.rebuiltDays, [DAY_A_NUMBER, DAY_C_NUMBER]);
      assert.equal(rangeA.metricCount, 3);
      assert.deepEqual(readSidecarFile(dataDir, 'db', DAY_C_NUMBER).metrics, ['mex.c']);
      assert.deepEqual(readMetadata(dataDir, 'db')!.metrics, ['mex.a', 'mex.b', 'mex.c']);

      // A range without existing days rebuilds nothing and keeps the valid database record.
      const bytesBefore = readFileSync(metadataFilePath(dataDir, 'db'), 'utf8');
      const emptyRange = await engine.rebuildMetricMetadata('db', {
        startDay: 20200101,
        endDay: 20200102,
      });
      assert.deepEqual(emptyRange.rebuiltDays, []);
      assert.equal(emptyRange.metricCount, 3);
      assert.equal(readFileSync(metadataFilePath(dataDir, 'db'), 'utf8'), bytesBefore);

      // Full rebuild forces every existing day; repeating it leaves the file byte-identical.
      const fullFirst = await engine.rebuildMetricMetadata('db');
      assert.deepEqual(fullFirst.rebuiltDays, [DAY_A_NUMBER, DAY_B_NUMBER, DAY_C_NUMBER]);
      assert.equal(fullFirst.metricCount, 3);
      const bytesAfterFull = readFileSync(metadataFilePath(dataDir, 'db'), 'utf8');
      const mtimeAfterFull = statSync(metadataFilePath(dataDir, 'db')).mtimeMs;
      const fullSecond = await engine.rebuildMetricMetadata('db');
      assert.deepEqual(fullSecond, fullFirst);
      assert.equal(readFileSync(metadataFilePath(dataDir, 'db'), 'utf8'), bytesAfterFull);
      assert.equal(statSync(metadataFilePath(dataDir, 'db')).mtimeMs, mtimeAfterFull);
      assert.equal(await engine.metricCount('db'), 3);
    } finally {
      await engine.close();
    }
  });

  it('rejects invalid rebuild days and inverted ranges with E_INVALID_RANGE', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A)]);
    const engine = await openEngine(dataDir);
    try {
      const expectInvalidRange = async (options: { startDay?: number; endDay?: number }): Promise<void> => {
        await assert.rejects(
          engine.rebuildMetricMetadata('db', options),
          (error: unknown) => {
            assert.ok(error instanceof Error);
            assert.equal((error as { code?: string }).code, ERROR_CODE.InvalidRange);
            return true;
          },
        );
      };
      await expectInvalidRange({ startDay: 20260230 });
      await expectInvalidRange({ endDay: 20261301 });
      await expectInvalidRange({ startDay: 20200112, endDay: 20200110 });
      await expectInvalidRange({ startDay: 2020110 });
      assert.equal(await engine.metricCount('db'), 1);
    } finally {
      await engine.close();
    }
  });

  it('updates metrics.json immediately after retention deletion and whole-database restore', async () => {
    const now = new Date();
    const expiredTimestamp = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 30, 10, 0, 0).getTime();
    const keptTimestamp = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 10, 0, 0).getTime();
    const expiredNumber = dateNumberFromTimestamp(expiredTimestamp);
    const keptNumber = dateNumberFromTimestamp(keptTimestamp);

    const retentionDir = createDataDir();
    await writeClosed(retentionDir, 'db', [
      point('old.only', expiredTimestamp),
      point('recent.metric', keptTimestamp),
    ]);
    const retentionEngine = await openEngine(retentionDir, { retentionDays: 7 });
    try {
      assert.equal(await retentionEngine.metricCount('db'), 2);
      assert.deepEqual(readMetadata(retentionDir, 'db')!.days.map((entry) => entry.day), [
        expiredNumber,
        keptNumber,
      ]);
      const results = await retentionEngine.runRetention();
      assert.equal(results.length, 1);
      assert.deepEqual(results[0].deletedDateNumbers, [expiredNumber]);
      // The database-level record is refreshed by the retention operation itself.
      const afterRetention = readMetadata(retentionDir, 'db');
      assert.ok(afterRetention !== null);
      assert.deepEqual(afterRetention.days.map((entry) => entry.day), [keptNumber]);
      assert.deepEqual(afterRetention.metrics, ['recent.metric']);
    } finally {
      await retentionEngine.close();
    }

    const sourceDir = createDataDir();
    await writeClosed(sourceDir, 'db', [point('restored.a', DAY_A), point('restored.b', DAY_A + 1000)]);
    const backupRoot = join(createDataDir(), 'backup');
    const source = await openEngine(sourceDir);
    try {
      await source.metricCount('db');
      await source.backup('db', backupRoot);
    } finally {
      await source.close();
    }

    const targetDir = createDataDir();
    await writeClosed(targetDir, 'db', [point('before.metric', DAY_A)]);
    const target = await openEngine(targetDir);
    try {
      assert.equal(await target.metricCount('db'), 1);
      assert.deepEqual(readMetadata(targetDir, 'db')!.metrics, ['before.metric']);
      await target.restore(backupRoot, 'db');
      // Restore refreshes the database-level record before any metric count is requested.
      const afterRestore = readMetadata(targetDir, 'db');
      assert.ok(afterRestore !== null);
      assert.deepEqual(afterRestore.days.map((entry) => entry.day), [DAY_A_NUMBER]);
      assert.deepEqual(afterRestore.metrics, ['restored.a', 'restored.b']);
      assert.equal(await target.metricCount('db'), 2);
    } finally {
      await target.close();
    }
  });
});

/* ---------- Offline CLI ---------- */

describe('database metrics: rtdbctl metadata rebuild', () => {
  it('rebuilds a day range in JSON and text modes', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('cli.a', DAY_A), point('cli.b', DAY_B)]);
    const env: NodeJS.ProcessEnv = { RTDB_DATA_DIR: dataDir };

    const jsonSink = createIo();
    assert.equal(
      await runCli(
        [
          'metadata',
          'rebuild',
          'db',
          '--from',
          String(DAY_A_NUMBER),
          '--to',
          String(DAY_B_NUMBER),
          '--json',
        ],
        { io: jsonSink.io, env },
      ),
      0,
    );
    const payload = JSON.parse(jsonSink.lines.join('\n')) as {
      database: string;
      startDay: number | null;
      endDay: number | null;
      rebuiltDays: number[];
      metricCount: number;
    };
    assert.deepEqual(payload, {
      database: 'db',
      startDay: DAY_A_NUMBER,
      endDay: DAY_B_NUMBER,
      rebuiltDays: [DAY_A_NUMBER, DAY_B_NUMBER],
      metricCount: 2,
    });
    assert.ok(readMetadata(dataDir, 'db') !== null);

    const subsetSink = createIo();
    assert.equal(
      await runCli(
        ['metadata', 'rebuild', 'db', '--from', '20200101', '--to', '20200102', '--json'],
        { io: subsetSink.io, env },
      ),
      0,
    );
    const subset = JSON.parse(subsetSink.lines.join('\n')) as { rebuiltDays: number[]; metricCount: number };
    assert.deepEqual(subset.rebuiltDays, []);
    assert.equal(subset.metricCount, 2);

    const textSink = createIo();
    assert.equal(await runCli(['metadata', 'rebuild', 'db'], { io: textSink.io, env }), 0);
    const text = textSink.lines.join('\n');
    assert.ok(text.includes('database: db'));
    assert.ok(text.includes('startDay: (unbounded)'));
    assert.ok(text.includes('endDay: (unbounded)'));
    assert.ok(text.includes(`rebuiltDays: ${DAY_A_NUMBER}, ${DAY_B_NUMBER}`));
    assert.ok(text.includes('metricCount: 2'));
  });

  it('reports usage errors, missing databases and lock conflicts', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('cli.a', DAY_A)]);
    const env: NodeJS.ProcessEnv = { RTDB_DATA_DIR: dataDir };

    const badFrom = createIo();
    assert.equal(await runCli(['metadata', 'rebuild', 'db', '--from', '2020-01-10'], { io: badFrom.io, env }), 2);
    assert.match(badFrom.errors.join('\n'), /--from must use the yyyyMMdd form: 2020-01-10/);

    const badTo = createIo();
    assert.equal(await runCli(['metadata', 'rebuild', 'db', '--to', 'bad'], { io: badTo.io, env }), 2);
    assert.match(badTo.errors.join('\n'), /--to must use the yyyyMMdd form: bad/);

    const badSubcommand = createIo();
    assert.equal(await runCli(['metadata', 'reset', 'db'], { io: badSubcommand.io, env }), 2);
    assert.match(badSubcommand.errors.join('\n'), /unsupported metadata subcommand: reset \(expected rebuild\)/);

    const missingDatabase = createIo();
    assert.equal(await runCli(['metadata', 'rebuild'], { io: missingDatabase.io, env }), 2);
    assert.match(missingDatabase.errors.join('\n'), /missing required argument: <database>/);

    const unknownDatabase = createIo();
    assert.equal(await runCli(['metadata', 'rebuild', 'ghost', '--json'], { io: unknownDatabase.io, env }), 1);
    assert.match(unknownDatabase.errors.join('\n'), /E_DB_NOT_FOUND/);

    const engine = await openEngine(dataDir);
    try {
      const locked = createIo();
      assert.equal(await runCli(['metadata', 'rebuild', 'db', '--json'], { io: locked.io, env }), 1);
      assert.match(locked.errors.join('\n'), /E_DB_LOCKED/);
    } finally {
      await engine.close();
    }
  });
});
