// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Day metric inventory sidecar tests: `{yyyyMMdd}/{yyyyMMdd}.metrics` rebuild / validation / fingerprint
 * invalidation, `RtdbEngine.metricCount` caching and invalidation (new metrics, new day, retention, restore),
 * and the `metricCount` field on `GET /api/v1/databases/{db}`.
 */

import assert from 'node:assert/strict';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  utimesSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import {
  compareUtf8Bytes,
  encodeDayMetricsFile,
  loadDayMetrics,
} from '../packages/core/src/day-metrics.ts';
import type { DayMetricsSnapshot } from '../packages/core/src/day-metrics.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import {
  dateNumberFromTimestamp,
  formatDateFolderName,
  formatDayMetricsFileName,
  indexFileNameOfSegmentFileName,
} from '../packages/core/src/format.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { measureDatabaseSize } from '../packages/core/src/size.ts';
import type { EngineOptions, WritePoint } from '../packages/core/src/types.ts';
import { loadServerConfig } from '../packages/server/src/config.ts';
import { Logger } from '../packages/server/src/logger.ts';
import { RtdbServer } from '../packages/server/src/server.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-day-metrics-'));
const DAY_A = new Date(2020, 0, 10, 10, 0, 0).getTime();
const DAY_B = new Date(2020, 0, 11, 10, 0, 0).getTime();
const DAY_A_NUMBER = dateNumberFromTimestamp(DAY_A);
const DAY_B_NUMBER = dateNumberFromTimestamp(DAY_B);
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

/** Load one day directly from disk (closed database) */
function loadDayDirect(
  dataDir: string,
  database: string,
  dateNumber: number,
  persist: boolean,
): DayMetricsSnapshot {
  const store = new SegmentStore({ dataDir });
  try {
    const reader = new SegmentReader({ store });
    return loadDayMetrics({ store, reader, database, dateNumber, persist });
  } finally {
    store.close();
  }
}

function dayDirectoryOf(dataDir: string, database: string, dateNumber: number): string {
  return join(dataDir, database, formatDateFolderName(dateNumber));
}

function readSidecar(dataDir: string, database: string, dateNumber: number): {
  version: number;
  day: number;
  fingerprint: string;
  metrics: string[];
} {
  const filePath = join(dayDirectoryOf(dataDir, database, dateNumber), formatDayMetricsFileName(dateNumber));
  return JSON.parse(readFileSync(filePath, 'utf8')) as {
    version: number;
    day: number;
    fingerprint: string;
    metrics: string[];
  };
}

/** Write the given points into a closed database (engine close flushes and seals everything) */
async function writeClosed(dataDir: string, database: string, points: WritePoint[]): Promise<void> {
  const engine = await openEngine(dataDir);
  try {
    await engine.writeBatch(database, points);
  } finally {
    await engine.close();
  }
}

