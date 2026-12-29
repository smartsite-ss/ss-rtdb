// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Node (reference) half of the cross-runtime conformance suite: the same catalog drives which
// fixtures are verified and how, so the two runtimes always execute identical case sets.

import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import {
  computeDatabaseMetricsFingerprint,
  encodeDatabaseMetricsFile,
  readValidDatabaseMetricsFile,
  refreshDatabaseMetrics,
} from '../packages/core/src/database-metrics.ts';
import { encodeDayMetricsFile, loadDayMetrics } from '../packages/core/src/day-metrics.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import {
  DATABASE_METRICS_FILE_NAME,
  formatDayMetricsFileName,
  indexFileNameOfSegmentFileName,
} from '../packages/core/src/format.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { verifyPasswordHash } from '../packages/server/src/auth.ts';

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = join(here, '..', '..');
const catalog: ConformanceCatalog = JSON.parse(
  readFileSync(join(repoRoot, 'conformance', 'format', 'cases.json'), 'utf8'),
);

interface ConformanceCase {
  id: string;
  area: string;
  kind: string;
  fixture: string;
  runtimes: string[];
}

interface ConformanceCatalog {
  version: string;
  cases: ConformanceCase[];
}

interface SegmentFixture {
  fileName: string;
  database: string;
  date: number;
  fileHex: string;
  indexHex: string;
  expectedPoints: Array<{
    metricName: string;
    valueType: number;
    points: Array<{ t: number; v: unknown; q?: number }>;
  }>;
}

interface WalFixture {
  fileName: string;
  fileHex: string;
  lineCount: number;
  discardedTailBytes: number;
  expectedEntries: Array<{ m: string; t: number; v: unknown; vt?: number; q?: number }>;
}

interface UsersFixture {
  fileName: string;
  password: string;
  document: {
    users: Array<{ username: string; passwordHash: string }>;
  };
}

interface TokensFixture {
  fileName: string;
  plaintextToken: string;
  document: {
    tokens: Array<{ tokenId: string; tokenHash: string }>;
  };
}

interface LockFixture {
  fileName: string;
  document: { processId: number; acquiredAt: number };
}

interface DayMetricsFixture {
  fileName: string;
  database: string;
  date: number;
  segments: Array<{
    fileName: string;
    fileBytes: number;
    mtimeMs: number;
    fileHex: string;
    indexBytes: number;
    indexHex: string;
  }>;
  expectedMetrics: string[];
  expectedFingerprint: string;
  fileBytes: number;
  fileHex: string;
  fileJson: string;
}

interface DatabaseMetricsFixture {
  fileName: string;
  database: string;
  days: Array<{
    dateNumber: number;
    sidecarFileName: string;
    sidecarJson: string;
    sidecarHex: string;
    fingerprint: string;
    metrics: string[];
    segments: Array<{
      fileName: string;
      fileBytes: number;
      mtimeMs: number;
      fileHex: string;
      indexBytes: number;
      indexHex: string;
    }>;
  }>;
  expectedDays: Array<{ day: number; fingerprint: string }>;
  expectedMetrics: string[];
  expectedFingerprint: string;
  fileBytes: number;
  fileHex: string;
  fileJson: string;
}

function fixturePath(relative: string): string {
  return join(repoRoot, relative);
}

function readFixture<T>(relative: string): T {
  return JSON.parse(readFileSync(fixturePath(relative), 'utf8')) as T;
}

/** One catalog-driven suite entry per kind; the runtimes array is asserted to include `node`. */
for (const entry of catalog.cases) {
  if (!entry.runtimes.includes('node')) continue;
  test(`conformance ${entry.id} (${entry.kind})`, async () => {
    switch (entry.kind) {
      case 'segment-decode':
        return await runSegmentDecodeCase(entry.fixture);
      case 'wal-decode':
        return runWalDecodeCase(entry.fixture);
      case 'users-json':
        return runUsersJsonCase(entry.fixture);
      case 'tokens-json':
        return runTokensJsonCase(entry.fixture);
      case 'lock-json':
        return runLockJsonCase(entry.fixture);
      case 'day-metrics-decode':
        return runDayMetricsDecodeCase(entry.fixture);
      case 'database-metrics-decode':
        return runDatabaseMetricsDecodeCase(entry.fixture);
      default:
        throw new Error(`unsupported conformance kind: ${entry.kind}`);
    }
  });
}

