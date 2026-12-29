// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Offline fine-grained retention compaction (`compactDatabase`, `rtdbctl compact`, §9.3.4):
 * dry-run planning, partial block drops with segment/index rewrite, whole-segment/day deletion,
 * WAL-day skipping, unsealed segment rewrite and derived metadata refresh.
 */

import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, unlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { runCli } from '../packages/cli/src/index.ts';
import { compactDatabase } from '../packages/core/src/compaction.ts';
import { readValidDatabaseMetricsFile } from '../packages/core/src/database-metrics.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import {
  dateNumberFromTimestamp,
  formatDateFolderName,
  formatWalFileName,
} from '../packages/core/src/format.ts';
import { writeRetentionPolicyFile } from '../packages/core/src/retention.ts';
import type { WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-compaction-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

function timestampAtOffset(offset: number, hour = 10): number {
  const today = new Date();
  return new Date(today.getFullYear(), today.getMonth(), today.getDate() - offset, hour, 0, 0).getTime();
}

function dayNumberAtOffset(offset: number): number {
  const today = new Date();
  const shifted = new Date(today.getFullYear(), today.getMonth(), today.getDate() - offset, 12, 0, 0);
  return dateNumberFromTimestamp(shifted.getTime());
}

async function seedPoints(dataDir: string, points: readonly WritePoint[]): Promise<void> {
  const engine = new RtdbEngine({ dataDir });
  await engine.open();
  try {
    await engine.writeBatch('plant', [...points]);
  } finally {
    await engine.close();
  }
}

function seriesPoints(metricName: string, base: number, values: readonly number[]): WritePoint[] {
  return values.map((value, index) => ({
    metricName,
    timestamp: base + index * 1000,
    value,
  }));
}

describe('compaction: dry-run, partial drops, day deletion and WAL skip', () => {
  it('rewrites mixed segments, deletes fully expired days and leaves WAL days alone', async () => {
    const dataDir = nextDir();
    const dayFresh = dayNumberAtOffset(3);
    const dayMixed = dayNumberAtOffset(10);
    const dayAll = dayNumberAtOffset(30);
    const dayWal = dayNumberAtOffset(40);
    const freshBase = timestampAtOffset(3);
    const mixedBase = timestampAtOffset(10);
    const allBase = timestampAtOffset(30);

    await seedPoints(dataDir, [
      ...seriesPoints('temp.raw', freshBase, [1, 2]),
      ...seriesPoints('temp.raw', mixedBase, [1, 2, 3]),
      ...seriesPoints('keep.core', mixedBase, [10, 20, 30]),
      ...seriesPoints('temp.raw', allBase, [4, 5]),
    ]);
    writeRetentionPolicyFile(join(dataDir, 'plant'), 60, [{ prefix: 'temp.', retentionDays: 5 }]);
    const walDayDirectory = join(dataDir, 'plant', formatDateFolderName(dayWal));
    mkdirSync(walDayDirectory, { recursive: true });
    writeFileSync(join(walDayDirectory, formatWalFileName(dayWal)), Buffer.from('pending'));

    const mixedDirectory = join(dataDir, 'plant', formatDateFolderName(dayMixed));
    const mixedSegmentPath = join(mixedDirectory, `${formatDateFolderName(dayMixed)}-001.seg`);
    const mixedSegmentBefore = readFileSync(mixedSegmentPath);
    const nowMs = Date.now();

    const dryRun = compactDatabase(dataDir, 'plant', { expire: false, nowMs });
    assert.equal(dryRun.expire, false);
    assert.equal(dryRun.dryRun, true);
    assert.equal(dryRun.scannedDays, 4);
    assert.equal(dryRun.rewrittenSegments, 1);
    assert.equal(dryRun.deletedSegments, 1);
    assert.equal(dryRun.droppedBlocks, 2);
    assert.equal(dryRun.droppedPoints, 5);
    assert.deepEqual(dryRun.deletedDays, []);
    assert.deepEqual(dryRun.skippedDays, [dayWal]);
    assert.equal(dryRun.freedBytes, 0);
    assert.deepEqual(readFileSync(mixedSegmentPath), mixedSegmentBefore);
    assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(dayAll))), true);

    const restricted = compactDatabase(dataDir, 'plant', { expire: false, nowMs, dateNumber: dayAll });
    assert.equal(restricted.scannedDays, 1);
    assert.equal(restricted.droppedBlocks, 1);
    assert.equal(restricted.droppedPoints, 2);
    assert.equal(restricted.deletedSegments, 1);
    assert.equal(restricted.rewrittenSegments, 0);
    assert.deepEqual(restricted.deletedDays, []);

    const applied = compactDatabase(dataDir, 'plant', { expire: true, nowMs });
    assert.equal(applied.expire, true);
    assert.equal(applied.dryRun, false);
    assert.equal(applied.scannedDays, 4);
    assert.equal(applied.rewrittenSegments, 1);
    assert.equal(applied.deletedSegments, 1);
    assert.equal(applied.droppedBlocks, 2);
    assert.equal(applied.droppedPoints, 5);
    assert.deepEqual(applied.deletedDays, [dayAll]);
    assert.deepEqual(applied.skippedDays, [dayWal]);
    assert.ok(applied.freedBytes > 0);
    assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(dayAll))), false);
    assert.equal(existsSync(walDayDirectory), true);
    assert.equal(existsSync(mixedSegmentPath), true);

    const record = readValidDatabaseMetricsFile(join(dataDir, 'plant'), 'plant');
    assert.notEqual(record, null);
    assert.deepEqual(record?.metrics, ['keep.core', 'temp.raw']);
    assert.deepEqual(
      record?.days.map((entry) => entry.day),
      [dayMixed, dayFresh],
    );

    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    try {
      const mixedTemp = await reopened.queryRange('plant', 'temp.raw', {
        start: mixedBase,
        end: mixedBase + 2000,
      });
      assert.deepEqual(mixedTemp.points, []);
      const mixedKeep = await reopened.queryRange('plant', 'keep.core', {
        start: mixedBase,
        end: mixedBase + 2000,
      });
      assert.deepEqual(
        mixedKeep.points.map((point) => [point.timestamp, point.value]),
        [
          [mixedBase, 10],
          [mixedBase + 1000, 20],
          [mixedBase + 2000, 30],
        ],
      );
      const freshTemp = await reopened.queryRange('plant', 'temp.raw', {
        start: freshBase,
        end: freshBase + 1000,
      });
      assert.equal(freshTemp.points.length, 2);
    } finally {
      await reopened.close();
    }
  });
});

