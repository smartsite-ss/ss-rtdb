// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Cross-runtime gate: read the artifacts written by the Go implementation and decode them with the
 * reference Node implementation.
 *
 *   - `rtdb-go/rtdbcore/store/testdata/go-written.json`     segment + `.idx` bytes written by `store.WriteSegments`
 *   - `rtdb-go/rtdbcore/wal/testdata/go-written.json`       WAL file written by `wal.Log.Append`
 *   - `rtdb-go/rtdbcore/store/testdata/go-written-day-metrics.json`  day metric inventory sidecar written by `store.LoadDayMetrics`
 *   - `rtdb-go/rtdbcore/store/testdata/go-written-database-metrics.json`  database-level `metrics.json` written by `store.RefreshDatabaseMetrics`
 *   - `rtdb-go/rtdbserver/auth/testdata/go-hash.json`       scrypt password hash produced by `auth.HashPassword`
 *
 * The Go tests regenerate those files with `RTDB_GO_UPDATE_GOLDEN=1 go test ./...`; this script is the
 * "Go writes -> Node reads" half of the compatibility gate (the other half is the Go test that decodes
 * `spec/fixtures/segment/basic.json`).
 *
 * Usage (from `rtdb-node/`): `node scripts/check-go-fixtures.ts`
 */

import { mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  computeDatabaseMetricsFingerprint,
  encodeDatabaseMetricsFile,
  readValidDatabaseMetricsFile,
  refreshDatabaseMetrics,
} from '../packages/core/src/database-metrics.ts';
import { encodeDayMetricsFile, loadDayMetrics } from '../packages/core/src/day-metrics.ts';
import { DATABASE_METRICS_FILE_NAME } from '../packages/core/src/format.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';

import { readWalFileEntries } from '../packages/core/src/wal.ts';
import { verifyPasswordHash } from '../packages/server/src/auth.ts';

const scriptDirectory = dirname(fileURLToPath(import.meta.url));
const repositoryRoot = resolve(scriptDirectory, '..', '..');
const segmentFixturePath = join(repositoryRoot, 'rtdb-go', 'rtdbcore', 'store', 'testdata', 'go-written.json');
const walFixturePath = join(repositoryRoot, 'rtdb-go', 'rtdbcore', 'wal', 'testdata', 'go-written.json');
const dayMetricsFixturePath = join(
  repositoryRoot,
  'rtdb-go',
  'rtdbcore',
  'store',
  'testdata',
  'go-written-day-metrics.json',
);
const databaseMetricsFixturePath = join(
  repositoryRoot,
  'rtdb-go',
  'rtdbcore',
  'store',
  'testdata',
  'go-written-database-metrics.json',
);
const hashFixturePath = join(repositoryRoot, 'rtdb-go', 'rtdbserver', 'auth', 'testdata', 'go-hash.json');

interface GoldenPoint {
  t: number;
  v: number | string | boolean;
  q?: number;
}

interface GoldenMetric {
  metricName: string;
  valueType: number;
  points: GoldenPoint[];
  receivedWindow?: { min: number; max: number };
}

interface GoldenSegment {
  database: string;
  fileName: string;
  date: number;
  createdAt: number;
  headerFlags: number;
  fileBytes: number;
  indexBytes: number;
  fileHex: string;
  indexHex: string;
  expectedPoints: GoldenMetric[];
}

interface GoldenHash {
  password: string;
  encoded: string;
}

interface GoldenWalEntry {
  metricName: string;
  t: number;
  v: number | string | boolean;
  q?: number;
}

interface GoldenWal {
  database: string;
  dateNumber: number;
  fileName: string;
  fileBytes: number;
  contentHex: string;
  entries: GoldenWalEntry[];
}

interface GoldenDayMetricsSegment {
  fileName: string;
  mtimeMs: number;
  fileBytes: number;
  fileHex: string;
  indexHex: string;
}

interface GoldenDayMetrics {
  database: string;
  dateNumber: number;
  fileName: string;
  metrics: string[];
  fingerprint: string;
  sidecarJson: string;
  sidecarHex: string;
  segments: GoldenDayMetricsSegment[];
}

interface GoldenDatabaseMetricsDay extends GoldenDayMetrics {
  dateNumber: number;
  sidecarFileName: string;
  sidecarJson: string;
  sidecarHex: string;
  fingerprint: string;
  metrics: string[];
}

interface GoldenDatabaseMetrics {
  database: string;
  fileName: string;
  fileBytes: number;
  fileJson: string;
  fileHex: string;
  days: GoldenDatabaseMetricsDay[];
  metrics: string[];
  fingerprint: string;
}