describe('day metrics: sidecar format and rebuild', () => {
  it('rebuilds from sealed segments, sorts by UTF-8 bytes and persists a valid sidecar once the day is inactive', async () => {
    const dataDir = createDataDir();
    const metrics = ['alpha', 'zeta', '中文.指标', 'quote"back\\slash', 'a<b&c'];
    const engine = await openEngine(dataDir);
    try {
      await engine.writeBatch(
        'db',
        metrics.map((metricName, index) => point(metricName, DAY_A + index * 1000, index + 1)),
      );
      assert.equal(await engine.metricCount('db'), metrics.length);
      assert.equal((await engine.listMetrics('db')).length, metrics.length);
      const dayDirectory = dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER);
      // The day owns the active segment: no sidecar is written while the day is active.
      assert.equal(existsSync(join(dayDirectory, formatDayMetricsFileName(DAY_A_NUMBER))), false);
    } finally {
      await engine.close();
    }

    const dayDirectory = dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER);
    const sidecarPath = join(dayDirectory, formatDayMetricsFileName(DAY_A_NUMBER));
    assert.equal(existsSync(sidecarPath), false);

    const reopened = await openEngine(dataDir);
    try {
      assert.equal(await reopened.metricCount('db'), metrics.length);
    } finally {
      await reopened.close();
    }

    assert.equal(existsSync(sidecarPath), true);
    const parsed = readSidecar(dataDir, 'db', DAY_A_NUMBER);
    assert.equal(parsed.version, 1);
    assert.equal(parsed.day, DAY_A_NUMBER);
    assert.match(parsed.fingerprint, /^[0-9a-f]{64}$/);
    const expectedOrder = ['a<b&c', 'alpha', 'quote"back\\slash', 'zeta', '中文.指标'];
    assert.deepEqual(parsed.metrics, expectedOrder);
    for (let index = 1; index < parsed.metrics.length; index += 1) {
      assert.ok(compareUtf8Bytes(parsed.metrics[index - 1], parsed.metrics[index]) < 0);
    }
    assert.equal(
      readFileSync(sidecarPath, 'utf8'),
      encodeDayMetricsFile({
        version: 1,
        day: DAY_A_NUMBER,
        fingerprint: parsed.fingerprint,
        metrics: expectedOrder,
      }),
    );

    // A valid sidecar is read as-is (no rebuild, no rewrite).
    const snapshot = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.equal(snapshot.rebuilt, false);
    assert.equal(snapshot.persisted, false);
    assert.deepEqual(snapshot.metrics, expectedOrder);

    // The derived sidecar is transparent in the day file listing (grouped under otherBytes).
    const report = measureDatabaseSize(dataDir, 'db');
    const day = report.days.find((entry) => entry.dateNumber === DAY_A_NUMBER);
    assert.ok(day !== undefined);
    assert.ok(day.files.some((file) => file.name === formatDayMetricsFileName(DAY_A_NUMBER)));
    assert.ok(report.breakdown.otherBytes > 0);
  });

  it('ignores and rebuilds corrupt, version/day/fingerprint-mismatched sidecars', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A), point('m.b', DAY_A + 1000)]);
    const first = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.equal(first.rebuilt, true);
    assert.equal(first.persisted, true);
    const sidecarPath = join(dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER), formatDayMetricsFileName(DAY_A_NUMBER));
    const validText = readFileSync(sidecarPath, 'utf8');
    const validRecord = JSON.parse(validText) as {
      version: number;
      day: number;
      fingerprint: string;
      metrics: string[];
    };

    const badTexts: Array<[string, string]> = [
      ['invalid json', '{not-json'],
      ['unsupported version', JSON.stringify({ ...validRecord, version: 2 })],
      ['day mismatch', JSON.stringify({ ...validRecord, day: DAY_A_NUMBER + 1 })],
      ['fingerprint mismatch', JSON.stringify({ ...validRecord, fingerprint: '0'.repeat(64) })],
      ['non-string metric', JSON.stringify({ ...validRecord, metrics: ['m.a', 7] })],
      ['non-array metrics', JSON.stringify({ ...validRecord, metrics: 'm.a' })],
    ];
    for (const [label, text] of badTexts) {
      writeFileSync(sidecarPath, text, 'utf8');
      const snapshot = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
      assert.equal(snapshot.rebuilt, true, label);
      assert.equal(snapshot.persisted, true, label);
      assert.deepEqual(snapshot.metrics, ['m.a', 'm.b'], label);
      assert.equal(readFileSync(sidecarPath, 'utf8'), validText, label);
    }

    // Segment mtime change (e.g. copy/restore touching the file) invalidates the fingerprint.
    const dayDirectory = dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER);
    const segmentName = readdirSync(dayDirectory).find((name) => name.endsWith('.seg'));
    assert.ok(segmentName !== undefined);
    const future = new Date(Date.now() + 60_000);
    utimesSync(join(dayDirectory, segmentName), future, future);
    const afterTouch = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.equal(afterTouch.rebuilt, true);
    assert.equal(afterTouch.persisted, true);
    assert.notEqual(afterTouch.fingerprint, validRecord.fingerprint);
    assert.deepEqual(afterTouch.metrics, ['m.a', 'm.b']);
    assert.equal(readSidecar(dataDir, 'db', DAY_A_NUMBER).fingerprint, afterTouch.fingerprint);

    // Removing the `.idx` mirror (missing from the fingerprint scope) forces a block-header scan rebuild.
    rmSync(join(dayDirectory, indexFileNameOfSegmentFileName(segmentName)));
    rmSync(sidecarPath);
    const afterMirrorRemoval = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.equal(afterMirrorRemoval.rebuilt, true);
    assert.deepEqual(afterMirrorRemoval.metrics, ['m.a', 'm.b']);
  });

  it('returns an empty inventory for days without segments and does not write a sidecar', () => {
    const dataDir = createDataDir();
    const dayDirectory = dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER);
    mkdirSync(dayDirectory, { recursive: true });
    const sidecarPath = join(dayDirectory, formatDayMetricsFileName(DAY_A_NUMBER));
    writeFileSync(sidecarPath, 'stale', 'utf8');
    const snapshot = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.equal(snapshot.rebuilt, false);
    assert.equal(snapshot.persisted, false);
    assert.deepEqual(snapshot.metrics, []);
    assert.equal(existsSync(sidecarPath), false);

    const missing = loadDayDirect(dataDir, 'db', DAY_B_NUMBER, true);
    assert.deepEqual(missing.metrics, []);
    assert.equal(missing.persisted, false);
    assert.equal(existsSync(dayDirectoryOf(dataDir, 'db', DAY_B_NUMBER)), false);
  });

  it('tolerates unsealed, truncated and corrupt segments when rebuilding', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A), point('m.b', DAY_A + 1000)]);
    const sourceDay = dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER);
    const segmentName = readdirSync(sourceDay).find((name) => name.endsWith('.seg'));
    assert.ok(segmentName !== undefined);
    const fullBytes = readFileSync(join(sourceDay, segmentName));
    const targetDay = dayDirectoryOf(dataDir, 'db', DAY_B_NUMBER);
    mkdirSync(targetDay, { recursive: true });
    // A truncated segment (tail cut off) still yields every complete block header before the cut.
    writeFileSync(join(targetDay, `${DAY_B_NUMBER}-001.seg`), fullBytes.subarray(0, fullBytes.length - 8));
    // A corrupt segment contributes no names and must not fail the day rebuild.
    writeFileSync(join(targetDay, `${DAY_B_NUMBER}-002.seg`), Buffer.from('not a segment'));
    const snapshot = loadDayDirect(dataDir, 'db', DAY_B_NUMBER, false);
    assert.equal(snapshot.rebuilt, true);
    assert.equal(snapshot.persisted, false);
    assert.deepEqual(snapshot.metrics, ['m.a', 'm.b']);
  });

  it('rebuilds after a new segment for a historical day adds a metric', async () => {
    const dataDir = createDataDir();
    await writeClosed(dataDir, 'db', [point('m.a', DAY_A)]);
    const first = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.deepEqual(first.metrics, ['m.a']);
    const sidecarPath = join(dayDirectoryOf(dataDir, 'db', DAY_A_NUMBER), formatDayMetricsFileName(DAY_A_NUMBER));
    const firstFingerprint = first.fingerprint;

    await writeClosed(dataDir, 'db', [point('m.b', DAY_A + 1000)]);
    const second = loadDayDirect(dataDir, 'db', DAY_A_NUMBER, true);
    assert.equal(second.rebuilt, true);
    assert.equal(second.persisted, true);
    assert.notEqual(second.fingerprint, firstFingerprint);
    assert.deepEqual(second.metrics, ['m.a', 'm.b']);
    assert.equal(readSidecar(dataDir, 'db', DAY_A_NUMBER).fingerprint, second.fingerprint);
    assert.equal(existsSync(sidecarPath), true);
  });
});

