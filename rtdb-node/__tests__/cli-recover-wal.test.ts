// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * `rtdbctl repair --recover-wal` (offline): malformed WAL lines are salvaged only when the flag is given;
 * the default stays strict, and a repeat run is idempotent.
 */

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { parseArgv, runCli } from '../packages/cli/src/index.ts';
import type { CliIo } from '../packages/cli/src/index.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-cli-recover-'));
after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function captureIo(): { lines: string[]; errors: string[]; io: CliIo } {
  const lines: string[] = [];
  const errors: string[] = [];
  return { lines, errors, io: { stdout: (line) => lines.push(line), stderr: (line) => errors.push(line) } };
}

describe('rtdbctl repair --recover-wal', () => {
  it('parses the boolean switch without consuming the next token', () => {
    const parsed = parseArgv(['repair', 'demo', '--recover-wal', '--json']);
    assert.equal(parsed.command, 'repair');
    assert.deepEqual(parsed.positionals, ['demo']);
    assert.equal(parsed.flags['recover-wal'], true);
    assert.equal(parsed.flags.json, true);
  });

  it('salvages embedded records only when --recover-wal is passed', async () => {
    const dataDir = join(rootDirectory, 'data');
    const dayDirectory = join(dataDir, 'demo', '20261205');
    mkdirSync(dayDirectory, { recursive: true });
    writeFileSync(
      join(dayDirectory, '20261205.wal'),
      'junk{"m":"a","t":1,"v":1}junk-junk\n',
    );
    const env: NodeJS.ProcessEnv = { RTDB_DATA_DIR: dataDir };

    const strictIo = captureIo();
    const strictCode = await runCli(['repair', 'demo', '--json'], { io: strictIo.io, env });
    assert.equal(strictCode, 1);
    assert.ok(strictIo.errors.join('\n').includes('E_CORRUPT_SEGMENT'));

    const recoverIo = captureIo();
    const recoverCode = await runCli(['repair', 'demo', '--recover-wal', '--json'], {
      io: recoverIo.io,
      env,
    });
    assert.equal(recoverCode, 0, recoverIo.errors.join('\n'));
    const summary = JSON.parse(recoverIo.lines.join('\n')) as {
      recoveredWalEntries: number;
      discardedCorruptWalBytes: number;
      replayedEntryCount: number;
    };
    assert.equal(summary.recoveredWalEntries, 1);
    assert.equal(summary.replayedEntryCount, 1);
    assert.equal(summary.discardedCorruptWalBytes, Buffer.byteLength('junk') + Buffer.byteLength('junk-junk'));

    const secondIo = captureIo();
    const secondCode = await runCli(['repair', 'demo', '--recover-wal', '--json'], {
      io: secondIo.io,
      env,
    });
    assert.equal(secondCode, 0, secondIo.errors.join('\n'));
    const second = JSON.parse(secondIo.lines.join('\n')) as typeof summary;
    assert.equal(second.recoveredWalEntries, 0);
    assert.equal(second.discardedCorruptWalBytes, 0);
    assert.equal(second.replayedEntryCount, 1);
  });
});
