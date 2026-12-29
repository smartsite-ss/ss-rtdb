// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Metric aliases (`aliases.json`, §9.3.3 read-side type migration): canonical encoding/validation,
 * transitive resolution and cycle handling, read redirection across every query primitive and
 * `hasMetric`, range-backup inclusion and the offline `rtdbctl alias` command.
 */

import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { runCli } from '../packages/cli/src/index.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import { dateNumberFromTimestamp } from '../packages/core/src/format.ts';
import {
  METRIC_ALIASES_FILE_NAME,
  METRIC_ALIASES_VERSION,
  encodeMetricAliasesFile,
  hasMetricAliasCycle,
  metricAliasesFilePath,
  readMetricAliases,
  resolveMetricAlias,
  validateMetricAliasesRecord,
  writeMetricAliases,
} from '../packages/core/src/metric-alias.ts';
import type { WritePoint } from '../packages/core/src/types.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-metric-alias-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

async function runCliCaptured(argv: readonly string[]): Promise<{ code: number; lines: string[]; errors: string[] }> {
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
}

const BASE = Date.UTC(2026, 11, 24, 0, 0, 0);

describe('metric aliases: file format and resolution', () => {
  it('encodes canonically and validates version, database and non-empty names', () => {
    const encoded = encodeMetricAliasesFile({
      version: METRIC_ALIASES_VERSION,
      database: 'plant',
      aliases: { 'b.metric': 'target.b', 'a.metric': 'target.a' },
    });
    assert.equal(
      encoded,
      '{"version":1,"database":"plant","aliases":{"a.metric":"target.a","b.metric":"target.b"}}\n',
    );

    assert.notEqual(validateMetricAliasesRecord(JSON.parse(encoded), 'plant'), null);
    assert.equal(validateMetricAliasesRecord(JSON.parse(encoded), 'other'), null);
    assert.equal(validateMetricAliasesRecord({ version: 2, database: 'plant', aliases: {} }, 'plant'), null);
    assert.equal(
      validateMetricAliasesRecord({ version: 1, database: 'plant', aliases: { same: 'same' } }, 'plant'),
      null,
    );
    assert.equal(
      validateMetricAliasesRecord({ version: 1, database: 'plant', aliases: { old: '' } }, 'plant'),
      null,
    );
    assert.equal(
      validateMetricAliasesRecord({ version: 1, database: 'plant', aliases: { ['x'.repeat(513)]: 't' } }, 'plant'),
      null,
    );
  });

  it('round-trips through disk and invalid files read as null', () => {
    const directory = nextDir();
    mkdirSync(directory, { recursive: true });
    const record = {
      version: METRIC_ALIASES_VERSION,
      database: 'plant',
      aliases: { 'old.metric': 'new.metric' },
    };
    assert.equal(writeMetricAliases(directory, record), true);
    assert.deepEqual(readMetricAliases(directory, 'plant'), record);

    writeFileSync(metricAliasesFilePath(directory), '{"version":1,"database":"plant","aliases":{"a":"a"}}\n');
    assert.equal(readMetricAliases(directory, 'plant'), null);
  });

  it('resolves transitively, leaves cycles and over-long chains unresolved and detects cycles', () => {
    assert.equal(resolveMetricAlias({ a: 'b', b: 'c' }, 'a'), 'c');
    assert.equal(resolveMetricAlias({ a: 'b', b: 'c' }, 'b'), 'c');
    assert.equal(resolveMetricAlias({ a: 'b', b: 'c' }, 'x'), 'x');
    assert.equal(resolveMetricAlias({ a: 'b', b: 'a' }, 'a'), 'a');
    assert.equal(resolveMetricAlias({ x: 'a', a: 'b', b: 'a' }, 'x'), 'x');

    const longChain: Record<string, string> = {};
    for (let index = 0; index < 20; index += 1) longChain[`m${index}`] = `m${index + 1}`;
    assert.equal(resolveMetricAlias(longChain, 'm0'), 'm0');
    assert.equal(resolveMetricAlias(longChain, 'm10'), 'm20');

    assert.equal(hasMetricAliasCycle({ a: 'b', b: 'c' }), false);
    assert.equal(hasMetricAliasCycle({ a: 'b', b: 'a' }), true);
    assert.equal(hasMetricAliasCycle({ x: 'a', a: 'b', b: 'a' }), true);
  });
});

