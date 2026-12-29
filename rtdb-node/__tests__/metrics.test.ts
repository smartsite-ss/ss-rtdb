// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Prometheus metric catalog contract: `packages/server/src/metrics.json` is the shared source of
 * metric names, types and HELP text. The rendered `/metrics` text must use exactly the entries flagged
 * for the Node runtime, with byte-identical output for a fixed stats snapshot.
 */

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import type { EngineStats } from '../packages/core/src/engine.ts';
import { encodePrometheusMetrics } from '../packages/server/src/metrics.ts';
import { METRIC_CATALOG } from '../packages/server/src/metrics-catalog.ts';

const fixturesDirectory = join(dirname(fileURLToPath(import.meta.url)), 'fixtures');

const stats: EngineStats = {
  uptimeMs: 12345,
  databases: 3,
  metrics: 42,
  write: { acceptedPoints: 1000, bufferedPoints: 7, duplicatePoints: 5, backfilledPoints: 3, qualityDropped: 2, pointsPerSec: 81.5 },
  wal: { pendingBytes: 4096, outstandingBatches: 2, pendingPoints: 11, lastFsyncMs: 1700000000123 },
  segments: { openFiles: 9, bytesToday: 1048576 },
  cpu: { percent: 12.5, systemPercent: 3.25, userMs: 1000, systemMs: 250 },
  memory: { rssMb: 64, heapTotalMb: 32, heapUsedMb: 16, externalMb: 4, systemTotalMb: 16384, systemPercent: 0.39, heapPercent: 50 },
  cache: { blocks: 6, blockHitRate: 0.75, heapUsedMb: 16, externalMb: 4 },
  gc: { count: 3, totalMs: 15, maxMs: 8 },
  query: { count: 2, p50Ms: 1.5, p95Ms: 4.25, p99Ms: 9, maxMs: 12 },
  blocks: { count: 4, sumPoints: 105_350, buckets: [1, 1, 2, 2, 3, 3, 4], avgPoints: 26_337.5 },
};

const compat = {
  requests: 5,
  writePoints: 100,
  duplicates: 2,
  truncatedPoints: 1,
  rejectedLines: 0,
  tagsFolded: 3,
  tagsDropped: 1,
  influxqlQueries: 2,
  unmappedMetrics: 0,
  cardinalityWarn: true,
};

const disk = {
  path: '/var/lib/ss-rtdb',
  totalBytes: 100_000_000_000,
  usedBytes: 76_000_000_000,
  availableBytes: 24_000_000_000,
  usedPercent: 76,
  warnPercent: 70,
  criticalPercent: 80,
  state: 'warning' as const,
};

const rendered = encodePrometheusMetrics({ stats, tagsIgnored: 4, compat, disk });

interface EmittedFamily {
  name: string;
  type: string;
  help: string;
}

function parseFamilies(text: string): Map<string, EmittedFamily> {
  const families = new Map<string, EmittedFamily>();
  for (const line of text.split('\n')) {
    const help = /^# HELP (\S+) (.*)$/.exec(line);
    if (help) {
      if (!families.has(help[1])) families.set(help[1], { name: help[1], type: '', help: help[2] });
      continue;
    }
    const type = /^# TYPE (\S+) (\S+)$/.exec(line);
    if (type) {
      const family = families.get(type[1]);
      if (family !== undefined) family.type = type[2];
    }
  }
  return families;
}

const emitted = parseFamilies(rendered);

describe('metric catalog: Node /metrics', () => {
  it('renders byte-identically to the captured fixture', () => {
    const golden = readFileSync(join(fixturesDirectory, 'prometheus-metrics.golden.txt'), 'utf8');
    assert.equal(rendered, golden);
  });

  it('emits every catalog entry flagged for the Node runtime', () => {
    const nodeEntries = METRIC_CATALOG.metrics.filter((entry) => entry.runtimes.includes('node'));
    for (const entry of nodeEntries) {
      assert.ok(emitted.has(entry.name), `Node catalog entry ${entry.name} is not emitted`);
    }
  });

  it('emits nothing outside the catalog and uses its HELP / TYPE', () => {
    const byName = new Map(METRIC_CATALOG.metrics.map((entry) => [entry.name, entry]));
    for (const family of emitted.values()) {
      const entry = byName.get(family.name);
      assert.ok(entry, `emitted metric ${family.name} is missing from metrics.json`);
      assert.ok(entry.runtimes.includes('node'), `emitted metric ${family.name} is not flagged for Node`);
      assert.equal(family.help, entry.help, `HELP text drifted for ${family.name}`);
      assert.equal(family.type, entry.type, `TYPE drifted for ${family.name}`);
    }
    assert.equal(emitted.size, METRIC_CATALOG.metrics.filter((entry) => entry.runtimes.includes('node')).length);
  });

  it('keeps the catalog free of duplicate names', () => {
    const names = new Set<string>();
    for (const entry of METRIC_CATALOG.metrics) {
      assert.equal(names.has(entry.name), false, `duplicate catalog entry ${entry.name}`);
      names.add(entry.name);
    }
  });
});
