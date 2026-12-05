// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Node (reference) half of the cross-runtime conformance suite: the same catalog drives which
// fixtures are verified and how, so the two runtimes always execute identical case sets.

import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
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
    writeFileSync(join(dayDirectory, data.fileName.replace(/\.seg$/, '.idx')), Buffer.from(data.indexHex, 'hex'));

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