describe('day metrics: engine metricCount cache and invalidation', () => {
  it('tracks buffered, sealed and newly added metrics across day directories', async () => {
    const dataDir = createDataDir();
    const engine = await openEngine(dataDir, { blockTargetPoints: 4096, blockMinPoints: 64 });
    try {
      await engine.writeBatch('db', [point('m.one', DAY_A)]);
      assert.equal(await engine.metricCount('db'), 1);
      assert.equal((await engine.listMetrics('db')).length, 1);

      await engine.writeBatch('db', [point('m.two', DAY_A + 1000)]);
      assert.equal(await engine.metricCount('db'), 2);

      // Flush a full block so the active unsealed segment also holds data while the buffer drains.
      const fullBlock: WritePoint[] = [];
      for (let index = 0; index < 4096; index += 1) {
        fullBlock.push(point('m.full', DAY_A + 2000 + index, index));
      }
      await engine.writeBatch('db', fullBlock);
      assert.equal(await engine.metricCount('db'), 3);
      assert.equal((await engine.listMetrics('db')).length, 3);

      await engine.writeBatch('db', [point('m.other-day', DAY_B)]);
      assert.equal(await engine.metricCount('db'), 4);
      assert.equal((await engine.listMetrics('db')).length, 4);
    } finally {
      await engine.close();
    }
  });

  it('drops metric names of day directories removed by retention', async () => {
    const dataDir = createDataDir();
    const now = new Date();
    const expiredTimestamp = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 30, 10, 0, 0).getTime();
    const keptTimestamp = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 10, 0, 0).getTime();
    const expiredNumber = dateNumberFromTimestamp(expiredTimestamp);
    await writeClosed(dataDir, 'db', [point('old.only', expiredTimestamp), point('recent.metric', keptTimestamp)]);

    const engine = await openEngine(dataDir, { retentionDays: 7 });
    try {
      assert.equal(await engine.metricCount('db'), 2);
      const results = await engine.runRetention();
      assert.equal(results.length, 1);
      assert.deepEqual(results[0].deletedDateNumbers, [expiredNumber]);
      assert.equal(await engine.metricCount('db'), 1);
      const remaining = await engine.listMetrics('db');
      assert.deepEqual(remaining.map((metric) => metric.metricName), ['recent.metric']);
    } finally {
      await engine.close();
    }
  });

  it('invalidates the cached count after a whole-database restore', async () => {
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
      await target.restore(backupRoot, 'db');
      assert.equal(await target.metricCount('db'), 2);
      const metrics = await target.listMetrics('db');
      assert.deepEqual(metrics.map((metric) => metric.metricName), ['restored.a', 'restored.b']);
    } finally {
      await target.close();
    }
  });
});

