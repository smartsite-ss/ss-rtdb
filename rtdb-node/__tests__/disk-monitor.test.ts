// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Disk monitoring unit tests: threshold classification (defaults 70 / 80) and filesystem measurement
 * used by `GET /api/v1/status` (`disk` block) and `/metrics` (`rtdb_disk_*` families).
 */

import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { after, describe, it } from 'node:test';

import { SERVER_CONFIG_DEFAULTS } from '../packages/server/src/config.ts';
import { classifyDiskState, measureDiskUsage } from '../packages/server/src/disk-usage.ts';

const tempRoot = mkdtempSync(join(tmpdir(), 'ss-rtdb-disk-'));
after(() => rmSync(tempRoot, { recursive: true, force: true }));

describe('server: disk monitoring', () => {
  it('classifyDiskState: thresholds are inclusive and critical wins over warning', () => {
    assert.equal(classifyDiskState(0, 70, 80), 'ok');
    assert.equal(classifyDiskState(69.99, 70, 80), 'ok');
    assert.equal(classifyDiskState(70, 70, 80), 'warning');
    assert.equal(classifyDiskState(79.99, 70, 80), 'warning');
    assert.equal(classifyDiskState(80, 70, 80), 'critical');
    assert.equal(classifyDiskState(100, 70, 80), 'critical');
    // Custom thresholds (including the inverted ordering: critical is evaluated first).
    assert.equal(classifyDiskState(50, 40, 60), 'warning');
    assert.equal(classifyDiskState(60, 40, 60), 'critical');
    assert.equal(classifyDiskState(50, 60, 40), 'critical');
    assert.equal(classifyDiskState(30, 60, 40), 'ok');
  });

  it('measureDiskUsage reports the data-root filesystem with configured thresholds', () => {
    const monitor = SERVER_CONFIG_DEFAULTS.monitor;
    const snapshot = measureDiskUsage({ dataDir: tempRoot, monitor });
    assert.ok(snapshot !== null);
    assert.equal(snapshot.path, resolve(tempRoot));
    assert.ok(snapshot.totalBytes > 0);
    assert.ok(snapshot.usedBytes >= 0);
    assert.ok(snapshot.availableBytes >= 0);
    assert.ok(snapshot.usedPercent >= 0 && snapshot.usedPercent <= 100);
    assert.equal(snapshot.warnPercent, 70);
    assert.equal(snapshot.criticalPercent, 80);
    assert.equal(snapshot.state, classifyDiskState(snapshot.usedPercent, 70, 80));
  });

  it('measureDiskUsage measures monitor.diskPath (e.g. /home) instead of dataDir and returns null on failure', () => {
    const target = mkdtempSync(join(tempRoot, 'target-'));
    const snapshot = measureDiskUsage({
      dataDir: join(tempRoot, 'missing-data-root'),
      monitor: { diskPath: target, diskWarnPercent: 10, diskCriticalPercent: 20 },
    });
    assert.ok(snapshot !== null);
    assert.equal(snapshot.path, resolve(target));
    assert.equal(snapshot.warnPercent, 10);
    assert.equal(snapshot.criticalPercent, 20);

    const missing = measureDiskUsage({
      dataDir: tempRoot,
      monitor: { diskPath: join(tempRoot, 'does-not-exist'), diskWarnPercent: 70, diskCriticalPercent: 80 },
    });
    assert.equal(missing, null);
  });
});