const problems: string[] = [];

function fail(message: string): void {
  problems.push(message);
}

function readJson<T>(path: string): T {
  try {
    return JSON.parse(readFileSync(path, 'utf8')) as T;
  } catch (error) {
    throw new Error(
      `cannot read ${path}: ${error instanceof Error ? error.message : String(error)}; ` +
        'run RTDB_GO_UPDATE_GOLDEN=1 go test ./... in rtdb-go first',
    );
  }
}

/** Compare the value with the type-aware expectation (i64 crosses JSON as a decimal string). */
function valueMatches(valueType: number, expected: number | string | boolean, actual: number | bigint | string | boolean): boolean {
  if (valueType === 2) {
    return typeof actual === 'bigint' ? actual === BigInt(String(expected)) : false;
  }
  if (typeof actual === 'number' && typeof expected === 'number') {
    return Object.is(actual, expected) || actual === expected;
  }
  return actual === expected;
}

function checkSegment(): number {
  const golden = readJson<GoldenSegment>(segmentFixturePath);
  const fileBytes = Buffer.from(golden.fileHex, 'hex');
  const indexBytes = Buffer.from(golden.indexHex, 'hex');
  if (fileBytes.length !== golden.fileBytes) {
    fail(`segment fixture: fileHex has ${fileBytes.length} bytes, header claims ${golden.fileBytes}`);
  }
  if (indexBytes.length !== golden.indexBytes) {
    fail(`segment fixture: indexHex has ${indexBytes.length} bytes, header claims ${golden.indexBytes}`);
  }

  const dataDirectory = mkdtempSync(join(tmpdir(), 'rtdb-go-gate-'));
  let decodedPoints = 0;
  try {
    const dayDirectory = join(dataDirectory, golden.database, String(golden.date).padStart(8, '0'));
    mkdirSync(dayDirectory, { recursive: true });
    const segmentPath = join(dayDirectory, golden.fileName);
    writeFileSync(segmentPath, fileBytes);
    writeFileSync(segmentPath.replace(/\.seg$/, '.idx'), indexBytes);

    const store = new SegmentStore({ dataDir: dataDirectory });
    const reader = new SegmentReader({ store });
    const descriptors = reader.listSegments(golden.database);
    if (descriptors.length !== 1) {
      fail(`segment fixture: Node listed ${descriptors.length} segments, want 1`);
    } else if (!descriptors[0].sealed) {
      fail('segment fixture: Node did not accept the Go-written footer');
    }

    for (const metric of golden.expectedPoints) {
      const timestamps = metric.points.map((point) => point.t);
      const start = Math.min(...timestamps);
      const end = Math.max(...timestamps);
      const received = { valueType: null, receivedMin: 0, receivedMax: 0 };
      const actual = [
        ...reader.iterateMetricPoints(golden.database, metric.metricName, { start, end }, received),
      ];
      if (actual.length !== metric.points.length) {
        fail(`${metric.metricName}: Node decoded ${actual.length} points, want ${metric.points.length}`);
        continue;
      }
      for (let index = 0; index < metric.points.length; index += 1) {
        const expected = metric.points[index];
        const point = actual[index];
        const label = `${metric.metricName}[${index}]`;
        if (point.timestamp !== expected.t) {
          fail(`${label}: timestamp = ${point.timestamp}, want ${expected.t}`);
        }
        if (!valueMatches(metric.valueType, expected.v, point.value)) {
          fail(`${label}: value = ${String(point.value)}, want ${String(expected.v)}`);
        }
        if ((point.quality ?? 0) !== (expected.q ?? 0)) {
          fail(`${label}: quality = ${point.quality ?? 0}, want ${expected.q ?? 0}`);
        }
        decodedPoints += 1;
      }
      if (metric.receivedWindow) {
        if (
          received.receivedMin !== metric.receivedWindow.min ||
          received.receivedMax !== metric.receivedWindow.max
        ) {
          fail(
            `${metric.metricName}: receive window = ${received.receivedMin}..${received.receivedMax}, ` +
              `want ${metric.receivedWindow.min}..${metric.receivedWindow.max}`,
          );
        }
      }
    }
  } finally {
    rmSync(dataDirectory, { recursive: true, force: true });
  }
  return decodedPoints;
}

