// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { runCli } from '../packages/cli/src/index.ts';
import type { CliIo } from '../packages/cli/src/index.ts';
import { DATABASE_METRICS_VERSION } from '../packages/core/src/database-metrics.ts';
import { measureDatabaseSize } from '../packages/core/src/size.ts';
import { loadServerConfig } from '../packages/server/src/config.ts';
import { Logger } from '../packages/server/src/logger.ts';
import { RtdbServer } from '../packages/server/src/server.ts';

interface DayFileWire {
  name: string;
  bytes: number;
}

interface DayWire {
  dateNumber: number;
  dayLabel: string;
  fileCount: number;
  totalBytes: number;
  files: DayFileWire[];
}

/** Only the file name and mtime of metadata entries are asserted; bytes are checked separately */
interface MetadataWire {
  name: string;
  bytes: number;
  modifiedAt: number;
}

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-day-files-'));
const DAY_LABEL = '20261212';

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function nextDataDir(name: string): string {
  const dataDir = join(rootDirectory, name);
  const databaseDirectory = join(dataDir, 'alpha');
  const dayDirectory = join(databaseDirectory, DAY_LABEL);

  mkdirSync(join(dayDirectory, 'nested'), { recursive: true });
  writeFileSync(join(dayDirectory, '20261212-001.seg'), 'x'.repeat(10));
  writeFileSync(join(dayDirectory, '20261212-002.idx'), 'y'.repeat(5));
  writeFileSync(join(dayDirectory, 'nested', 'extra.bin'), 'zz');
  writeFileSync(join(databaseDirectory, `${DAY_LABEL}.wal`), 'www');
  return dataDir;
}

function assertDayDetail(day: DayWire): void {
  assert.deepStrictEqual(
    day.files.map((file) => file.name),
    ['20261212-001.seg', '20261212-002.idx', 'nested/extra.bin'],
  );
  assert.deepStrictEqual(
    day.files.map((file) => file.bytes),
    [10, 5, 2],
  );
  assert.equal(day.fileCount, 3);
  assert.equal(day.totalBytes, 17);
  assert.equal(
    day.files.reduce((sum, file) => sum + file.bytes, 0),
    day.totalBytes,
  );
}

function captureIo(): { io: CliIo; lines: string[] } {
  const lines: string[] = [];
  return {
    lines,
    io: {
      stdout: (line: string): void => {
        lines.push(line);
      },
      stderr: (): void => {},
    },
  };
}

async function startServer(dataDir: string): Promise<{ server: RtdbServer; baseUrl: string }> {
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

describe('database size file details', () => {
  it('core measurement reports each day file with its relative name and byte size', () => {
    const report = measureDatabaseSize(nextDataDir('core'), 'alpha');
    assert.equal(report.days.length, 1);
    assert.equal(report.days[0].dayLabel, DAY_LABEL);
    assertDayDetail(report.days[0]);
    assert.equal(report.fileCount, 4);
    assert.equal(report.totalBytes, 20);
  });

  it('HTTP database detail exposes the same files array', async () => {
    const dataDir = nextDataDir('http');
    const { server, baseUrl } = await startServer(dataDir);
    try {
      const response = await fetch(`${baseUrl}/api/v1/databases/alpha`);
      assert.equal(response.status, 200);
      const payload = (await response.json()) as { days: DayWire[] };
      assert.equal(payload.days.length, 1);
      assertDayDetail(payload.days[0]);
    } finally {
      await server.stop();
    }
  });

  it('core measurement reports database-level metadata files at the database root', () => {
    const dataDir = nextDataDir('metadata-core');
    const databaseDirectory = join(dataDir, 'alpha');
    writeFileSync(join(databaseDirectory, 'metrics.json'), '{}');
    writeFileSync(join(databaseDirectory, 'quality.json'), '{"store":"good"}');
    writeFileSync(join(databaseDirectory, 'retention.json'), '{"retentionDays":30}');
    const report = measureDatabaseSize(dataDir, 'alpha');
    assert.deepStrictEqual(
      report.metadataFiles.map((file) => file.name),
      ['metrics.json', 'quality.json', 'retention.json'],
    );
    assert.deepStrictEqual(
      report.metadataFiles.map((file) => file.bytes),
      [2, 16, 20],
    );
    assert.ok(report.metadataFiles.every((file) => file.modifiedAt > 0));
  });

  it('HTTP database detail exposes the same metadata file array', async () => {
    const dataDir = nextDataDir('metadata-http');
    const databaseDirectory = join(dataDir, 'alpha');
    writeFileSync(join(databaseDirectory, 'metrics.json'), '{}');
    writeFileSync(join(databaseDirectory, 'retention.json'), '{"retentionDays":30}');
    const { server, baseUrl } = await startServer(dataDir);
    try {
      const response = await fetch(`${baseUrl}/api/v1/databases/alpha`);
      assert.equal(response.status, 200);
      const payload = (await response.json()) as { metadataFiles: MetadataWire[] };
      assert.deepStrictEqual(
        payload.metadataFiles.map((file) => file.name),
        ['metrics.json', 'retention.json'],
      );
      // The engine may rebuild `metrics.json` during startup; only require a positive, measured size.
      assert.ok(payload.metadataFiles.every((file) => file.bytes > 0));
      assert.ok(payload.metadataFiles.every((file) => file.modifiedAt > 0));
    } finally {
      await server.stop();
    }
  });

  it('HTTP metadata download streams the file as an attachment', async () => {
    const dataDir = nextDataDir('metadata-download');
    writeFileSync(join(dataDir, 'alpha', 'metrics.json'), '{"version":1,"metrics":[]}');
    const { server, baseUrl } = await startServer(dataDir);
    try {
      const response = await fetch(`${baseUrl}/api/v1/databases/alpha/metadata/metrics.json`);
      assert.equal(response.status, 200);
      assert.match(response.headers.get('content-type') ?? '', /application\/json/);
      assert.equal(response.headers.get('content-disposition'), 'attachment; filename="metrics.json"');
      assert.equal(response.headers.get('cache-control'), 'no-store');
      // Startup preload may rebuild the inventory; the download must still return valid JSON for this database.
      const downloaded = JSON.parse(await response.text()) as {
        database: string; version: number; metrics: string[]; metricInfo: unknown[];
      };
      assert.equal(downloaded.database, 'alpha');
      assert.equal(downloaded.version, DATABASE_METRICS_VERSION);
      assert.deepStrictEqual(downloaded.metrics, []);
      assert.deepStrictEqual(downloaded.metricInfo, []);

      const unsupported = await fetch(`${baseUrl}/api/v1/databases/alpha/metadata/retention.notes.txt`);
      assert.equal(unsupported.status, 400);
      const missing = await fetch(`${baseUrl}/api/v1/databases/alpha/metadata/quality.json`);
      assert.equal(missing.status, 404);
      const unknownDatabase = await fetch(`${baseUrl}/api/v1/databases/missing/metadata/metrics.json`);
      assert.equal(unknownDatabase.status, 404);
    } finally {
      await server.stop();
    }
  });

  it('rtdbctl size --by-day --json exposes the same files array', async () => {
    const dataDir = nextDataDir('cli');
    const sink = captureIo();
    const code = await runCli(['size', 'alpha', '--by-day', '--json'], {
      io: sink.io,
      env: { RTDB_DATA_DIR: dataDir },
    });
    assert.equal(code, 0);
    const payload = JSON.parse(sink.lines.join('\n')) as { days: DayWire[] };
    assert.equal(payload.days.length, 1);
    assertDayDetail(payload.days[0]);
  });
});