describe('metric aliases: engine read redirection', () => {
  it('redirects every query primitive and hasMetric to the alias target', async () => {
    const dataDir = nextDir();
    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    const points: WritePoint[] = [
      { metricName: 'station.kwh.v2', timestamp: BASE, value: 10 },
      { metricName: 'station.kwh.v2', timestamp: BASE + 1000, value: 20 },
      { metricName: 'station.kwh.v2', timestamp: BASE + 2000, value: 30 },
    ];
    await engine.writeBatch('plant', points);
    await engine.close();

    const record = {
      version: METRIC_ALIASES_VERSION,
      database: 'plant',
      aliases: { 'station.kwh.v1': 'station.kwh.mid', 'station.kwh.mid': 'station.kwh.v2' },
    };
    assert.equal(writeMetricAliases(join(dataDir, 'plant'), record), true);

    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    try {
        assert.equal(reopened.resolveMetricAlias('plant', 'station.kwh.v1'), 'station.kwh.v2');
        assert.equal(await reopened.hasMetric('plant', 'station.kwh.v1'), true);
        assert.equal(await reopened.hasMetric('plant', 'station.kwh.v9'), false);

        const range = await reopened.queryRange('plant', 'station.kwh.v1', {
          start: BASE,
          end: BASE + 2000,
        });
        assert.equal(range.metricName, 'station.kwh.v1');
        assert.deepEqual(
          range.points.map((point) => [point.timestamp, point.value]),
          [
            [BASE, 10],
            [BASE + 1000, 20],
            [BASE + 2000, 30],
          ],
        );

        const last = await reopened.queryLast('plant', 'station.kwh.v1');
        assert.equal(last?.value, 30);
        const lastMany = await reopened.queryLastMany('plant', ['station.kwh.v1', 'missing.metric']);
        assert.equal(lastMany[0]?.value, 30);
        assert.equal(lastMany[1], null);

        assert.equal(
          await reopened.queryCount('plant', 'station.kwh.v1', { start: BASE, end: BASE + 2000 }),
          3,
        );
        assert.equal(
          await reopened.queryCount('plant', 'station.kwh.v1', {
            start: BASE,
            end: BASE + 2000,
            exact: true,
          }),
          3,
        );

        const aliasAggregate = await reopened.queryAggregate('plant', 'station.kwh.v1', {
          start: BASE,
          end: BASE + 2000,
          type: 'max',
          windowMs: 1000,
        });
        const targetAggregate = await reopened.queryAggregate('plant', 'station.kwh.v2', {
          start: BASE,
          end: BASE + 2000,
          type: 'max',
          windowMs: 1000,
        });
        assert.deepEqual(
          aliasAggregate.map((window) => [window.start, window.value]),
          targetAggregate.map((window) => [window.start, window.value]),
        );
        assert.ok(aliasAggregate.some((window) => window.value === 30));

        const aliasAt = await reopened.queryAt('plant', 'station.kwh.v1', {
          timestamps: [BASE + 500, BASE + 1500],
          mode: 'linear',
        });
        assert.equal(aliasAt[0].value, 15);
        assert.equal(aliasAt[0].state, 'interpolated');
        assert.equal(aliasAt[1].value, 25);

        const backupRoot = nextDir();
        const dayNumber = dateNumberFromTimestamp(BASE);
        const backup = await reopened.backup('plant', backupRoot, {
          startDay: dayNumber,
          endDay: dayNumber,
        });
        assert.equal(backup.partial, true);
        assert.equal(
          existsSync(join(backup.targetDirectory, METRIC_ALIASES_FILE_NAME)),
          true,
        );
        assert.deepEqual(readMetricAliases(backup.targetDirectory, 'plant'), record);
    } finally {
      await reopened.close();
    }
  });

  it('leaves the requested name untouched when the alias file forms a cycle', async () => {
    const dataDir = nextDir();
    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    await engine.writeBatch('plant', [
      { metricName: 'a.metric', timestamp: BASE, value: 1 },
      { metricName: 'b.metric', timestamp: BASE, value: 2 },
    ]);
    await engine.close();
    writeFileSync(
      metricAliasesFilePath(join(dataDir, 'plant')),
      encodeMetricAliasesFile({
        version: METRIC_ALIASES_VERSION,
        database: 'plant',
        aliases: { 'a.metric': 'b.metric', 'b.metric': 'a.metric' },
      }),
    );
    const reopened = new RtdbEngine({ dataDir });
    await reopened.open();
    try {
      assert.equal(reopened.resolveMetricAlias('plant', 'a.metric'), 'a.metric');
      const range = await reopened.queryRange('plant', 'a.metric', { start: BASE, end: BASE });
      assert.equal(range.points[0]?.value, 1);
    } finally {
      await reopened.close();
    }
  });
});

