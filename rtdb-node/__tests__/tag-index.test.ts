// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Persistent inverted tag index (`tag-index.json`, §9.3.1): canonical build/encoding/validation,
 * fingerprint-driven rebuild, metadata write hook, tag-only batch query selection and alias-aware
 * explicit-name tag filtering over HTTP.
 */

import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, unlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { RtdbEngine } from '../packages/core/src/engine.ts';
import {
  METRIC_ALIASES_VERSION,
  encodeMetricAliasesFile,
  metricAliasesFilePath,
} from '../packages/core/src/metric-alias.ts';
import {
  TAG_INDEX_FILE_NAME,
  TAG_INDEX_VERSION,
  buildTagIndex,
  encodeTagIndexFile,
  queryTagIndex,
  readValidTagIndexFile,
  tagIndexFilePath,
  validateTagIndexRecord,
} from '../packages/core/src/tag-index.ts';
import type { DatabaseMetricsFileRecord } from '../packages/core/src/database-metrics.ts';
import { loadServerConfig } from '../packages/server/src/config.ts';
import { Logger } from '../packages/server/src/logger.ts';
import { RtdbServer } from '../packages/server/src/server.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-tag-index-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextDir(): string {
  caseCounter += 1;
  return join(rootDirectory, `case-${caseCounter}`);
}

function sampleRecord(database: string, fingerprint: string): DatabaseMetricsFileRecord {
  const metrics = ['m.a', 'm.b', 'm.c'];
  return {
    version: 2,
    database,
    days: [],
    metrics,
    metricInfo: [
      { name: 'm.a', valueType: 1, label: '', unit: '', tags: { site: 'A', kind: 'kwh' } },
      { name: 'm.b', valueType: 1, label: '', unit: '', tags: { site: 'A' } },
      { name: 'm.c', valueType: 1, label: '', unit: '', tags: { site: 'B', kind: 'kwh' } },
    ],
    fingerprint,
  };
}

const FP_ONE = '1'.repeat(64);
const FP_TWO = '2'.repeat(64);

describe('tag index: build, encoding and validation', () => {
  it('builds sorted entries and encodes canonically', () => {
    const record = buildTagIndex(sampleRecord('plant', FP_ONE));
    assert.equal(record.version, TAG_INDEX_VERSION);
    assert.deepEqual(
      record.entries.map((entry) => [entry.key, entry.value, entry.metrics]),
      [
        ['kind', 'kwh', ['m.a', 'm.c']],
        ['site', 'A', ['m.a', 'm.b']],
        ['site', 'B', ['m.c']],
      ],
    );
    const encoded = encodeTagIndexFile(record);
    assert.equal(
      encoded,
      '{"version":1,"database":"plant","fingerprint":"' +
        FP_ONE +
        '","entries":[{"key":"kind","value":"kwh","metrics":["m.a","m.c"]},' +
        '{"key":"site","value":"A","metrics":["m.a","m.b"]},{"key":"site","value":"B","metrics":["m.c"]}]}',
    );
    assert.deepEqual(validateTagIndexRecord(JSON.parse(encoded), 'plant'), record);
    assert.equal(validateTagIndexRecord(JSON.parse(encoded), 'other'), null);
  });

  it('rejects misordered entries and metrics', () => {
    const record = buildTagIndex(sampleRecord('plant', FP_ONE));
    const reordered = {
      ...record,
      entries: [...record.entries].reverse(),
    };
    assert.equal(validateTagIndexRecord(reordered, 'plant'), null);
    const unsortedMetrics = {
      ...record,
      entries: record.entries.map((entry, index) =>
        index === 0 ? { ...entry, metrics: [...entry.metrics].reverse() } : entry,
      ),
    };
    assert.equal(validateTagIndexRecord(unsortedMetrics, 'plant'), null);
  });
});