function checkWal(): number {
  const golden = readJson<GoldenWal>(walFixturePath);
  const bytes = Buffer.from(golden.contentHex, 'hex');
  if (bytes.length !== golden.fileBytes) {
    fail(`wal fixture: contentHex has ${bytes.length} bytes, metadata claims ${golden.fileBytes}`);
  }

  const dataDirectory = mkdtempSync(join(tmpdir(), 'rtdb-go-wal-'));
  try {
    const dayDirectory = join(dataDirectory, golden.database, String(golden.dateNumber).padStart(8, '0'));
    mkdirSync(dayDirectory, { recursive: true });
    const walPath = join(dayDirectory, golden.fileName);
    writeFileSync(walPath, bytes);

    const report = readWalFileEntries(walPath, golden.dateNumber);
    if (report.discardedTailBytes !== 0) {
      fail(`wal fixture: Node reported ${report.discardedTailBytes} discarded tail bytes, want 0`);
    }
    if (report.entries.length !== golden.entries.length) {
      fail(`wal fixture: Node parsed ${report.entries.length} entries, want ${golden.entries.length}`);
      return report.entries.length;
    }
    for (let index = 0; index < golden.entries.length; index += 1) {
      const expected = golden.entries[index];
      const entry = report.entries[index];
      const label = `wal[${index}]`;
      if (entry.metricName !== expected.metricName) {
        fail(`${label}: metric = ${entry.metricName}, want ${expected.metricName}`);
      }
      if (entry.timestamp !== expected.t) {
        fail(`${label}: timestamp = ${entry.timestamp}, want ${expected.t}`);
      }
      if (!walValueMatches(expected.v, entry.value)) {
        fail(`${label}: value = ${String(entry.value)}, want ${String(expected.v)}`);
      }
      if (entry.quality !== (expected.q ?? 0)) {
        fail(`${label}: quality = ${entry.quality}, want ${expected.q ?? 0}`);
      }
    }
    return report.entries.length;
  } finally {
    rmSync(dataDirectory, { recursive: true, force: true });
  }
}

/** i64 crosses JSON as decimal text and arrives from the reference reader as a bigint. */
function walValueMatches(expected: number | string | boolean, actual: number | bigint | string | boolean): boolean {
  if (typeof actual === 'bigint') {
    return typeof expected === 'string' && actual === BigInt(expected);
  }
  if (typeof actual === 'number' && typeof expected === 'number') {
    return Object.is(actual, expected) || actual === expected;
  }
  return actual === expected;
}

function checkPasswordHash(): void {
  const golden = readJson<GoldenHash>(hashFixturePath);
  if (!verifyPasswordHash(golden.password, golden.encoded)) {
    fail('auth fixture: the reference verifier rejected the Go-written scrypt hash');
  }
  if (verifyPasswordHash(`${golden.password}-wrong`, golden.encoded)) {
    fail('auth fixture: the reference verifier accepted a wrong password');
  }
}

