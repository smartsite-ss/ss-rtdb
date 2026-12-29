// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Scheduled rollup (`RtdbEngine.runRollup`): trailing completed windows are recomputed per tick and
 * written idempotently into the target database, numeric metrics only, metadata (label/unit/tags)
 * copied, source list normalized and the disabled path is a no-op.
 */

import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import { normalizeRollupOptions } from '../packages/core/src/rollup.ts';
import type { EngineOptions, WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-rollup-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

async function openEngine(options: Omit<EngineOptions, 'dataDir'> = {}): Promise<RtdbEngine> {
  caseCounter += 1;
  const engine = new RtdbEngine({ dataDir: join(rootDirectory, `case-${caseCounter}`), ...options });
  await engine.open();
  return engine;
}

/** Epoch-aligned base timestamp (multiple of 60 000 ms) */
const BASE = Date.UTC(2026, 11, 24, 0, 0, 0);

describe('rollup: scheduled downsampling into the summary database', () => {
  it('aggregates completed windows, skips non-numeric metrics and copies metadata', async () => {
    const engine = await openEngine({
      rollup: {
        enabled: true,
        targetDatabase: 'rollup_avg',
        windowMs: 60_000,
        intervalMs: 3_600_000,
        lookbackWindows: 2,
        aggregate: 'avg',
      },
    });
    try {
      const points: WritePoint[] = [
        { metricName: 'station.a.kwh', timestamp: BASE, value: 10 },
        { metricName: 'station.a.kwh', timestamp: BASE + 30_000, value: 20 },
        { metricName: 'station.a.kwh', timestamp: BASE + 60_000, value: 30 },
        { metricName: 'station.a.kwh', timestamp: BASE + 90_000, value: 40 },
        { metricName: 'station.a.count', timestamp: BASE, value: 1n },
        { metricName: 'station.a.count', timestamp: BASE + 60_000, value: 2n },
        { metricName: 'station.a.label', timestamp: BASE, value: 'idle' },
      ];
      await engine.writeBatch('plant', points);
      engine.updateMetricMetadata('plant', [
        { name: 'station.a.kwh', label: 'Energy', unit: 'kWh', tags: { site: 'A' } },
        { name: 'station.a.count', tags: { site: 'A' } },
      ]);

      const result = await engine.runRollup(BASE + 120_000);
      assert.equal(result.enabled, true);
      assert.equal(result.windowStart, BASE + 120_000);
      assert.equal(result.rangeStart, BASE);
      assert.deepEqual(result.sourceDatabases, ['plant']);
      assert.equal(result.metrics, 2);
      assert.equal(result.points, 4);
      assert.ok(result.accepted >= 1);

      const kwh = await engine.queryRange('rollup_avg', 'station.a.kwh', {
        start: BASE,
        end: BASE + 180_000,
      });
      assert.deepEqual(
        kwh.points.map((point) => [point.timestamp, point.value]),
        [
          [BASE, 20],
          [BASE + 60_000, 37.5],
        ],
      );

      const count = await engine.queryRange('rollup_avg', 'station.a.count', {
        start: BASE,
        end: BASE + 180_000,
      });
      assert.deepEqual(
        count.points.map((point) => [point.timestamp, point.value]),
        [
          [BASE, 1.5],
          [BASE + 60_000, 2],
        ],
      );

      // String metrics are not aggregated (and the non-numeric label is absent from the target).
      const targetMetrics = (await engine.listMetrics('rollup_avg')).map((summary) => summary.metricName);
      assert.deepEqual(targetMetrics, ['station.a.count', 'station.a.kwh']);

      // Metadata (label / unit / tags) follows the source metric.
      const metadata = engine.listMetricMetadata('rollup_avg');
      const kwhMetadata = metadata.find((entry) => entry.name === 'station.a.kwh');
      assert.equal(kwhMetadata?.label, 'Energy');
      assert.equal(kwhMetadata?.unit, 'kWh');
      assert.deepEqual(kwhMetadata?.tags, { site: 'A' });

      // A repeated tick recomputes the same windows idempotently (no extra points).
      const repeated = await engine.runRollup(BASE + 120_000);
      assert.equal(repeated.points, 4);
      const after = await engine.queryRange('rollup_avg', 'station.a.kwh', {
        start: BASE,
        end: BASE + 180_000,
      });
      assert.equal(after.points.length, 2);
    } finally {
      await engine.close();
    }
  });

  it('uses explicit sources (target excluded) and returns a zero result when disabled', async () => {
    const disabled = await openEngine();
    try {
      const result = await disabled.runRollup(BASE);
      assert.equal(result.enabled, false);
      assert.equal(result.points, 0);
      assert.deepEqual(result.sourceDatabases, []);
    } finally {
      await disabled.close();
    }

    const engine = await openEngine({
      rollup: {
        enabled: true,
        targetDatabase: 'summary',
        sourceDatabases: ['alpha', 'beta', 'summary', 'alpha'],
        windowMs: 60_000,
        intervalMs: 3_600_000,
        lookbackWindows: 1,
        aggregate: 'sum',
      },
    });
    try {
      await engine.writeBatch('alpha', [
        { metricName: 'm', timestamp: BASE, value: 1.5 },
        { metricName: 'm', timestamp: BASE + 20_000, value: 2.5 },
      ]);
      await engine.writeBatch('beta', [{ metricName: 'm', timestamp: BASE, value: 7 }]);
      await engine.writeBatch('gamma', [{ metricName: 'm', timestamp: BASE, value: 9 }]);

      const result = await engine.runRollup(BASE + 60_000);
      assert.deepEqual(result.sourceDatabases, ['alpha', 'beta']);
      assert.equal(result.points, 2);
      const alpha = await engine.queryRange('summary', 'm', { start: BASE, end: BASE + 60_000 });
      assert.equal(alpha.points.length, 1);
      assert.equal(alpha.points[0].timestamp, BASE);
      assert.equal(alpha.points[0].value, 4);
    } finally {
      await engine.close();
    }
  });

  it('normalizes rollup options leniently', () => {
    const defaults = normalizeRollupOptions(undefined);
    assert.equal(defaults.enabled, false);
    assert.equal(defaults.targetDatabase, 'rollup');
    assert.deepEqual(defaults.sourceDatabases, []);
    assert.equal(defaults.windowMs, 60_000);
    assert.equal(defaults.intervalMs, 60_000);
    assert.equal(defaults.lookbackWindows, 3);
    assert.equal(defaults.aggregate, 'avg');

    const normalized = normalizeRollupOptions({
      enabled: true,
      targetDatabase: 'bad name!',
      sourceDatabases: ['a', 'a', 'bad name', 'rollup', 'b'],
      windowMs: 10,
      intervalMs: 9_999_999_999,
      lookbackWindows: 0,
      aggregate: 'median' as never,
    });
    assert.equal(normalized.targetDatabase, 'rollup');
    assert.deepEqual(normalized.sourceDatabases, ['a', 'b']);
    assert.equal(normalized.windowMs, 1_000);
    assert.equal(normalized.intervalMs, 3_600_000);
    assert.equal(normalized.lookbackWindows, 3);
    assert.equal(normalized.aggregate, 'avg');
  });
});