/* ---------- segment-decode ---------- */

async function runSegmentDecodeCase(fixtureRelative: string): Promise<void> {
  const data = readFixture<SegmentFixture>(fixtureRelative);
  const dataDir = mkdtempSync(join(tmpdir(), 'rtdb-conformance-'));
  try {
    const dayDirectory = join(dataDir, data.database, String(data.date).padStart(8, '0'));
    mkdirSync(dayDirectory, { recursive: true });
    writeFileSync(join(dayDirectory, data.fileName), Buffer.from(data.fileHex, 'hex'));
    // Format v1 segments carry the `.idx` mirror; format v2 seals without it (indexHex is empty).
    if (data.indexHex.length > 0) {
      writeFileSync(join(dayDirectory, data.fileName.replace(/\.seg$/, '.idx')), Buffer.from(data.indexHex, 'hex'));
    }

    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    try {
      // Group expected points per metric (a metric can span several blocks) and compare exactly.
      const expected = new Map<string, Array<{ timestamp: number; value: unknown; quality: number }>>();
      for (const metric of data.expectedPoints) {
        const list = expected.get(metric.metricName) ?? [];
        for (const point of metric.points) {
          list.push({
            timestamp: point.t,
            value: decodeFixtureValue(metric.valueType, point.v),
            quality: point.q ?? 0,
          });
        }
        list.sort((left, right) => left.timestamp - right.timestamp);
        expected.set(metric.metricName, list);
      }
      for (const [metricName, want] of expected) {
        const series = await engine.queryRange(data.database, metricName, {
          start: 1796428799999,
          end: 1796436000000,
        });
        assert.equal(series.points.length, want.length, `metric ${metricName} point count`);
        want.forEach((point, index) => {
          const got = series.points[index];
          assert.equal(got.timestamp, point.timestamp, `metric ${metricName} point ${index} timestamp`);
          assert.equal(got.quality ?? 0, point.quality, `metric ${metricName} point ${index} quality`);
          assert.deepEqual(got.value, point.value, `metric ${metricName} point ${index} value`);
        });
      }
    } finally {
      await engine.close();
    }
  } finally {
    rmSync(dataDir, { recursive: true, force: true });
  }
}

function decodeFixtureValue(valueType: number, raw: unknown): unknown {
  switch (valueType) {
    case 1:
    case 3:
    case 4:
      return raw;
    case 2:
      return BigInt(raw as string);
    default:
      throw new Error(`unsupported fixture valueType ${valueType}`);
  }
}

/* ---------- wal-decode ---------- */

function runWalDecodeCase(fixtureRelative: string): void {
  const data = readFixture<WalFixture>(fixtureRelative);
  const lines = Buffer.from(data.fileHex, 'hex')
    .toString('utf8')
    .split('\n')
    .filter((line) => line.length > 0);
  assert.equal(lines.length, data.lineCount);
  const entries = lines.map((line) => JSON.parse(line) as Record<string, unknown>);
  assert.equal(entries.length, data.expectedEntries.length);
  data.expectedEntries.forEach((want, index) => {
    const got = entries[index];
    assert.equal(got['m'], want.m, `entry ${index} metric`);
    assert.equal(got['t'], want.t, `entry ${index} timestamp`);
    assert.equal(got['v'], want.v, `entry ${index} value`);
    assert.equal(got['vt'] ?? 0, want.vt ?? 0, `entry ${index} vt`);
    assert.equal(got['q'] ?? 0, want.q ?? 0, `entry ${index} quality`);
  });
}

/* ---------- users-json / tokens-json / lock-json ---------- */

