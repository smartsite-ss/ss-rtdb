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
 *   - `rtdb-go/rtdbserver/auth/testdata/go-hash.json`       scrypt password hash produced by `auth.HashPassword`
 *
 * The Go tests regenerate those files with `RTDB_GO_UPDATE_GOLDEN=1 go test ./...`; this script is the
 * "Go writes -> Node reads" half of the compatibility gate (the other half is the Go test that decodes
 * `spec/fixtures/segment/basic.json`).
 *
 * Usage (from `rtdb-node/`): `node scripts/check-go-fixtures.ts`
 */

import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';
import { readWalFileEntries } from '../packages/core/src/wal.ts';
import { verifyPasswordHash } from '../packages/server/src/auth.ts';

const scriptDirectory = dirname(fileURLToPath(import.meta.url));
const repositoryRoot = resolve(scriptDirectory, '..', '..');
const segmentFixturePath = join(repositoryRoot, 'rtdb-go', 'rtdbcore', 'store', 'testdata', 'go-written.json');
const walFixturePath = join(repositoryRoot, 'rtdb-go', 'rtdbcore', 'wal', 'testdata', 'go-written.json');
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

function main(): number {
  const decodedPoints = checkSegment();
  const walEntries = checkWal();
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
      `${walEntries} Go-written WAL entries, 1 Go-written scrypt hash verified)`,
  );
  return 0;
}

try {
  process.exitCode = main();
} catch (error) {
  console.error(`check-go-fixtures: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
}
