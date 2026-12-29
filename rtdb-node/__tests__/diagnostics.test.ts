// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Read-only storage diagnostics: block-level layout summary over a local data root
 * (diagnoseDataRoot / `rtdbctl diagnose`), including corrupt-file tolerance and database filtering.
 */

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import { diagnoseDataRoot } from '../packages/core/src/diagnostics.ts';
import type { WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-diagnostics-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function createWorkDir(): string {
  caseCounter += 1;
  const directory = join(rootDirectory, `case-${caseCounter}`);
  mkdirSync(directory, { recursive: true });
  return directory;
}

function makePoints(metricName: string, count: number, base: number): WritePoint[] {
  const points: WritePoint[] = [];
  for (let index = 0; index < count; index += 1) {
    points.push({ metricName, timestamp: base + index * 1000, value: index * 0.5 });
  }
  return points;
}

describe('diagnoseDataRoot', () => {
  it('summarizes blocks, flags and codecs of a written database', async () => {
    const dataDir = createWorkDir();
    const engine = new RtdbEngine({ dataDir, blockTargetPoints: 4096, blockMinPoints: 1024, flushIntervalMs: 60_000 });
    await engine.open();
    const base = Date.UTC(2026, 11, 20, 8, 0, 0);
    await engine.writeBatch('plant', makePoints('station01.kwh', 5000, base));
    await engine.writeBatch('plant', [
      { metricName: 'station01.status', timestamp: base, value: 'on' },
    ]);
    await engine.close();

    const report = diagnoseDataRoot(dataDir);
    assert.equal(report.dataDir, dataDir);
    assert.equal(report.databases.length, 1);
    assert.equal(report.databases[0].database, 'plant');
    assert.equal(report.databases[0].days.length, 1);

    const totals = report.totals;
    assert.equal(totals.points, 5001);
    assert.equal(totals.corruptSegments, 0);
    assert.equal(totals.segments, totals.sealedSegments + totals.unsealedSegments);
    assert.ok(totals.blocks >= 2, `expected at least two blocks, got ${totals.blocks}`);
    assert.ok(totals.avgPointsPerBlock > 0);
    assert.equal(totals.receivedTimeBlocks, totals.blocks);
    assert.equal(totals.qualityBlocks, 0);
    assert.equal(totals.backfillBlocks, 0);
    assert.equal(totals.segmentBytes, report.databases[0].days[0].segmentBytes);
    assert.ok(totals.blockBytes > 0 && totals.blockBytes <= totals.segmentBytes);
    assert.ok(totals.blockHeaderBytes > 0);
    assert.ok(totals.indexMirrorBytes > 0);
    assert.deepEqual(Object.keys(totals.timestampCodecs), ['1']);
    const valueCodecTotal = Object.values(totals.valueCodecs).reduce((sum, count) => sum + count, 0);
    assert.equal(valueCodecTotal, totals.blocks);
    assert.ok(report.databases[0].days[0].day > 0);
  });

  it('filters by database and tolerates corrupt segment files', async () => {
    const dataDir = createWorkDir();
    const engine = new RtdbEngine({ dataDir, blockTargetPoints: 4096, blockMinPoints: 1024 });
    await engine.open();
    const base = Date.UTC(2026, 11, 21, 0, 0, 0);
    await engine.writeBatch('alpha', makePoints('a.counter', 100, base));
    await engine.writeBatch('beta', makePoints('b.counter', 100, base));
    await engine.close();

    const filtered = diagnoseDataRoot(dataDir, 'alpha');
    assert.deepEqual(filtered.databases.map((item) => item.database), ['alpha']);
    assert.equal(filtered.totals.points, 100);

    const missing = diagnoseDataRoot(dataDir, 'does_not_exist');
    assert.equal(missing.databases.length, 0);
    assert.equal(missing.totals.segments, 0);
    assert.equal(missing.totals.blockHeaderRatio, 0);

    const brokenDay = join(dataDir, 'broken', '20261222');
    mkdirSync(brokenDay, { recursive: true });
    writeFileSync(join(brokenDay, '20261222-001.seg'), Buffer.from('not a segment'));
    const withBroken = diagnoseDataRoot(dataDir, 'broken');
    assert.equal(withBroken.totals.segments, 0);
    assert.equal(withBroken.totals.corruptSegments, 1);
    assert.equal(withBroken.totals.points, 0);
  });

  it('omits the receive-time window when receivedTime is disabled', async () => {
    const dataDir = createWorkDir();
    const base = Date.UTC(2026, 11, 23, 0, 0, 0);
    const engine = new RtdbEngine({
      dataDir,
      blockTargetPoints: 4096,
      blockMinPoints: 1024,
      flushIntervalMs: 60_000,
      receivedTime: false,
    });
    await engine.open();
    await engine.writeBatch('plain', makePoints('p.counter', 5000, base));
    await engine.close();

    const report = diagnoseDataRoot(dataDir, 'plain');
    assert.ok(report.totals.blocks >= 1);
    assert.equal(report.totals.receivedTimeBlocks, 0);
    assert.equal(report.totals.points, 5000);

    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    const series = await reopened.queryRange('plain', 'p.counter', { start: base, end: base + 5000 * 1000 });
    assert.equal(series.points.length, 5000);
    assert.equal(series.received, undefined);
    await reopened.close();
  });
});
