// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Disk low-watermark write guard (`write.minFreeBytes`): engine rejection with E_IO before any state
 * change, config normalization / mapping, and clamping.
 */

import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, rmSync, statfsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import { isRtdbError } from '../packages/core/src/errors.ts';
import { ENGINE_CLAMPS } from '../packages/core/src/types.ts';
import { loadServerConfig, toEngineOptions } from '../packages/server/src/config.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-minfree-'));
after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

let caseCounter = 0;
function nextDirectory(label: string): string {
  caseCounter += 1;
  const directory = join(rootDirectory, `${label}-${caseCounter}`);
  mkdirSync(directory, { recursive: true });
  return directory;
}

describe('write.minFreeBytes disk guard', () => {
  it('rejects a batch with E_IO before any state change while free space is below the threshold', async () => {
    const dataDir = nextDirectory('engine');
    const stats = statfsSync(dataDir);
    const availableBytes = Number(stats.bavail) * Number(stats.bsize);
    assert.ok(availableBytes < ENGINE_CLAMPS.minFreeBytes.max, 'test filesystem unexpectedly has over 1 PiB free');
    const minFreeBytes = Math.min(ENGINE_CLAMPS.minFreeBytes.max, availableBytes + 1024 * 1024);

    const engine = new RtdbEngine({ dataDir, minFreeBytes });
    await engine.open();
    try {
      await assert.rejects(
        () =>
          engine.writeBatch('guard', [
            { metricName: 'guard.metric', timestamp: Date.now(), value: 1.5 },
          ]),
        (error: unknown) =>
          isRtdbError(error) &&
          error.code === 'E_IO' &&
          error.message.includes('Insufficient free disk space'),
      );
      const report = await engine.stats();
      assert.equal(report.write.acceptedPoints, 0);
      assert.equal(report.write.bufferedPoints, 0);
      assert.equal(existsSync(join(dataDir, 'guard')), false);
    } finally {
      await engine.close();
    }

    // Reopening without the guard accepts a different value type on the same metric: the rejected batch
    // neither locked the metric type nor appended a WAL line.
    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    try {
      const result = await reopened.writeBatch('guard', [
        { metricName: 'guard.metric', timestamp: Date.now(), value: 'ok' },
      ]);
      assert.equal(result.accepted, 1);
    } finally {
      await reopened.close();
    }
  });

  it('config normalization clamps negative values to 0 and maps the option into the engine', () => {
    const defaults = loadServerConfig({ env: {}, overrides: {} });
    assert.equal(defaults.write.minFreeBytes, 0);
    assert.equal(toEngineOptions(defaults).minFreeBytes, 0);

    const configured = loadServerConfig({ env: {}, overrides: { write: { minFreeBytes: 123456 } } });
    assert.equal(configured.write.minFreeBytes, 123456);
    assert.equal(toEngineOptions(configured).minFreeBytes, 123456);

    const negative = loadServerConfig({ env: {}, overrides: { write: { minFreeBytes: -20 } } });
    assert.equal(negative.write.minFreeBytes, 0);
    assert.equal(toEngineOptions(negative).minFreeBytes, 0);
  });
});
