// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Cross-day queryAt regression suite: day-directory boundaries, empty-day gaps, cross-day backfill,
 * mixed-day unordered batches, i64 half-away-from-zero rounding and cross-day quality propagation.
 */

import assert from 'node:assert/strict';
import { mkdtempSync, readdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import type { EngineOptions, WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-cross-day-'));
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

function localTime(day: number, hour: number, minute = 0, second = 0): number {
  return new Date(2026, 0, day, hour, minute, second).getTime();
}

function writePoint(metricName: string, timestamp: number, value: WritePoint['value'], quality?: number): WritePoint {
  const point: WritePoint = { metricName, timestamp, value };
  if (quality !== undefined) point.quality = quality;
  return point;
}

const DAY1_LATE = localTime(10, 23, 0, 0);
const DAY2_MIDNIGHT = localTime(11, 0, 0, 0);
const DAY2_ONE = localTime(11, 1, 0, 0);
const DAY2_THIRTEEN = localTime(11, 13, 0, 0);
const DAY3_MIDNIGHT = localTime(12, 0, 0, 0);
const DAY3_ONE = localTime(12, 1, 0, 0);

describe('queryAt: cross-day semantics', () => {
  it('interpolates and holds values across midnight, day directories and empty-day gaps', async () => {
    const dataDir = createDataDir();
    const engine = await openEngine(dataDir);
    try {
      await engine.writeBatch('xday_main', [
        writePoint('m.xday.f64', DAY1_LATE, 10),
        writePoint('m.xday.f64', DAY2_MIDNIGHT, 20),
        writePoint('m.xday.f64', DAY2_ONE, 40),
        writePoint('m.xday.f64', DAY3_ONE, 100),
      ]);

      const series = await engine.queryRange('xday_main', 'm.xday.f64', {
        start: localTime(10, 0, 0, 0),
        end: DAY3_ONE,
      });
      assert.deepStrictEqual(
        series.points.map((point) => [point.timestamp, point.value]),
        [
          [DAY1_LATE, 10],
          [DAY2_MIDNIGHT, 20],
          [DAY2_ONE, 40],
          [DAY3_ONE, 100],
        ],
      );

      const linear = await engine.queryAt('xday_main', 'm.xday.f64', {
        timestamps: [
          localTime(10, 23, 30),
          DAY2_MIDNIGHT,
          localTime(11, 0, 30),
          DAY2_THIRTEEN,
          DAY3_MIDNIGHT,
          localTime(10, 22, 0),
          localTime(12, 2, 0),
        ],
        mode: 'linear',
      });
      assert.deepStrictEqual(
        linear.map((point) => [point.state, point.value, point.quality]),
        [
          ['interpolated', 15, 0x20],
          ['exact', 20, undefined],
          ['interpolated', 30, 0x20],
          ['interpolated', 70, 0x20],
          ['interpolated', 97.5, 0x20],
          ['extrapolated', 10, undefined],
          ['extrapolated', 100, undefined],
        ],
      );

      const step = await engine.queryAt('xday_main', 'm.xday.f64', {
        timestamps: [localTime(10, 22, 0), localTime(10, 23, 30), DAY2_MIDNIGHT, localTime(11, 0, 30), localTime(11, 22, 0)],
      });
      assert.deepStrictEqual(
        step.map((point) => [point.state, point.value]),
        [
          ['no-data', null],
          ['exact', 10],
          ['exact', 20],
          ['exact', 20],
          ['exact', 40],
        ],
      );
    } finally {
      await engine.close();
    }

    // Sparse metric spanning a missing-day gap: only the two endpoint day directories exist.
    const sparseDir = createDataDir();
    const sparse = await openEngine(sparseDir);
    try {
      await sparse.writeBatch('xday_sparse', [
        writePoint('m.sparse.mid', localTime(10, 12, 0), 0),
        writePoint('m.sparse.mid', localTime(14, 12, 0), 400),
      ]);
      const midpoint = localTime(12, 12, 0);
      const results = await sparse.queryAt('xday_sparse', 'm.sparse.mid', {
        timestamps: [midpoint],
        mode: 'linear',
      });
      assert.equal(results[0].state, 'interpolated');
      assert.equal(results[0].value, 200);
      const stepResult = await sparse.queryAt('xday_sparse', 'm.sparse.mid', { timestamps: [midpoint] });
      assert.deepStrictEqual([stepResult[0].state, stepResult[0].value], ['exact', 0]);
    } finally {
      await sparse.close();
    }
    const sparseDays = readdirSync(join(sparseDir, 'xday_sparse'))
      .filter((name) => /^\d{8}$/.test(name))
      .sort();
    assert.deepStrictEqual(sparseDays, ['20260110', '20260114']);
  });

  it('keeps cross-day backfill and mixed-day unordered batches visible before and after reopen', async () => {
    const dataDir = createDataDir();
    const engine = await openEngine(dataDir, { flushIntervalMs: 60_000 });
    let closed = false;
    try {
      const result = await engine.writeBatch('xday_backfill', [
        writePoint('m.backfill', DAY2_ONE, 40),
        writePoint('m.backfill', DAY1_LATE, 10),
        writePoint('m.backfill', localTime(11, 3, 0, 0), 60),
      ]);
      assert.equal(result.accepted, 3);
      const stats = await engine.stats();
      assert.equal(stats.write.backfilledPoints, 1, 'the earlier day-1 point is a backfill');

      const dayOne = await engine.queryRange('xday_backfill', 'm.backfill', {
        start: DAY1_LATE,
        end: DAY1_LATE,
      });
      assert.deepStrictEqual(dayOne.points, [{ timestamp: DAY1_LATE, value: 10 }]);
      const dayTwo = await engine.queryRange('xday_backfill', 'm.backfill', {
        start: DAY2_MIDNIGHT,
        end: localTime(11, 3, 0, 0),
      });
      assert.deepStrictEqual(
        dayTwo.points.map((point) => [point.timestamp, point.value]),
        [
          [DAY2_ONE, 40],
          [localTime(11, 3, 0, 0), 60],
        ],
      );
      const interpolated = await engine.queryAt('xday_backfill', 'm.backfill', {
        timestamps: [DAY2_MIDNIGHT],
        mode: 'linear',
      });
      assert.deepStrictEqual(
        [interpolated[0].state, interpolated[0].value],
        ['interpolated', 25],
      );

      await engine.close();
      closed = true;
      const reopened = await openEngine(dataDir, { flushIntervalMs: 60_000 });
      try {
        const reopenedDayOne = await reopened.queryRange('xday_backfill', 'm.backfill', {
          start: DAY1_LATE,
          end: DAY1_LATE,
        });
        assert.deepStrictEqual(reopenedDayOne.points, [{ timestamp: DAY1_LATE, value: 10 }]);
        const reopenedInterpolated = await reopened.queryAt('xday_backfill', 'm.backfill', {
          timestamps: [DAY2_MIDNIGHT],
          mode: 'linear',
        });
        assert.deepStrictEqual(
          [reopenedInterpolated[0].state, reopenedInterpolated[0].value],
          ['interpolated', 25],
        );
      } finally {
        await reopened.close();
      }
    } finally {
      if (!closed) await engine.close();
    }
    const days = readdirSync(join(dataDir, 'xday_backfill'))
      .filter((name) => /^\d{8}$/.test(name))
      .sort();
    assert.deepStrictEqual(days, ['20260110', '20260111']);
  });

  it('rounds negative i64 half ties away from zero and propagates cross-day quality', async () => {
    const engine = await openEngine(createDataDir());
    try {
      const beforeMidnight = localTime(10, 23, 59, 59);
      const afterMidnight = localTime(11, 0, 0, 1);
      await engine.writeBatch('xday_types', [
        writePoint('m.i64neg', beforeMidnight, -2n),
        writePoint('m.i64neg', afterMidnight, -1n),
        writePoint('m.i64pos', beforeMidnight, 1n),
        writePoint('m.i64pos', afterMidnight, 4n),
        writePoint('m.qc', DAY1_LATE, 10),
        writePoint('m.qc', DAY2_ONE, 40, 0x83),
      ]);

      const negative = await engine.queryAt('xday_types', 'm.i64neg', {
        timestamps: [DAY2_MIDNIGHT],
        mode: 'linear',
      });
      assert.equal(negative[0].value, -2n, '-1.5 must round away from zero');
      assert.equal(typeof negative[0].value, 'bigint');

      const positive = await engine.queryAt('xday_types', 'm.i64pos', {
        timestamps: [DAY2_MIDNIGHT],
        mode: 'linear',
      });
      assert.equal(positive[0].value, 3n, '2.5 must round away from zero');

      const quality = await engine.queryAt('xday_types', 'm.qc', {
        timestamps: [DAY2_MIDNIGHT],
        mode: 'linear',
      });
      assert.equal(quality[0].value, 25);
      assert.equal(quality[0].state, 'interpolated');
      assert.equal(quality[0].quality, 0xa3, 'worse severity 0x80 + Interpolated source 0x20 + reason 3');
    } finally {
      await engine.close();
    }
  });
});
