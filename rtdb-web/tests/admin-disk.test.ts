// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Status dashboard disk monitoring helpers: only warning/critical states produce a banner and
 * each banner reports the threshold that was crossed.
 */

import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { resolveDiskAlert } from '../src/disk.ts';

const BASE_DISK = {
  path: '/home',
  totalBytes: 1000,
  usedBytes: 760,
  availableBytes: 240,
  usedPercent: 76,
  warnPercent: 70,
  criticalPercent: 80,
  state: 'ok' as const,
};

describe('admin: disk monitoring banner', () => {
  it('missing or null disk blocks produce no banner', () => {
    assert.equal(resolveDiskAlert(undefined), null);
    assert.equal(resolveDiskAlert(null), null);
  });

  it('healthy disks produce no banner', () => {
    assert.equal(resolveDiskAlert(BASE_DISK), null);
  });

  it('warning state reports the warning threshold', () => {
    assert.deepEqual(resolveDiskAlert({ ...BASE_DISK, state: 'warning' }), {
      level: 'warning',
      thresholdPercent: 70,
    });
  });

  it('critical state reports the critical threshold', () => {
    assert.deepEqual(
      resolveDiskAlert({ ...BASE_DISK, usedPercent: 86, usedBytes: 860, availableBytes: 140, state: 'critical' }),
      { level: 'critical', thresholdPercent: 80 },
    );
  });
});