function runUsersJsonCase(fixtureRelative: string): void {
  const data = readFixture<UsersFixture>(fixtureRelative);
  assert.equal(data.fileName, 'rtdb-users.json');
  assert.ok(data.document.users.length > 0);
  for (const user of data.document.users) {
    assert.ok(user.passwordHash.startsWith('scrypt$'), `user ${user.username} hash prefix`);
    assert.equal(verifyPasswordHash(data.password, user.passwordHash), true, `user ${user.username}`);
  }
}

function runTokensJsonCase(fixtureRelative: string): void {
  const data = readFixture<TokensFixture>(fixtureRelative);
  assert.equal(data.fileName, 'rtdb-tokens.json');
  assert.ok(data.document.tokens.length > 0);
  const want = createHash('sha256').update(data.plaintextToken).digest('hex');
  for (const token of data.document.tokens) {
    assert.equal(token.tokenHash, want, `token ${token.tokenId}`);
  }
}

function runLockJsonCase(fixtureRelative: string): void {
  const data = readFixture<LockFixture>(fixtureRelative);
  assert.equal(data.fileName, 'lock');
  assert.ok(data.document.processId > 0, 'processId');
  assert.ok(data.document.acquiredAt > 0, 'acquiredAt');
}

/* ---------- day-metrics-decode ---------- */

function runDayMetricsDecodeCase(fixtureRelative: string): void {
  const data = readFixture<DayMetricsFixture>(fixtureRelative);
  const dataDir = mkdtempSync(join(tmpdir(), 'rtdb-conformance-day-metrics-'));
  const store = new SegmentStore({ dataDir });
  try {
    const dayDirectory = store.dayDirectoryPath(data.database, data.date);
    mkdirSync(dayDirectory, { recursive: true });
    for (const segment of data.segments) {
      const segmentPath = join(dayDirectory, segment.fileName);
      const indexPath = join(dayDirectory, indexFileNameOfSegmentFileName(segment.fileName));
      writeFileSync(segmentPath, Buffer.from(segment.fileHex, 'hex'));
      writeFileSync(indexPath, Buffer.from(segment.indexHex, 'hex'));
      const when = new Date(segment.mtimeMs);
      utimesSync(segmentPath, when, when);
    }
    const reader = new SegmentReader({ store });
    const sidecarPath = join(dayDirectory, formatDayMetricsFileName(data.date));
    writeFileSync(sidecarPath, Buffer.from(data.fileHex, 'hex'));

    // A valid sidecar is read as-is (no rebuild) and encodes back to the documented byte layout.
    const reused = loadDayMetrics({
      store,
      reader,
      database: data.database,
      dateNumber: data.date,
      persist: false,
    });
    assert.equal(reused.rebuilt, false, 'reused rebuilt');
    assert.equal(reused.persisted, false, 'reused persisted');
    assert.equal(reused.fingerprint, data.expectedFingerprint, 'reused fingerprint');
    assert.deepEqual(reused.metrics, data.expectedMetrics, 'reused metrics');
    assert.equal(
      encodeDayMetricsFile({
        version: 1,
        day: data.date,
        fingerprint: reused.fingerprint,
        metrics: reused.metrics,
      }),
      data.fileJson,
      'canonical encoding of the fixture sidecar',
    );

    // Removing the sidecar forces a rebuild from the segments; the regenerated bytes must match.
    rmSync(sidecarPath);
    const rebuilt = loadDayMetrics({
      store,
      reader,
      database: data.database,
      dateNumber: data.date,
      persist: true,
    });
    assert.equal(rebuilt.rebuilt, true, 'rebuilt.rebuilt');
    assert.equal(rebuilt.persisted, true, 'rebuilt.persisted');
    assert.equal(rebuilt.fingerprint, data.expectedFingerprint, 'rebuilt fingerprint');
    assert.deepEqual(rebuilt.metrics, data.expectedMetrics, 'rebuilt metrics');
    assert.equal(readFileSync(sidecarPath, 'utf8'), data.fileJson, 'rebuilt sidecar bytes');
  } finally {
    store.close();
    rmSync(dataDir, { recursive: true, force: true });
  }
}

/* ---------- database-metrics-decode ---------- */

