// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Offline day reblock (`reblockDatabase`, `rtdbctl reblock`): dry-run planning, block re-splitting,
 * point/query parity after the rewrite, WAL/backfill-day skipping and CLI output parity.
 */

import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { runCli } from '../packages/cli/src/index.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import {
  dateNumberFromTimestamp,
  formatBackfillSegmentFileName,
  formatDateFolderName,
  formatWalFileName,
} from '../packages/core/src/format.ts';
import { reblockDatabase } from '../packages/core/src/reblock.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import type { WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-reblock-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

/** Seed five separate engine sessions (five segments / five blocks) of one metric on the same day */
async function seedFragmentedDay(dataDir: string, base: number): Promise<void> {
  for (let session = 0; session < 5; session += 1) {
    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    try {
      const points: WritePoint[] = [];
      for (let index = 0; index < 1000; index += 1) {
        points.push({
          metricName: 'm.block',
          timestamp: base + session * 1_000_000 + index * 1000,
          value: session * 1000 + index,
        });
      }
      await engine.writeBatch('plant', points);
    } finally {
      await engine.close();
    }
  }
}

describe('reblock: offline day rewrite', () => {
  it('dry run measures the reencoded output without touching data files', async () => {
    const dataDir = nextDir();
    const base = new Date(2026, 0, 12, 1, 0, 0).getTime();
    const day = dateNumberFromTimestamp(base);
    await seedFragmentedDay(dataDir, base);
    const dayDirectory = join(dataDir, 'plant', formatDateFolderName(day));
    const segmentPath = join(dayDirectory, `${formatDateFolderName(day)}-001.seg`);
    const segmentBefore = readFileSync(segmentPath);

    const summary = reblockDatabase(dataDir, 'plant', { apply: false, targetPoints: 4096 });
    assert.equal(summary.dryRun, true);
    assert.equal(summary.dateNumber, null);
    assert.equal(summary.targetPoints, 4096);
    assert.equal(summary.scannedDays, 1);
    assert.equal(summary.scannedSegments, 5);
    assert.equal(summary.scannedBlocks, 5);
    assert.equal(summary.scannedPoints, 5000);
    assert.equal(summary.writtenSegments, 1);
    assert.equal(summary.writtenBlocks, 2);
    assert.deepEqual(summary.rewrittenDays, [day]);
    assert.deepEqual(summary.skippedDays, []);
    assert.equal(summary.afterBytes > 0, true);
    assert.equal(summary.savedBytes, summary.beforeBytes - summary.afterBytes);
    assert.deepEqual(readFileSync(segmentPath), segmentBefore, 'dry run must not modify segment bytes');
  });

  it('apply rewrites segments into target-size blocks, preserves points and refreshes metadata', async () => {
    const dataDir = nextDir();
    const base = new Date(2026, 0, 12, 1, 0, 0).getTime();
    const day = dateNumberFromTimestamp(base);
    await seedFragmentedDay(dataDir, base);
    const walDay = 20260501;
    const walDirectory = join(dataDir, 'plant', formatDateFolderName(walDay));
    mkdirSync(walDirectory, { recursive: true });
    writeFileSync(join(walDirectory, formatWalFileName(walDay)), Buffer.from('pending'));
    const bfillDay = 20260502;
    const bfillDirectory = join(dataDir, 'plant', formatDateFolderName(bfillDay));
    mkdirSync(bfillDirectory, { recursive: true });
    writeFileSync(join(bfillDirectory, formatBackfillSegmentFileName(bfillDay)), Buffer.alloc(0));

    const applied = reblockDatabase(dataDir, 'plant', { apply: true, targetPoints: 4096 });
    assert.equal(applied.dryRun, false);
    assert.deepEqual(applied.rewrittenDays, [day]);
    assert.deepEqual(applied.skippedDays, [walDay, bfillDay]);
    assert.equal(applied.writtenSegments, 1);
    assert.equal(applied.writtenBlocks, 2);

    const dayDirectory = join(dataDir, 'plant', formatDateFolderName(day));
    const store = new SegmentStore({ dataDir });
    const reader = new SegmentReader({ store });
    const sequences = store.listSegmentSequences('plant', day);
    assert.equal(sequences.length, 1);
    const inspection = reader.inspectSegment('plant', day, sequences[0]);
    assert.ok(inspection !== null);
    assert.equal(inspection.entries.length, 2);
    assert.equal(inspection.entries[0].pointCount, 4096);
    assert.equal(inspection.entries[1].pointCount, 904);
    assert.equal(
      existsSync(join(dayDirectory, `${formatDateFolderName(day)}-001.seg.reblock-old`)),
      false,
      'rewrite must not leave backup files',
    );
    store.close();

    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    try {
      const series = await reopened.queryRange('plant', 'm.block', {
        start: base,
        end: base + 5_000_000,
      });
      assert.equal(series.points.length, 5000);
      assert.equal(series.points[0].value, 0);
      assert.equal(series.points[4999].value, 4999);
      for (let index = 0; index < series.points.length; index += 1) {
        const session = Math.floor(index / 1000);
        const within = index % 1000;
        assert.equal(series.points[index].value, session * 1000 + within);
      }
    } finally {
      await reopened.close();
    }
  });

  it('CLI reports the same JSON contract for dry run and apply', async () => {
    const dataDir = nextDir();
    const base = new Date(2026, 0, 12, 1, 0, 0).getTime();
    await seedFragmentedDay(dataDir, base);
    const run = async (argv: string[]): Promise<{ code: number; lines: string[]; errors: string[] }> => {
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
    const planned = await run(['reblock', 'plant', '--data-dir', dataDir, '--json']);
    assert.equal(planned.code, 0);
    assert.deepEqual(planned.errors, []);
    const plannedPayload = JSON.parse(planned.lines.join('\n'));
    assert.equal(plannedPayload.dryRun, true);
    assert.equal(plannedPayload.writtenBlocks, 1);
    assert.equal(plannedPayload.scannedPoints, 5000);

    const applied = await run([
      'reblock',
      'plant',
      '--data-dir',
      dataDir,
      '--apply',
      '--target-points',
      '4096',
      '--json',
    ]);
    assert.equal(applied.code, 0);
    assert.deepEqual(applied.errors, []);
    const appliedPayload = JSON.parse(applied.lines.join('\n'));
    assert.equal(appliedPayload.dryRun, false);
    assert.equal(appliedPayload.rewrittenDays.length, 1);
    assert.equal(appliedPayload.writtenSegments, 1);
    assert.equal(appliedPayload.writtenBlocks, 2);
  });
});