/** Read the Go-written day metric sidecar as-is, then rebuild it from the Go-written segments. */
function checkDayMetrics(): number {
  const golden = readJson<GoldenDayMetrics>(dayMetricsFixturePath);
  const dataDir = mkdtempSync(join(tmpdir(), 'rtdb-go-day-metrics-'));
  try {
    const dayDirectory = join(dataDir, golden.database, String(golden.dateNumber).padStart(8, '0'));
    mkdirSync(dayDirectory, { recursive: true });
    for (const segment of golden.segments) {
      const fileBytes = Buffer.from(segment.fileHex, 'hex');
      const indexBytes = Buffer.from(segment.indexHex, 'hex');
      if (fileBytes.length !== segment.fileBytes) {
        fail(
          `day metrics fixture: ${segment.fileName} has ${fileBytes.length} bytes, header claims ${segment.fileBytes}`,
        );
      }
      const segmentPath = join(dayDirectory, segment.fileName);
      writeFileSync(segmentPath, fileBytes);
      writeFileSync(segmentPath.replace(/\.seg$/, '.idx'), indexBytes);
      const when = new Date(segment.mtimeMs);
      utimesSync(segmentPath, when, when);
    }
    const sidecarPath = join(dayDirectory, golden.fileName);
    const sidecarBytes = Buffer.from(golden.sidecarHex, 'hex');
    if (sidecarBytes.toString('utf8') !== golden.sidecarJson) {
      fail('day metrics fixture: sidecarHex does not decode to sidecarJson');
    }
    writeFileSync(sidecarPath, sidecarBytes);

    const store = new SegmentStore({ dataDir });
    try {
      const reader = new SegmentReader({ store });
      const reused = loadDayMetrics({
        store,
        reader,
        database: golden.database,
        dateNumber: golden.dateNumber,
        persist: false,
      });
      if (reused.rebuilt || reused.persisted) {
        fail(`day metrics fixture: Node rebuilt the Go-written sidecar (rebuilt=${reused.rebuilt})`);
      }
      if (reused.fingerprint !== golden.fingerprint) {
        fail(`day metrics fixture: Node fingerprint = ${reused.fingerprint}, want ${golden.fingerprint}`);
      }
      if (JSON.stringify(reused.metrics) !== JSON.stringify(golden.metrics)) {
        fail(`day metrics fixture: Node read metrics ${JSON.stringify(reused.metrics)}, want ${JSON.stringify(golden.metrics)}`);
      }
      const encoded = encodeDayMetricsFile({
        version: 1,
        day: golden.dateNumber,
        fingerprint: reused.fingerprint,
        metrics: reused.metrics,
      });
      if (encoded !== golden.sidecarJson) {
        fail('day metrics fixture: Node encoding of the Go-written sidecar differs');
      }

      rmSync(sidecarPath);
      const rebuilt = loadDayMetrics({
        store,
        reader,
        database: golden.database,
        dateNumber: golden.dateNumber,
        persist: true,
      });
      if (!rebuilt.rebuilt || !rebuilt.persisted) {
        fail(`day metrics fixture: Node did not rebuild the sidecar (rebuilt=${rebuilt.rebuilt}, persisted=${rebuilt.persisted})`);
      }
      if (rebuilt.fingerprint !== golden.fingerprint) {
        fail(`day metrics fixture: rebuilt fingerprint = ${rebuilt.fingerprint}, want ${golden.fingerprint}`);
      }
      if (JSON.stringify(rebuilt.metrics) !== JSON.stringify(golden.metrics)) {
        fail(
          `day metrics fixture: rebuilt metrics ${JSON.stringify(rebuilt.metrics)}, want ${JSON.stringify(golden.metrics)}`,
        );
      }
      if (readFileSync(sidecarPath, 'utf8') !== golden.sidecarJson) {
        fail('day metrics fixture: Node rebuilt sidecar bytes differ from the Go-written sidecar');
      }
    } finally {
      store.close();
    }
  } finally {
    rmSync(dataDir, { recursive: true, force: true });
  }
  return golden.segments.length;
}