function runDatabaseMetricsDecodeCase(fixtureRelative: string): void {
  const data = readFixture<DatabaseMetricsFixture>(fixtureRelative);
  const bytes = Buffer.from(data.fileHex, 'hex');
  assert.equal(bytes.length, data.fileBytes, 'fixture byte length');
  assert.equal(bytes.toString('utf8'), data.fileJson, 'fixture hex/JSON agreement');
  assert.equal(data.fileName, DATABASE_METRICS_FILE_NAME, 'fixture file name');

  const dataDir = mkdtempSync(join(tmpdir(), 'rtdb-conformance-database-metrics-'));
  const store = new SegmentStore({ dataDir });
  try {
    for (const day of data.days) {
      const dayDirectory = store.dayDirectoryPath(data.database, day.dateNumber);
      mkdirSync(dayDirectory, { recursive: true });
      for (const segment of day.segments) {
        const segmentBytes = Buffer.from(segment.fileHex, 'hex');
        const indexBytes = Buffer.from(segment.indexHex, 'hex');
        assert.equal(segmentBytes.length, segment.fileBytes, `${segment.fileName} byte length`);
        writeFileSync(join(dayDirectory, segment.fileName), segmentBytes);
        writeFileSync(join(dayDirectory, indexFileNameOfSegmentFileName(segment.fileName)), indexBytes);
        const when = new Date(segment.mtimeMs);
        utimesSync(join(dayDirectory, segment.fileName), when, when);
      }
      writeFileSync(join(dayDirectory, day.sidecarFileName), Buffer.from(day.sidecarHex, 'hex'));
    }

    const reader = new SegmentReader({ store });
    const databaseDirectory = store.databaseDirectoryPath(data.database);
    const metricsPath = join(databaseDirectory, DATABASE_METRICS_FILE_NAME);
    writeFileSync(metricsPath, bytes);

    // Read the fixture document as-is and verify structure, union, order and fingerprint.
    const record = readValidDatabaseMetricsFile(databaseDirectory, data.database);
    assert.notEqual(record, null, 'fixture metrics.json must validate');
    assert.deepEqual(record!.days, data.expectedDays, 'expected day entries');
    assert.deepEqual(record!.metrics, data.expectedMetrics, 'expected metric union');
    assert.equal(record!.fingerprint, data.expectedFingerprint, 'expected database fingerprint');
    assert.equal(computeDatabaseMetricsFingerprint(record!.days, record!.metricInfo), record!.fingerprint, 'recomputed fingerprint');
    assert.equal(encodeDatabaseMetricsFile(record!), data.fileJson, 'canonical encoding of the fixture');

    // Deleting only metrics.json must rebuild identical bytes from the valid day sidecars.
    rmSync(metricsPath);
    const fromSidecars = refreshDatabaseMetrics({ store, reader, database: data.database, excludedDays: new Set() });
    assert.deepEqual(fromSidecars.rebuiltDays, [], 'valid sidecars must be reused');
    assert.equal(readFileSync(metricsPath, 'utf8'), data.fileJson, 'rebuilt from sidecars');

    // Deleting the sidecars too must reconstruct both files from the segments alone.
    for (const day of data.days) {
      rmSync(join(store.dayDirectoryPath(data.database, day.dateNumber), day.sidecarFileName));
    }
    rmSync(metricsPath);
    const expectedDays = [...data.days].sort((left, right) => left.dateNumber - right.dateNumber)
      .map((day) => day.dateNumber);
    const fromSegments = refreshDatabaseMetrics({ store, reader, database: data.database, excludedDays: new Set() });
    assert.deepEqual(fromSegments.rebuiltDays, expectedDays, 'rebuilt days from segments');
    assert.equal(readFileSync(metricsPath, 'utf8'), data.fileJson, 'rebuilt from segments');
    for (const day of data.days) {
      assert.equal(
        readFileSync(join(store.dayDirectoryPath(data.database, day.dateNumber), day.sidecarFileName), 'utf8'),
        day.sidecarJson,
        `rebuilt sidecar of day ${day.dateNumber}`,
      );
    }
  } finally {
    store.close();
    rmSync(dataDir, { recursive: true, force: true });
  }
}