describe('tag index: query and stale rebuild', () => {
  it('intersects tag pairs and rewrites a missing or stale cache', () => {
    const directory = nextDir();
    mkdirSync(directory, { recursive: true });
    const record = sampleRecord('plant', FP_ONE);
    assert.deepEqual(queryTagIndex(directory, record, [['site', 'A']]), ['m.a', 'm.b']);
    assert.deepEqual(queryTagIndex(directory, record, [['site', 'A'], ['kind', 'kwh']]), ['m.a']);
    assert.deepEqual(queryTagIndex(directory, record, [['site', 'Z']]), []);
    assert.equal(existsSync(tagIndexFilePath(directory)), true);
    const written = readValidTagIndexFile(directory, 'plant');
    assert.equal(written?.fingerprint, FP_ONE);

    const stale = sampleRecord('plant', FP_TWO);
    stale.metricInfo[1] = { name: 'm.b', valueType: 1, label: '', unit: '', tags: { site: 'B' } };
    assert.deepEqual(queryTagIndex(directory, stale, [['site', 'B']]), ['m.b', 'm.c']);
    const rebuilt = readValidTagIndexFile(directory, 'plant');
    assert.equal(rebuilt?.fingerprint, FP_TWO);
    assert.equal(readFileSync(tagIndexFilePath(directory), 'utf8'), encodeTagIndexFile(buildTagIndex(stale)));

    unlinkSync(tagIndexFilePath(directory));
    assert.deepEqual(queryTagIndex(directory, stale, [['kind', 'kwh']]), ['m.a', 'm.c']);
    assert.equal(existsSync(tagIndexFilePath(directory)), true);

    writeFileSync(tagIndexFilePath(directory), '{"broken":');
    assert.deepEqual(queryTagIndex(directory, stale, [['site', 'A']]), ['m.a']);
    assert.equal(readValidTagIndexFile(directory, 'plant')?.fingerprint, FP_TWO);
  });

  it('writes and refreshes tag-index.json through engine metadata updates', async () => {
    const dataDir = nextDir();
    const engine = new RtdbEngine({ dataDir });
    await engine.open();
    try {
      await engine.writeBatch('plant', [
        { metricName: 'm.a', timestamp: Date.UTC(2026, 11, 24), value: 1 },
        { metricName: 'm.b', timestamp: Date.UTC(2026, 11, 24), value: 2 },
      ]);
      engine.updateMetricMetadata('plant', [
        { name: 'm.a', tags: { site: 'A' } },
        { name: 'm.b', tags: { site: 'B' } },
      ]);
      const directory = join(dataDir, 'plant');
      assert.equal(existsSync(tagIndexFilePath(directory)), true);
      assert.deepEqual(engine.listMetricNamesByTags('plant', [['site', 'A']]), ['m.a']);
      assert.deepEqual(engine.listMetricNamesByTags('plant', [['site', 'B']]), ['m.b']);

      unlinkSync(tagIndexFilePath(directory));
      engine.updateMetricMetadata('plant', [{ name: 'm.b', tags: { site: 'A' } }]);
      assert.equal(existsSync(tagIndexFilePath(directory)), true);
      assert.deepEqual(engine.listMetricNamesByTags('plant', [['site', 'A']]), ['m.a', 'm.b']);
      assert.deepEqual(engine.listMetricNamesByTags('plant', [['site', 'B']]), []);
      assert.equal(readValidTagIndexFile(directory, 'plant')?.entries.length, 1);
    } finally {
      await engine.close();
    }
  });
});

describe('tag index: query/batch integration', () => {
  it('serves tag-only selection from the index and applies aliases to explicit names', async () => {
    const dataDir = nextDir();
    const config = loadServerConfig({
      env: {},
      overrides: {
        port: 0,
        host: '127.0.0.1',
        dataDir,
        admin: { enabled: false },
        log: { level: 'error' },
        auth: { enabled: false, tokenFile: join(dataDir, 'rtdb.token') },
      },
    });
    const server = new RtdbServer({ config, logger: new Logger('error') });
    const address = await server.start();
    const baseUrl = `http://${address.host}:${address.port}`;
    const postJson = async (path: string, body: unknown): Promise<{ status: number; body: any }> => {
      const response = await fetch(`${baseUrl}${path}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      const text = await response.text();
      return { status: response.status, body: text.length > 0 ? JSON.parse(text) : null };
    };
    const base = Date.UTC(2026, 11, 24, 0, 0, 0);
    try {
      const write = await postJson('/api/v1/write?db=plant', [
        { metricName: 'station.kwh.new', timestamp: base, value: 5 },
        { metricName: 'station.temp.new', timestamp: base, value: 20 },
      ]);
      assert.equal(write.status, 200);
      const metadata = await fetch(`${baseUrl}/api/v1/metrics/plant/metadata`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          metrics: [
            { name: 'station.kwh.new', tags: { site: 'A', kind: 'kwh' } },
            { name: 'station.temp.new', tags: { site: 'B' } },
          ],
        }),
      });
      assert.equal(metadata.status, 200);
      const directory = join(dataDir, 'plant');
      assert.equal(existsSync(join(directory, TAG_INDEX_FILE_NAME)), true);
      unlinkSync(tagIndexFilePath(directory));
      writeFileSync(
        metricAliasesFilePath(directory),
        encodeMetricAliasesFile({
          version: METRIC_ALIASES_VERSION,
          database: 'plant',
          aliases: { 'station.kwh.old': 'station.kwh.new' },
        }),
      );

      const tagOnly = await postJson('/api/v1/query/batch', {
        db: 'plant',
        op: 'last',
        tagFilter: { site: 'A' },
      });
      assert.equal(tagOnly.status, 200);
      assert.deepEqual(
        tagOnly.body.groups[0].results.map((item: any) => item.metricName),
        ['station.kwh.new'],
      );
      assert.equal(existsSync(tagIndexFilePath(directory)), true);

      const aliasFiltered = await postJson('/api/v1/query/batch', {
        db: 'plant',
        op: 'count',
        metricNames: ['station.kwh.old', 'station.temp.new'],
        tagFilter: { kind: 'kwh' },
        start: base,
        end: base,
        exact: true,
      });
      assert.equal(aliasFiltered.status, 200);
      assert.deepEqual(aliasFiltered.body.missing, []);
      assert.deepEqual(
        aliasFiltered.body.groups[0].results.map((item: any) => [item.metricName, item.count]),
        [['station.kwh.old', 1]],
      );

      const metadataUpdate = await fetch(`${baseUrl}/api/v1/metrics/plant/metadata`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ metrics: [{ name: 'station.temp.new', tags: { site: 'A' } }] }),
      });
      assert.equal(metadataUpdate.status, 200);
      const refreshed = await postJson('/api/v1/query/batch', {
        db: 'plant',
        op: 'last',
        tagFilter: { site: 'A' },
      });
      assert.equal(refreshed.status, 200);
      assert.deepEqual(
        refreshed.body.groups[0].results.map((item: any) => item.metricName),
        ['station.kwh.new', 'station.temp.new'],
      );
    } finally {
      await server.stop();
    }
  });
});