describe('compaction: unsealed segment rewrite', () => {
  it('rewrites an active (unsealed) segment without a footer and removes its index mirror', async () => {
    const dataDir = nextDir();
    const dayOld = dayNumberAtOffset(20);
    const base = timestampAtOffset(20);
    await seedPoints(dataDir, [
      ...seriesPoints('temp.raw', base, [1, 2, 3]),
      ...seriesPoints('keep.core', base, [7, 8, 9]),
    ]);
    writeRetentionPolicyFile(join(dataDir, 'plant'), 60, [{ prefix: 'temp.', retentionDays: 5 }]);

    const dayLabel = formatDateFolderName(dayOld);
    const dayDirectory = join(dataDir, 'plant', dayLabel);
    const segmentPath = join(dayDirectory, `${dayLabel}-001.seg`);
    const indexPath = join(dayDirectory, `${dayLabel}-001.idx`);
    const segmentBytes = readFileSync(segmentPath);
    const indexSize = statSync(indexPath).size;
    const footerStart = segmentBytes.length - indexSize - 16;
    writeFileSync(segmentPath, segmentBytes.subarray(0, footerStart));
    unlinkSync(indexPath);

    const summary = compactDatabase(dataDir, 'plant', { expire: true, nowMs: Date.now() });
    assert.equal(summary.rewrittenSegments, 1);
    assert.equal(summary.deletedSegments, 0);
    assert.equal(summary.droppedBlocks, 1);
    assert.equal(summary.droppedPoints, 3);
    assert.ok(summary.freedBytes > 0);
    assert.equal(existsSync(segmentPath), true);
    assert.equal(existsSync(indexPath), false);

    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    try {
      const temp = await reopened.queryRange('plant', 'temp.raw', { start: base, end: base + 2000 });
      assert.deepEqual(temp.points, []);
      const keep = await reopened.queryRange('plant', 'keep.core', { start: base, end: base + 2000 });
      assert.deepEqual(
        keep.points.map((point) => point.value),
        [7, 8, 9],
      );
    } finally {
      await reopened.close();
    }
  });
});

describe('compaction: rtdbctl compact command', () => {
  it('plans by default and deletes expired days with --expire', async () => {
    const dataDir = nextDir();
    const dayOld = dayNumberAtOffset(20);
    const base = timestampAtOffset(20);
    await seedPoints(dataDir, seriesPoints('temp.raw', base, [1, 2]));
    writeRetentionPolicyFile(join(dataDir, 'plant'), 60, [{ prefix: 'temp.', retentionDays: 5 }]);

    const run = async (
      argv: readonly string[],
    ): Promise<{ code: number; lines: string[]; errors: string[] }> => {
      const lines: string[] = [];
      const errors: string[] = [];
      const code = await runCli(argv, {
        io: {
          stdout: (line: string): void => {
            lines.push(line);
          },
          stderr: (line: string): void => {
            errors.push(line);
          },
        },
        env: {},
      });
      return { code, lines, errors };
    };

    const planned = await run(['compact', 'plant', '--data-dir', dataDir, '--json']);
    assert.equal(planned.code, 0);
    const plannedPayload = JSON.parse(planned.lines.join('\n'));
    assert.equal(plannedPayload.dryRun, true);
    assert.equal(plannedPayload.expire, false);
    assert.equal(plannedPayload.droppedBlocks, 1);
    assert.equal(plannedPayload.droppedPoints, 2);
    assert.equal(plannedPayload.deletedSegments, 1);
    assert.deepEqual(plannedPayload.deletedDays, []);
    assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(dayOld))), true);

    const applied = await run(['compact', 'plant', '--data-dir', dataDir, '--expire', '--json']);
    assert.equal(applied.code, 0);
    const appliedPayload = JSON.parse(applied.lines.join('\n'));
    assert.equal(appliedPayload.dryRun, false);
    assert.equal(appliedPayload.expire, true);
    assert.deepEqual(appliedPayload.deletedDays, [dayOld]);
    assert.ok(appliedPayload.freedBytes > 0);
    assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(dayOld))), false);
  });
});