describe('day metrics: HTTP database detail', () => {
  it('GET /api/v1/databases/:db returns metricCount matching the metrics endpoint', async () => {
    const dataDir = createDataDir();
    const config = loadServerConfig({
      env: {},
      overrides: {
        port: 0,
        host: '127.0.0.1',
        dataDir,
        admin: { enabled: false },
        log: { level: 'error' },
        auth: { enabled: false, tokenFile: join(dataDir, 'rtdb.token') },
      },
    });
    const server = new RtdbServer({ config, logger: new Logger('error') });
    const address = await server.start();
    const baseUrl = `http://${address.host}:${address.port}`;
    try {
      const writeResponse = await fetch(`${baseUrl}/api/v1/write?db=alpha`, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify([
          { metricName: 'm.alpha', t: DAY_A, v: 1 },
          { metricName: 'm.beta', t: DAY_A + 1000, v: 2 },
          { metricName: 'm.alpha', t: DAY_A + 2000, v: 3 },
        ]),
      });
      assert.equal(writeResponse.status, 200);

      const detailResponse = await fetch(`${baseUrl}/api/v1/databases/alpha`);
      assert.equal(detailResponse.status, 200);
      const detail = (await detailResponse.json()) as { metricCount: number };
      assert.equal(detail.metricCount, 2);

      const metricsResponse = await fetch(`${baseUrl}/api/v1/metrics/alpha`);
      assert.equal(metricsResponse.status, 200);
      const metricsPayload = (await metricsResponse.json()) as { metrics: { metricName: string }[] };
      assert.equal(metricsPayload.metrics.length, detail.metricCount);

      // A second call (cache hit / valid sidecar path) reports the same count.
      const repeat = (await (await fetch(`${baseUrl}/api/v1/databases/alpha`)).json()) as {
        metricCount: number;
      };
      assert.equal(repeat.metricCount, 2);
    } finally {
      await server.stop();
    }
  });
});

describe('day metrics: stable metadata body', () => {
  it('rewrites the sidecar only when a new metric key appears', async () => {
    const dataDir = createDataDir();
    const engine = await openEngine(dataDir);
    try {
      const timestamp = Date.now();
      const dayNumber = dateNumberFromTimestamp(timestamp);
      await engine.writeBatch('db', [point('m.one', timestamp)]);
      assert.equal(await engine.metricCount('db'), 1);
      const sidecar = join(dataDir, 'db', formatDateFolderName(dayNumber), formatDayMetricsFileName(dayNumber));
      assert.ok(existsSync(sidecar));
      const before = readFileSync(sidecar, 'utf8');

      // More values / timestamps of a known key must not change the metadata body.
      await engine.writeBatch('db', [point('m.one', timestamp + 1, 2), point('m.one', timestamp + 2, 3)]);
      assert.equal(await engine.metricCount('db'), 1);
      assert.equal(readFileSync(sidecar, 'utf8'), before);

      // The first write of a new key persists it into the same sidecar immediately.
      await engine.writeBatch('db', [point('m.two', timestamp + 3)]);
      assert.equal(await engine.metricCount('db'), 2);
      assert.deepEqual((JSON.parse(readFileSync(sidecar, 'utf8')) as { metrics: string[] }).metrics, [
        'm.one',
        'm.two',
      ]);
    } finally {
      await engine.close();
    }
  });
});
