// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Batch query endpoint (`POST /api/v1/query/batch`): metadata tag filter + groupBy over
 * range / last / count / aggregate / at, missing-metric tolerance and request validation.
 */

import assert from 'node:assert/strict';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { loadServerConfig } from '../packages/server/src/config.ts';
import { Logger } from '../packages/server/src/logger.ts';
import { RtdbServer } from '../packages/server/src/server.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-query-batch-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

async function startServer(): Promise<{ server: RtdbServer; baseUrl: string }> {
  caseCounter += 1;
  const dataDir = join(rootDirectory, `case-${caseCounter}`);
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
  return { server, baseUrl: `http://${address.host}:${address.port}` };
}

async function postJson(baseUrl: string, path: string, body: unknown): Promise<{ status: number; body: any }> {
  const response = await fetch(`${baseUrl}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  const text = await response.text();
  return { status: response.status, body: text.length > 0 ? JSON.parse(text) : null };
}

const BASE = Date.UTC(2026, 11, 24, 0, 0, 0);

describe('query/batch', () => {
  it('filters by metadata tags, groups results and tolerates missing metrics', async () => {
    const { server, baseUrl } = await startServer();
    try {
      const write = await postJson(baseUrl, '/api/v1/write?db=plant', [
        { metricName: 'station.a.kwh', timestamp: BASE, value: 1.5 },
        { metricName: 'station.a.kwh', timestamp: BASE + 1000, value: 2.5 },
        { metricName: 'station.b.kwh', timestamp: BASE, value: 10 },
        { metricName: 'station.c.temp', timestamp: BASE, value: 20 },
      ]);
      assert.equal(write.status, 200);

      const metadata = await fetch(`${baseUrl}/api/v1/metrics/plant/metadata`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          metrics: [
            { name: 'station.a.kwh', tags: { site: 'A' } },
            { name: 'station.b.kwh', tags: { site: 'B' } },
            { name: 'station.c.temp', tags: { site: 'A' } },
          ],
        }),
      });
      assert.equal(metadata.status, 200);

      const filtered = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'range',
        tagFilter: { site: 'A' },
        start: BASE,
        end: BASE + 5000,
      });
      assert.equal(filtered.status, 200);
      assert.equal(filtered.body.op, 'range');
      assert.equal(filtered.body.groups.length, 1);
      assert.deepEqual(filtered.body.groups[0].tags, {});
      assert.deepEqual(
        filtered.body.groups[0].results.map((item: any) => item.metricName),
        ['station.a.kwh', 'station.c.temp'],
      );
      assert.equal(filtered.body.groups[0].results[0].series.points.length, 2);
      assert.deepEqual(filtered.body.missing, []);

      const grouped = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'count',
        metricNames: ['station.a.kwh', 'station.b.kwh', 'station.c.temp', 'missing.metric'],
        groupBy: 'site',
        start: BASE,
        end: BASE + 5000,
        exact: true,
      });
      assert.equal(grouped.status, 200);
      assert.deepEqual(grouped.body.missing, ['missing.metric']);
      assert.deepEqual(
        grouped.body.groups.map((group: any) => group.tags.site),
        ['A', 'B'],
      );
      assert.deepEqual(
        grouped.body.groups[0].results.map((item: any) => [item.metricName, item.count]),
        [
          ['station.a.kwh', 2],
          ['station.c.temp', 1],
        ],
      );
      assert.deepEqual(grouped.body.groups[1].results.map((item: any) => [item.metricName, item.count]), [
        ['station.b.kwh', 1],
      ]);

      const aggregate = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'aggregate',
        metricNames: ['station.a.kwh'],
        start: BASE,
        end: BASE + 5000,
        type: 'avg',
        windowMs: 5000,
      });
      assert.equal(aggregate.status, 200);
      assert.ok(aggregate.body.groups[0].results[0].windows.length >= 1);

      const at = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'at',
        metricNames: ['station.a.kwh'],
        timestamps: [BASE, BASE + 1000],
      });
      assert.equal(at.status, 200);
      assert.equal(at.body.groups[0].results[0].points.length, 2);

      const last = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'last',
        metricNames: ['station.a.kwh'],
      });
      assert.equal(last.status, 200);
      assert.equal(last.body.groups[0].results[0].point.v, 2.5);
    } finally {
      await server.stop();
    }
  });

  it('rejects malformed batch requests', async () => {
    const { server, baseUrl } = await startServer();
    try {
      await postJson(baseUrl, '/api/v1/write?db=plant', [
        { metricName: 'station.a.kwh', timestamp: BASE, value: 1 },
      ]);
      const missingSelector = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'last',
      });
      assert.equal(missingSelector.status, 400);
      assert.equal(missingSelector.body.error, 'E_INVALID_POINT');

      const badOp = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'raw',
        metricNames: ['station.a.kwh'],
      });
      assert.equal(badOp.status, 400);
      assert.equal(badOp.body.error, 'E_INVALID_POINT');

      const badTagFilter = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'last',
        tagFilter: { site: 1 },
      });
      assert.equal(badTagFilter.status, 400);
      assert.equal(badTagFilter.body.error, 'E_INVALID_POINT');

      const missingRange = await postJson(baseUrl, '/api/v1/query/batch', {
        db: 'plant',
        op: 'range',
        metricNames: ['station.a.kwh'],
      });
      assert.equal(missingRange.status, 400);
      assert.equal(missingRange.body.error, 'E_INVALID_RANGE');
    } finally {
      await server.stop();
    }
  });
});