describe('metric aliases: rtdbctl alias command', () => {
  it('lists, sets and removes aliases offline and rejects cycles', async () => {
    const dataDir = nextDir();
    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    try {
      await engine.writeBatch('plant', [{ metricName: 'new.metric', timestamp: BASE, value: 1 }]);
    } finally {
      await engine.close();
    }

    const emptyList = await runCliCaptured(['alias', 'plant', '--data-dir', dataDir, '--json']);
    assert.equal(emptyList.code, 0);
    assert.deepEqual(JSON.parse(emptyList.lines.join('\n')), { database: 'plant', aliases: {} });

    const setFirst = await runCliCaptured([
      'alias',
      'plant',
      'old.metric',
      'mid.metric',
      '--data-dir',
      dataDir,
      '--json',
    ]);
    assert.equal(setFirst.code, 0);
    assert.deepEqual(JSON.parse(setFirst.lines.join('\n')), {
      database: 'plant',
      old: 'old.metric',
      new: 'mid.metric',
      aliases: { 'old.metric': 'mid.metric' },
    });

    const setSecond = await runCliCaptured([
      'alias',
      'plant',
      'mid.metric',
      'new.metric',
      '--data-dir',
      dataDir,
      '--json',
    ]);
    assert.equal(setSecond.code, 0);
    assert.equal(
      existsSync(join(dataDir, 'plant', 'aliases.json')),
      true,
    );

    const cycle = await runCliCaptured([
      'alias',
      'plant',
      'new.metric',
      'old.metric',
      '--data-dir',
      dataDir,
    ]);
    assert.equal(cycle.code, 1);
    assert.ok(cycle.errors.some((line) => line.includes('cycle')));

    const listed = await runCliCaptured(['alias', 'plant', '--data-dir', dataDir, '--json']);
    assert.equal(listed.code, 0);
    assert.deepEqual(JSON.parse(listed.lines.join('\n')).aliases, {
      'mid.metric': 'new.metric',
      'old.metric': 'mid.metric',
    });

    const removed = await runCliCaptured([
      'alias',
      'plant',
      '--remove',
      'old.metric',
      '--data-dir',
      dataDir,
      '--json',
    ]);
    assert.equal(removed.code, 0);
    const removedPayload = JSON.parse(removed.lines.join('\n'));
    assert.equal(removedPayload.removed, true);
    assert.deepEqual(removedPayload.aliases, { 'mid.metric': 'new.metric' });

    const missing = await runCliCaptured(['alias', 'ghost', '--data-dir', dataDir]);
    assert.equal(missing.code, 1);
    assert.ok(missing.errors.some((line) => line.includes('E_DB_NOT_FOUND')));
  });
});
