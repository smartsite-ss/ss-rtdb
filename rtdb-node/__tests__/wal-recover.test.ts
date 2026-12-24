// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Explicit offline WAL salvage (`recoverWalFile` / `recoverDataRoot({ recoverWal: true })`).
 * Covers glued records, garbage around a complete record, unrecoverable lines and the trailing half line.
 */

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync, readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { isRtdbError } from '../packages/core/src/errors.ts';
import { recoverDataRoot } from '../packages/core/src/recovery.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { readWalFileEntries, recoverWalFile, repairWalFileTail } from '../packages/core/src/wal.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-wal-recover-'));
after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

let caseCounter = 0;
function nextDataDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

describe('WAL salvage (--recover-wal)', () => {
  it('salvages glued and embedded records, drops corrupt bytes, rewrites atomically and is idempotent', () => {
    const directory = nextDataDir();
    mkdirSync(directory, { recursive: true });
    const walPath = join(directory, '20261205.wal');

    const valid = '{"m":"a","t":1,"v":1}\n';
    const glued =
      '{"m":"b","t":2,"v":2}{"m":"c","t":3,"v":"9007199254740993","vt":2,"q":7}\n';
    const garbagePrefix = 'garbage';
    const garbageSuffix = 'trailing';
    const wrapped = `${garbagePrefix}{"m":"d","t":4,"v":true}${garbageSuffix}\n`;
    const orphan = 'not json\n';
    const tail = '{"m":"tail","t":5';
    writeFileSync(walPath, valid + glued + wrapped + orphan + tail);

    assert.throws(
      () => readWalFileEntries(walPath, 20261205),
      (error: unknown) => isRtdbError(error) && error.code === 'E_CORRUPT_SEGMENT',
    );

    const report = recoverWalFile(walPath, 20261205);
    assert.equal(report.entries.length, 4);
    assert.equal(report.recoveredEntries, 3);
    assert.equal(
      report.discardedCorruptBytes,
      Buffer.byteLength(garbagePrefix) +
        Buffer.byteLength(garbageSuffix) +
        Buffer.byteLength(orphan.trim()),
    );
    assert.equal(report.discardedTailBytes, Buffer.byteLength(tail));
    assert.deepEqual(
      report.entries.map((entry) => entry.metricName),
      ['a', 'b', 'c', 'd'],
    );
    assert.equal(report.entries[2].value, 9007199254740993n);
    assert.equal(report.entries[2].quality, 7);
    assert.equal(report.validBytes, readFileSync(walPath).length);

    const repaired = readWalFileEntries(walPath, 20261205);
    assert.equal(repaired.entries.length, 4);
    repairWalFileTail(walPath, report.validBytes);
    const finalReport = readWalFileEntries(walPath, 20261205);
    assert.equal(finalReport.entries.length, 4);
    assert.equal(finalReport.discardedTailBytes, 0);

    const second = recoverWalFile(walPath, 20261205);
    assert.equal(second.recoveredEntries, 0);
    assert.equal(second.discardedCorruptBytes, 0);
    assert.equal(second.entries.length, 4);
  });

  it('leaves a clean WAL file byte-identical', () => {
    const directory = nextDataDir();
    mkdirSync(directory, { recursive: true });
    const walPath = join(directory, '20261205.wal');
    const content = '{"m":"a","t":1,"v":1}\n{"m":"b","t":2,"v":2.5}\n';
    const tail = '{"m":"half"';
    writeFileSync(walPath, content + tail);
    const before = readFileSync(walPath);

    const report = recoverWalFile(walPath, 20261205);
    assert.equal(report.entries.length, 2);
    assert.equal(report.recoveredEntries, 0);
    assert.equal(report.discardedCorruptBytes, 0);
    assert.equal(report.discardedTailBytes, Buffer.byteLength(tail));
    assert.equal(report.validBytes, Buffer.byteLength(content));
    assert.deepEqual(readFileSync(walPath), before);
  });

  it('recoverDataRoot with recoverWal salvages malformed lines while the default stays strict', () => {
    const dataDir = nextDataDir();
    const dayDirectory = join(dataDir, 'demo', '20261205');
    mkdirSync(dayDirectory, { recursive: true });
    const walPath = join(dayDirectory, '20261205.wal');
    writeFileSync(walPath, '{"m":"a","t":1,"v":1}\nnot-json{"m":"b","t":2,"v":2}garbage\n');

    const strictStore = new SegmentStore({ dataDir });
    try {
      assert.throws(
        () => recoverDataRoot({ store: strictStore, databases: ['demo'] }),
        (error: unknown) => isRtdbError(error) && error.code === 'E_CORRUPT_SEGMENT',
      );

      const report = recoverDataRoot({ store: strictStore, databases: ['demo'], recoverWal: true });
      assert.equal(report.replayedEntryCount, 2);
      assert.equal(report.recoveredWalEntryCount, 1);
      assert.equal(report.discardedCorruptWalBytes, Buffer.byteLength('not-json') + Buffer.byteLength('garbage'));
      const walFile = report.databases[0].walFiles[0];
      assert.equal(walFile.entryCount, 2);
      assert.equal(walFile.recoveredEntryCount, 1);
      assert.equal(walFile.discardedCorruptBytes, report.discardedCorruptWalBytes);
      assert.deepEqual(
        report.databases[0].replayedEntries.map((entry) => entry.metricName),
        ['a', 'b'],
      );

      const second = recoverDataRoot({ store: strictStore, databases: ['demo'] });
      assert.equal(second.replayedEntryCount, 2);
      assert.equal(second.recoveredWalEntryCount, 0);
      assert.equal(second.discardedCorruptWalBytes, 0);
      assert.equal(readFileSync(walPath, 'utf8'), '{"m":"a","t":1,"v":1}\n{"m":"b","t":2,"v":2}\n');
    } finally {
      strictStore.close();
    }
  });
});
