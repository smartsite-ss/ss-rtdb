// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * WAL append failure rollback: a short write / ENOSPC / fsync failure must leave no partial line and
 * no permanently incomplete batch, including when a batch touches two day files; a failed rollback
 * poisons the log so later appends never extend a file ending in a fragment.
 */

import assert from 'node:assert/strict';
import fs, { mkdtempSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { ERROR_CODE, isRtdbError } from '../packages/core/src/errors.ts';
import { dateNumberFromTimestamp } from '../packages/core/src/format.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import type { WritePoint } from '../packages/core/src/types.ts';
import { WriteAheadLog, readWalFileEntries } from '../packages/core/src/wal.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-wal-rollback-'));
let caseCounter = 0;

/** 2026-06-05 10:00:00 local time (a stable day-directory anchor) */
const DAY_TIMESTAMP = new Date(2026, 5, 5, 10, 0, 0).getTime();
const NEXT_DAY_TIMESTAMP = DAY_TIMESTAMP + 24 * 3600 * 1000;

/** The WAL module imports the default `node:fs` object so tests can patch its primitives. */
const mutableFs = fs as unknown as {
  writeSync: (...args: any[]) => number;
  fsyncSync: (...args: any[]) => void;
  truncateSync: (...args: any[]) => void;
};

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextStore(): SegmentStore {
  caseCounter += 1;
  return new SegmentStore({ dataDir: join(rootDirectory, `case-${caseCounter}`) });
}

function point(metricName: string, timestamp: number, value: number): WritePoint {
  return { metricName, timestamp, value };
}

function expectIoError(action: () => void): void {
  try {
    action();
  } catch (error) {
    assert.ok(isRtdbError(error), `expected RtdbError, got ${String(error)}`);
    assert.equal(error.code, ERROR_CODE.Io);
    return;
  }
  assert.fail('expected E_IO to be thrown');
}

describe('WAL append failure rollback', () => {
  it('rolls back a short write so the retry does not glue onto a fragment', () => {
    const store = nextStore();
    const wal = new WriteAheadLog({ store, database: 'db' });
    const originalWrite = mutableFs.writeSync;
    let calls = 0;
    mutableFs.writeSync = (fd: number, buffer: Uint8Array, offset = 0, length = buffer.length, position: number | null = null) => {
      calls += 1;
      if (calls === 1) {
        originalWrite(fd, buffer, offset, Math.min(8, length), position);
        throw new Error('no space left on device');
      }
      return originalWrite(fd, buffer, offset, length, position);
    };
    try {
      expectIoError(() => wal.append([point('m.failed', DAY_TIMESTAMP, 1.5)]));
    } finally {
      mutableFs.writeSync = originalWrite;
    }

    const dateNumber = dateNumberFromTimestamp(DAY_TIMESTAMP);
    const walPath = store.walFilePath('db', dateNumber);
    assert.equal(statSync(walPath).size, 0);
    assert.deepEqual(wal.outstandingBatchIds, []);

    wal.append([point('m.retry', DAY_TIMESTAMP, 2.5), point('m.retry', DAY_TIMESTAMP + 1000, 3.5)]);
    const report = readWalFileEntries(walPath, dateNumber);
    assert.equal(report.entries.length, 2);
    assert.equal(report.discardedTailBytes, 0);
    assert.equal(report.entries[0].metricName, 'm.retry');
    wal.close();
  });

  it('rolls back a failed group fsync and does not pin the safe point', () => {
    const store = nextStore();
    const wal = new WriteAheadLog({ store, database: 'db' });
    const dateNumber = dateNumberFromTimestamp(DAY_TIMESTAMP);
    const walPath = store.walFilePath('db', dateNumber);
    const first = wal.append([point('m.first', DAY_TIMESTAMP, 1)]);
    const sizeAfterFirst = statSync(walPath).size;

    const originalFsync = mutableFs.fsyncSync;
    mutableFs.fsyncSync = () => {
      throw new Error('input/output error');
    };
    try {
      expectIoError(() => wal.append([point('m.failed', DAY_TIMESTAMP + 1000, 2)]));
    } finally {
      mutableFs.fsyncSync = originalFsync;
    }
    assert.equal(statSync(walPath).size, sizeAfterFirst);
    assert.deepEqual(wal.outstandingBatchIds, [first.batchId]);

    const third = wal.append([point('m.third', DAY_TIMESTAMP + 2000, 3)]);
    wal.completeBatch(first.batchId);
    wal.completeBatch(third.batchId);
    const truncation = wal.commitSafePoint();
    assert.equal(truncation.remainingBytes, 0);
    wal.close();
  });

  it('rolls back every day file touched by a cross-midnight batch', () => {
    const store = nextStore();
    const wal = new WriteAheadLog({ store, database: 'db' });
    const originalWrite = mutableFs.writeSync;
    let calls = 0;
    mutableFs.writeSync = (fd: number, buffer: Uint8Array, offset = 0, length = buffer.length, position: number | null = null) => {
      calls += 1;
      if (calls === 2) {
        originalWrite(fd, buffer, offset, Math.min(5, length), position);
        throw new Error('no space left on device');
      }
      return originalWrite(fd, buffer, offset, length, position);
    };
    try {
      expectIoError(() =>
        wal.append([point('m.day1', DAY_TIMESTAMP, 1), point('m.day2', NEXT_DAY_TIMESTAMP, 2)]),
      );
    } finally {
      mutableFs.writeSync = originalWrite;
    }

    for (const dateNumber of [dateNumberFromTimestamp(DAY_TIMESTAMP), dateNumberFromTimestamp(NEXT_DAY_TIMESTAMP)]) {
      const walPath = store.walFilePath('db', dateNumber);
      assert.equal(statSync(walPath).size, 0);
      assert.equal(readWalFileEntries(walPath, dateNumber).entries.length, 0);
    }
    assert.equal(wal.pendingBytes, 0);
    assert.deepEqual(wal.outstandingBatchIds, []);
    wal.close();
  });

  it('poisons the log when the rollback itself fails', () => {
    const store = nextStore();
    const wal = new WriteAheadLog({ store, database: 'db' });
    const originalWrite = mutableFs.writeSync;
    const originalTruncate = mutableFs.truncateSync;
    mutableFs.writeSync = (fd: number, buffer: Uint8Array, offset = 0, length = buffer.length, position: number | null = null) => {
      originalWrite(fd, buffer, offset, Math.min(7, length), position);
      throw new Error('no space left on device');
    };
    mutableFs.truncateSync = () => {
      throw new Error('read-only file system');
    };
    try {
      expectIoError(() => wal.append([point('m.first', DAY_TIMESTAMP, 1)]));
    } finally {
      mutableFs.writeSync = originalWrite;
      mutableFs.truncateSync = originalTruncate;
    }

    const walPath = store.walFilePath('db', dateNumberFromTimestamp(DAY_TIMESTAMP));
    const sizeAfterFailure = statSync(walPath).size;
    assert.ok(sizeAfterFailure > 0);
    expectIoError(() => wal.append([point('m.second', DAY_TIMESTAMP + 1000, 2)]));
    assert.equal(statSync(walPath).size, sizeAfterFailure);
    wal.close();
  });
});