/** Read the Go-written database-level metrics.json as-is, then rebuild it from the Go-written days. */
function checkDatabaseMetrics(): number {
  const golden = readJson<GoldenDatabaseMetrics>(databaseMetricsFixturePath);
  const bytes = Buffer.from(golden.fileHex, 'hex');
  if (bytes.length !== golden.fileBytes) {
    fail(`database metrics fixture: fileHex has ${bytes.length} bytes, header claims ${golden.fileBytes}`);
  }
  if (bytes.toString('utf8') !== golden.fileJson) {
    fail('database metrics fixture: fileHex does not decode to fileJson');
  }
  if (golden.fileName !== DATABASE_METRICS_FILE_NAME) {
    fail(`database metrics fixture: fileName = ${golden.fileName}, want ${DATABASE_METRICS_FILE_NAME}`);
  }

  const dataDir = mkdtempSync(join(tmpdir(), 'rtdb-go-database-metrics-'));
  try {
    const dayDirectoryOf = (dateNumber: number): string =>
      join(dataDir, golden.database, String(dateNumber).padStart(8, '0'));
    const sidecarPathOf = (day: GoldenDatabaseMetricsDay): string =>
      join(dayDirectoryOf(day.dateNumber), day.sidecarFileName);

    for (const day of golden.days) {
      const dayDirectory = dayDirectoryOf(day.dateNumber);
      mkdirSync(dayDirectory, { recursive: true });
      for (const segment of day.segments) {
        const segmentBytes = Buffer.from(segment.fileHex, 'hex');
        const indexBytes = Buffer.from(segment.indexHex, 'hex');
        if (segmentBytes.length !== segment.fileBytes) {
          fail(
            `database metrics fixture: ${segment.fileName} has ${segmentBytes.length} bytes, header claims ${segment.fileBytes}`,
          );
        }
        const segmentPath = join(dayDirectory, segment.fileName);
        writeFileSync(segmentPath, segmentBytes);
        writeFileSync(segmentPath.replace(/\.seg$/, '.idx'), indexBytes);
        const when = new Date(segment.mtimeMs);
        utimesSync(segmentPath, when, when);
      }
      const sidecarBytes = Buffer.from(day.sidecarHex, 'hex');
      if (sidecarBytes.toString('utf8') !== day.sidecarJson) {
        fail(`database metrics fixture: sidecarHex of day ${day.dateNumber} does not decode to sidecarJson`);
      }
      writeFileSync(sidecarPathOf(day), sidecarBytes);
    }

    const metricsPath = join(dataDir, golden.database, DATABASE_METRICS_FILE_NAME);
    writeFileSync(metricsPath, bytes);
    const store = new SegmentStore({ dataDir });
    try {
      const reader = new SegmentReader({ store });
      const record = readValidDatabaseMetricsFile(join(dataDir, golden.database), golden.database);
      if (record === null) {
        fail('database metrics fixture: Node rejected the Go-written metrics.json');
      } else {
        const expectedDayEntries = [...golden.days]
          .sort((left, right) => left.dateNumber - right.dateNumber)
          .map((day) => ({ day: day.dateNumber, fingerprint: day.fingerprint }));
        if (JSON.stringify(record.days) !== JSON.stringify(expectedDayEntries)) {
          fail(`database metrics fixture: Node read days ${JSON.stringify(record.days)}, want ${JSON.stringify(expectedDayEntries)}`);
        }
        if (JSON.stringify(record.metrics) !== JSON.stringify(golden.metrics)) {
          fail(`database metrics fixture: Node read metrics ${JSON.stringify(record.metrics)}, want ${JSON.stringify(golden.metrics)}`);
        }
        if (record.fingerprint !== golden.fingerprint) {
          fail(`database metrics fixture: Node fingerprint = ${record.fingerprint}, want ${golden.fingerprint}`);
        }
        if (computeDatabaseMetricsFingerprint(record.days, record.metricInfo) !== record.fingerprint) {
          fail('database metrics fixture: Node recomputed fingerprint differs from the document');
        }
        if (encodeDatabaseMetricsFile(record) !== golden.fileJson) {
          fail('database metrics fixture: Node encoding of the Go-written document differs');
        }
      }

      // Removing only metrics.json must reproduce the same bytes from the Go-written day sidecars.
      rmSync(metricsPath);
      const fromSidecars = refreshDatabaseMetrics({ store, reader, database: golden.database, excludedDays: new Set() });
      if (fromSidecars.rebuiltDays.length !== 0) {
        fail(`database metrics fixture: valid sidecars were rebuilt: ${fromSidecars.rebuiltDays.join(', ')}`);
      }
      if (readFileSync(metricsPath, 'utf8') !== golden.fileJson) {
        fail('database metrics fixture: rebuilding from Go sidecars produced different bytes');
      }

      // Removing the sidecars too must still reconstruct the database-level file from the segments.
      for (const day of golden.days) rmSync(sidecarPathOf(day));
      rmSync(metricsPath);
      const fromSegments = refreshDatabaseMetrics({ store, reader, database: golden.database, excludedDays: new Set() });
      const expectedDays = [...golden.days].sort((left, right) => left.dateNumber - right.dateNumber).map((day) => day.dateNumber);
      if (JSON.stringify(fromSegments.rebuiltDays) !== JSON.stringify(expectedDays)) {
        fail(`database metrics fixture: rebuilt days = ${fromSegments.rebuiltDays.join(', ')}, want ${expectedDays.join(', ')}`);
      }
      if (readFileSync(metricsPath, 'utf8') !== golden.fileJson) {
        fail('database metrics fixture: rebuilding from Go segments produced different bytes');
      }
      for (const day of golden.days) {
        if (readFileSync(sidecarPathOf(day), 'utf8') !== day.sidecarJson) {
          fail(`database metrics fixture: rebuilt sidecar of day ${day.dateNumber} differs`);
        }
      }
    } finally {
      store.close();
    }
  } finally {
    rmSync(dataDir, { recursive: true, force: true });
  }
  return golden.days.length;
}

function main(): number {
  const decodedPoints = checkSegment();
  const walEntries = checkWal();
  checkDayMetrics();
  const databaseMetricsDays = checkDatabaseMetrics();
  checkPasswordHash();
  if (problems.length > 0) {
    for (const problem of problems) {
      console.error(`  FAIL ${problem}`);
    }
    console.error(`check-go-fixtures: ${problems.length} problem(s)`);
    return 1;
  }
  console.log(
    `check-go-fixtures: OK (1 Go-written segment with ${decodedPoints} points, ` +
      `${walEntries} Go-written WAL entries, 1 Go-written day metric sidecar, ` +
      `${databaseMetricsDays} Go-written database metric days, 1 Go-written scrypt hash verified)`,
  );
  return 0;
}

try {
  process.exitCode = main();
} catch (error) {
  console.error(`check-go-fixtures: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
}
