// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * rtdb-server configuration loading: the `conf/rtdb-server.json` runtime convention (relative to the
 * process working directory), the precedence against environment variables / explicit paths, and the
 * `admin.exposePaths` switch that decides which directory `GET /api/v1/databases/:db` reports.
 */

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import {
  DEFAULT_CONFIG_FILE_PATH,
  SERVER_CONFIG_DEFAULTS,
  loadServerConfig,
  reportedDatabaseDirectory,
} from '../packages/server/src/config.ts';

const tempRoot = mkdtempSync(join(tmpdir(), 'ss-rtdb-config-'));

after(() => {
  rmSync(tempRoot, { recursive: true, force: true });
});

/** Run `action` with the process working directory switched to `directory` (the runtime file is cwd-relative) */
function inWorkingDirectory<T>(directory: string, action: () => T): T {
  const previous = process.cwd();
  process.chdir(directory);
  try {
    return action();
  } finally {
    process.chdir(previous);
  }
}

/** Create a data-root-like workspace that carries a runtime config file */
function createWorkspace(name: string, config: unknown): string {
  const workspace = join(tempRoot, name);
  mkdirSync(join(workspace, 'conf'), { recursive: true });
  writeFileSync(join(workspace, DEFAULT_CONFIG_FILE_PATH), `${JSON.stringify(config, null, 2)}\n`);
  return workspace;
}

describe('server: 配置加载', () => {
  it('工作目录存在 conf/rtdb-server.json 时自动加载，环境变量优先级更高', () => {
    const workspace = createWorkspace('runtime-with-conf', {
      port: 6199,
      log: { level: 'debug' },
      admin: { exposePaths: false },
    });

    const loaded = inWorkingDirectory(workspace, () => loadServerConfig({ env: {} }));
    assert.equal(loaded.port, 6199);
    assert.equal(loaded.log.level, 'debug');
    assert.equal(loaded.admin.exposePaths, false);
    assert.equal(loaded.host, SERVER_CONFIG_DEFAULTS.host);

    const overridden = inWorkingDirectory(workspace, () => loadServerConfig({ env: { RTDB_PORT: '6201' } }));
    assert.equal(overridden.port, 6201);
  });

  it('没有配置文件时退回内置默认值；RTDB_CONFIG 指定的文件取代默认文件', () => {
    const bare = join(tempRoot, 'runtime-bare');
    mkdirSync(bare, { recursive: true });
    const defaults = inWorkingDirectory(bare, () => loadServerConfig({ env: {} }));
    assert.equal(defaults.port, SERVER_CONFIG_DEFAULTS.port);
    assert.equal(defaults.dataDir, SERVER_CONFIG_DEFAULTS.dataDir);
    assert.equal(defaults.auth.enabled, false);
    assert.equal(defaults.auth.bootstrapUsername, 'admin');
    assert.equal(defaults.auth.bootstrapPassword, 'admin');

    const workspace = createWorkspace('runtime-explicit', { port: 6199 });
    const explicitFile = join(tempRoot, 'explicit.json');
    writeFileSync(explicitFile, `${JSON.stringify({ port: 6210 }, null, 2)}\n`);
    const explicit = inWorkingDirectory(workspace, () =>
      loadServerConfig({ env: { RTDB_CONFIG: explicitFile } }),
    );
    assert.equal(explicit.port, 6210);
  });

  it('quality 段：配置文件生效、环境变量优先、未知值回退默认', () => {
    const workspace = createWorkspace('runtime-quality', {
      quality: { store: 'good', onReject: 'drop' },
    });

    const loaded = inWorkingDirectory(workspace, () => loadServerConfig({ env: {} }));
    assert.deepEqual(loaded.quality, { store: 'good', onReject: 'drop' });

    const overridden = inWorkingDirectory(workspace, () =>
      loadServerConfig({ env: { RTDB_QUALITY_STORE: 'good-uncertain', RTDB_QUALITY_ON_REJECT: 'reject' } }),
    );
    assert.deepEqual(overridden.quality, { store: 'good-uncertain', onReject: 'reject' });

    const invalid = inWorkingDirectory(workspace, () =>
      loadServerConfig({ env: { RTDB_QUALITY_STORE: 'nonsense', RTDB_QUALITY_ON_REJECT: 'nonsense' } }),
    );
    assert.deepEqual(invalid.quality, SERVER_CONFIG_DEFAULTS.quality);
  });

  it('monitor section: disk thresholds default to 70 / 80, are configurable and clamp to 1..100', () => {
    const bare = join(tempRoot, 'runtime-monitor-bare');
    mkdirSync(bare, { recursive: true });
    const defaults = inWorkingDirectory(bare, () => loadServerConfig({ env: {} }));
    assert.deepEqual(defaults.monitor, { diskPath: '', diskWarnPercent: 70, diskCriticalPercent: 80 });

    const workspace = createWorkspace('runtime-monitor', {
      monitor: { diskPath: '/home', diskWarnPercent: 65, diskCriticalPercent: 85 },
    });
    const loaded = inWorkingDirectory(workspace, () => loadServerConfig({ env: {} }));
    assert.deepEqual(loaded.monitor, { diskPath: '/home', diskWarnPercent: 65, diskCriticalPercent: 85 });

    const clamped = inWorkingDirectory(workspace, () =>
      loadServerConfig({
        env: {},
        overrides: { monitor: { diskWarnPercent: 0, diskCriticalPercent: 150 } },
      }),
    );
    assert.equal(clamped.monitor.diskWarnPercent, 1);
    assert.equal(clamped.monitor.diskCriticalPercent, 100);

    const invalid = inWorkingDirectory(workspace, () =>
      loadServerConfig({
        env: {},
        overrides: { monitor: { diskPath: 123 as unknown as string, diskWarnPercent: 'bad' as unknown as number } },
      }),
    );
    assert.equal(invalid.monitor.diskPath, '');
    assert.equal(invalid.monitor.diskWarnPercent, 70);
  });

  it('默认只报告相对于工作目录的路径，admin.exposePaths=true 才给绝对目录', () => {
    const workspace = join(tempRoot, 'runtime-paths');
    mkdirSync(workspace, { recursive: true });
    const insideDataRoot = join(workspace, 'rtdb-data', 'alpha');

    const relativeConfig = inWorkingDirectory(workspace, () => loadServerConfig({ env: {} }));
    assert.equal(reportedDatabaseDirectory(relativeConfig, insideDataRoot, 'alpha'), join('rtdb-data', 'alpha'));

    const absoluteConfig = inWorkingDirectory(workspace, () =>
      loadServerConfig({ env: {}, overrides: { admin: { exposePaths: true } } }),
    );
    assert.equal(reportedDatabaseDirectory(absoluteConfig, insideDataRoot, 'alpha'), insideDataRoot);

    // Data root outside the working directory: report the configured {dataDir}/{db}, not a chain of "..".
    const outside = inWorkingDirectory(workspace, () =>
      loadServerConfig({ env: {}, overrides: { dataDir: '/srv/rtdb-data' } }),
    );
    assert.equal(
      reportedDatabaseDirectory(outside, join('/srv/rtdb-data', 'alpha'), 'alpha'),
      join('/srv/rtdb-data', 'alpha'),
    );
  });
});

