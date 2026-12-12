// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import type { EngineOptions, WritePoint } from '../packages/core/src/types.ts';

interface EngineInternals {
  metricSnapshots: Map<string, { generation: number; names: Set<string> }>;
  bytesTodayCache: { dateNumber: number; atMs: number; value: number } | null;
}

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-stats-cache-'));

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function points(metricName: string, base: number, count: number, offset = 0): WritePoint[] {
  return Array.from({ length: count }, (_, index) => ({
    metricName,
    timestamp: base + offset + index * 1000,
    value: index + 1,
  }));
}

async function openEngine(dataDir: string, options: Omit<EngineOptions, 'dataDir'> = {}): Promise<RtdbEngine> {
  const engine = new RtdbEngine({ dataDir, ...options });
  await engine.open();
  return engine;
}

describe('stats caching', () => {
  it('reuses the metric-name set until a new metric appears and refreshes bytesToday on writes', async () => {
    const dataDir = join(rootDirectory, 'case-1');
    const engine = await openEngine(dataDir);
    const internals = engine as unknown as EngineInternals;
    const now = new Date();
    const base = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 9, 0, 0).getTime();

    try {
      await engine.writeBatch('alpha', points('m', base, 4096));
      let stats = await engine.stats();
      assert.equal(stats.metrics, 1);
      const firstSnapshot = internals.metricSnapshots.get('alpha');
      assert.ok(firstSnapshot !== undefined);
      assert.equal(firstSnapshot.generation, 1);
      assert.deepStrictEqual([...firstSnapshot.names], ['m']);
      assert.ok(internals.bytesTodayCache !== null);

      // More blocks of an existing metric do not invalidate the stats-only metric set.
      await engine.writeBatch('alpha', points('m', base, 4096, 4_096_000));
      stats = await engine.stats();
      assert.equal(stats.metrics, 1);
      assert.equal(internals.metricSnapshots.get('alpha'), firstSnapshot);

      // A cached byte total is reused between scrapes when nothing changed.
      const warmCache = internals.bytesTodayCache;
      await engine.stats();
      assert.equal(internals.bytesTodayCache, warmCache);

      // A new metric name invalidates the set; a write invalidates the byte total.
      await engine.writeBatch('alpha', points('other', base, 1));
      assert.equal(internals.bytesTodayCache, null);
      stats = await engine.stats();
      assert.equal(stats.metrics, 2);
      assert.notEqual(internals.metricSnapshots.get('alpha'), firstSnapshot);
      assert.equal(internals.metricSnapshots.get('alpha')?.generation, 2);

      // The public management API still returns full summaries, not the cached count.
      const summaries = await engine.listMetrics('alpha');
      assert.deepStrictEqual(
        summaries.map((summary) => summary.metricName),
        ['m', 'other'],
      );
    } finally {
      await engine.close();
    }
  });
});
