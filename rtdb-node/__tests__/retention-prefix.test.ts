// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Per-prefix fine-grained retention (§9.3.4): policy normalization/encoding/reading, effective-days
 * resolution, `retention.json` preservation across `setRetention` and online whole-day sweeping
 * (only when every metric in a day has expired; partial expiry requires offline compaction).
 */

import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import { dateNumberFromTimestamp, formatDateFolderName } from '../packages/core/src/format.ts';
import {
  effectiveRetentionDays,
  encodeRetentionPolicyFile,
  normalizeRetentionPrefixes,
  readRetentionPolicyFile,
  writeRetentionPolicyFile,
} from '../packages/core/src/retention.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-retention-prefix-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

function dayNumberAtOffset(offset: number): number {
  const today = new Date();
  const shifted = new Date(today.getFullYear(), today.getMonth(), today.getDate() - offset, 12, 0, 0);
  return dateNumberFromTimestamp(shifted.getTime());
}

function timestampAtOffset(offset: number, hour = 10): number {
  const today = new Date();
  return new Date(today.getFullYear(), today.getMonth(), today.getDate() - offset, hour, 0, 0).getTime();
}

describe('retention prefix policy: pure functions', () => {
  it('normalizes invalid entries, deduplicates keeping the last value and sorts by length then bytes', () => {
    const normalized = normalizeRetentionPrefixes([
      { prefix: 'a', retentionDays: 5 },
      { prefix: 'ab', retentionDays: 2 },
      { prefix: 'b', retentionDays: 1 },
      { prefix: 'a', retentionDays: 9 },
      { prefix: '', retentionDays: 1 },
      { prefix: 'x', retentionDays: 1.5 },
      { prefix: 'y', retentionDays: -3 },
      { prefix: 'z', retentionDays: 99999 },
      { prefix: 'w'.repeat(513), retentionDays: 1 },
    ]);
    assert.deepEqual(normalized, [
      { prefix: 'ab', retentionDays: 2 },
      { prefix: 'a', retentionDays: 9 },
      { prefix: 'b', retentionDays: 1 },
      { prefix: 'y', retentionDays: 0 },
      { prefix: 'z', retentionDays: 3650 },
    ]);
  });

  it('encodes, writes and reads retention.json with prefixes', () => {
    const directory = nextDir();
    mkdirSync(directory, { recursive: true });
    assert.equal(
      encodeRetentionPolicyFile(7, []),
      '{"retentionDays":7}\n',
    );
    assert.equal(
      encodeRetentionPolicyFile(7, [
        { prefix: 'm.', retentionDays: 3 },
        { prefix: 'a.', retentionDays: 1 },
      ]),
      '{"retentionDays":7,"prefixes":[{"prefix":"a.","retentionDays":1},{"prefix":"m.","retentionDays":3}]}\n',
    );
    writeRetentionPolicyFile(directory, 7, [
      { prefix: 'm.', retentionDays: 3 },
      { prefix: 'a.', retentionDays: 1 },
    ]);
    assert.equal(
      readFileSync(join(directory, 'retention.json'), 'utf8'),
      '{"retentionDays":7,"prefixes":[{"prefix":"a.","retentionDays":1},{"prefix":"m.","retentionDays":3}]}\n',
    );
    assert.deepEqual(readRetentionPolicyFile(directory), {
      retentionDays: 7,
      prefixes: [
        { prefix: 'a.', retentionDays: 1 },
        { prefix: 'm.', retentionDays: 3 },
      ],
    });

    writeFileSync(
      join(directory, 'retention.json'),
      '{"retentionDays":"bad","prefixes":[{"prefix":"m.","retentionDays":2},{"prefix":"","retentionDays":1}]}\n',
    );
    assert.deepEqual(readRetentionPolicyFile(directory), {
      retentionDays: null,
      prefixes: [{ prefix: 'm.', retentionDays: 2 }],
    });

    writeFileSync(join(directory, 'retention.json'), 'not-json');
    assert.equal(readRetentionPolicyFile(directory), null);
  });

  it('resolves the longest matching prefix, then policy retentionDays, then the fallback', () => {
    const policy = {
      retentionDays: 30,
      prefixes: [
        { prefix: 'plant.', retentionDays: 10 },
        { prefix: 'plant.temp.', retentionDays: 2 },
        { prefix: 'raw.', retentionDays: 0 },
      ],
    };
    assert.equal(effectiveRetentionDays(policy, 'plant.temp.a', 99), 2);
    assert.equal(effectiveRetentionDays(policy, 'plant.power', 99), 10);
    assert.equal(effectiveRetentionDays(policy, 'raw.a', 99), 0);
    assert.equal(effectiveRetentionDays(policy, 'other.metric', 99), 30);
    assert.equal(effectiveRetentionDays({ retentionDays: null, prefixes: policy.prefixes }, 'other.metric', 99), 99);
    assert.equal(effectiveRetentionDays(null, 'other.metric', 99), 99);
  });
});

describe('retention prefix policy: engine sweep and setRetention', () => {
  it('sweeps a day online only when every metric in it has expired under its own rule', async () => {
    const dataDir = nextDir();
    const allExpiredDay = dayNumberAtOffset(30);
    const partialDay = dayNumberAtOffset(10);
    const freshDay = dayNumberAtOffset(3);
    const seed = new RtdbEngine({ dataDir });
    await seed.open();
    try {
      await seed.writeBatch('plant', [
        { metricName: 'temp.raw', timestamp: timestampAtOffset(30), value: 1 },
        { metricName: 'temp.raw', timestamp: timestampAtOffset(10), value: 1 },
        { metricName: 'keep.core', timestamp: timestampAtOffset(10), value: 2 },
        { metricName: 'temp.raw', timestamp: timestampAtOffset(3), value: 1 },
      ]);
    } finally {
      await seed.close();
    }
    writeRetentionPolicyFile(join(dataDir, 'plant'), 60, [{ prefix: 'temp.', retentionDays: 5 }]);

    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    try {
      const results = await engine.runRetention();
      assert.equal(results.length, 1);
      assert.deepEqual(results[0].deletedDateNumbers, [allExpiredDay]);
      assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(allExpiredDay))), false);
      assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(partialDay))), true);
      assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(freshDay))), true);

      // setRetention rewrites retentionDays without dropping the prefix rules.
      await engine.setRetention('plant', 45);
      const policy = readRetentionPolicyFile(join(dataDir, 'plant'));
      assert.equal(policy?.retentionDays, 45);
      assert.deepEqual(policy?.prefixes, [{ prefix: 'temp.', retentionDays: 5 }]);
      const secondSweep = await engine.runRetention();
      assert.deepEqual(secondSweep[0].deletedDateNumbers, []);
      assert.equal(existsSync(join(dataDir, 'plant', formatDateFolderName(partialDay))), true);
    } finally {
      await engine.close();
    }
  });
});