describe('server: rollup 配置', () => {
  it('默认值、环境变量覆盖与范围钳制', () => {
    const bare = join(tempRoot, 'runtime-rollup');
    mkdirSync(bare, { recursive: true });
    const defaults = inWorkingDirectory(bare, () => loadServerConfig({ env: {} }));
    assert.equal(defaults.rollup.enabled, false);
    assert.equal(defaults.rollup.targetDatabase, 'rollup');
    assert.deepEqual(defaults.rollup.sourceDatabases, []);
    assert.equal(defaults.rollup.windowMs, 60_000);
    assert.equal(defaults.rollup.intervalMs, 60_000);
    assert.equal(defaults.rollup.lookbackWindows, 3);
    assert.equal(defaults.rollup.aggregate, 'avg');

    const envLoaded = inWorkingDirectory(bare, () =>
      loadServerConfig({
        env: {
          RTDB_ROLLUP_ENABLED: 'true',
          RTDB_ROLLUP_TARGET_DATABASE: 'summary',
          RTDB_ROLLUP_SOURCE_DATABASES: 'alpha, beta',
          RTDB_ROLLUP_WINDOW_MS: '100',
          RTDB_ROLLUP_INTERVAL_MS: '999999999',
          RTDB_ROLLUP_LOOKBACK_WINDOWS: '5000',
          RTDB_ROLLUP_AGGREGATE: 'max',
        },
      }),
    );
    assert.equal(envLoaded.rollup.enabled, true);
    assert.equal(envLoaded.rollup.targetDatabase, 'summary');
    assert.deepEqual(envLoaded.rollup.sourceDatabases, ['alpha', 'beta']);
    assert.equal(envLoaded.rollup.windowMs, 1_000);
    assert.equal(envLoaded.rollup.intervalMs, 3_600_000);
    assert.equal(envLoaded.rollup.lookbackWindows, 1_440);
    assert.equal(envLoaded.rollup.aggregate, 'max');
  });
});

describe('server: write.formatVersion 配置', () => {
  it('defaults to 2, accepts 1 from config or env for v1, and falls back to 2 for other values', () => {
    const bare = join(tempRoot, 'runtime-format-version');
    mkdirSync(bare, { recursive: true });
    const defaults = inWorkingDirectory(bare, () => loadServerConfig({ env: {} }));
    assert.equal(defaults.write.formatVersion, 2);
    assert.equal(defaults.write.receivedTime, true);

    const workspace = createWorkspace('runtime-format-version-file', {
      write: { formatVersion: 1, receivedTime: false },
    });
    const fromFile = inWorkingDirectory(workspace, () => loadServerConfig({ env: {} }));
    assert.equal(fromFile.write.formatVersion, 1);
    assert.equal(fromFile.write.receivedTime, false);

    const invalidFile = createWorkspace('runtime-format-version-invalid', {
      write: { formatVersion: 3 },
    });
    const fallback = inWorkingDirectory(invalidFile, () => loadServerConfig({ env: {} }));
    assert.equal(fallback.write.formatVersion, 2);

    const fromEnv = inWorkingDirectory(bare, () =>
      loadServerConfig({ env: { RTDB_WRITE_FORMAT_VERSION: '1', RTDB_WRITE_RECEIVED_TIME: 'false' } }),
    );
    assert.equal(fromEnv.write.formatVersion, 1);
    assert.equal(fromEnv.write.receivedTime, false);

    const invalidEnv = inWorkingDirectory(bare, () =>
      loadServerConfig({ env: { RTDB_WRITE_FORMAT_VERSION: '9' } }),
    );
    assert.equal(invalidEnv.write.formatVersion, 2);
  });
});
