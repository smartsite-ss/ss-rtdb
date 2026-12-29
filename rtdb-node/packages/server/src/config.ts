// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * rtdb-server configuration loading and validation (aligns with "Detailed Design v2.0" §6.1 ~ §6.5)
 *
 * Precedence (low → high): built-in defaults < config file < environment variables < explicit arguments (CLI / SDK direct pass).
 * The config file is `conf/rtdb-server.json` under the **process working directory** when it exists (the
 * runtime layout shipped with the repository / release package); `--config` or `RTDB_CONFIG` replace it instead
 * of layering on top. Out-of-range numbers are clamped by core `clampEngineOption` at engine construction time
 * (+WARN); only "semantic conflicts" startup-time validation is handled here.
 */

import { existsSync, readFileSync } from 'node:fs';
import { isAbsolute, join, relative, resolve } from 'node:path';

import { ERROR_CODE, RtdbError } from '../../core/src/errors.ts';
import type { QualityOnReject, QualityStorePolicy } from '../../core/src/quality.ts';
import { ROLLUP_AGGREGATES } from '../../core/src/rollup.ts';
import type { RollupAggregate } from '../../core/src/rollup.ts';
import type { EngineOptions } from '../../core/src/types.ts';
import { isAuthMode } from './auth.ts';
import type { AuthMode } from './auth.ts';
import { isLogLevel } from './logger.ts';
import type { LogLevel } from './logger.ts';

/* ---------- Types ---------- */

export interface AuthConfig {
  enabled: boolean;
  mode: AuthMode;
  token: string;
  tokenFile: string;
  username: string;
  password: string;
  passwordHash: string;
  /**
   * Bootstrap administrator created at startup **only when the user directory is empty** (first start), so a
   * fresh instance can be signed into with a user name + password; an empty value disables the bootstrap.
   */
  bootstrapUsername: string;
  /** Password of the bootstrap administrator (hashed on creation, never stored in plaintext); empty disables it */
  bootstrapPassword: string;
  write: boolean;
  query: boolean;
  /** Multi-user directory JSON path; empty = `{dataDir}/rtdb-users.json` (§3.2) */
  usersFile: string;
  /** API token directory JSON path; empty = `{dataDir}/rtdb-tokens.json` (§3.2) */
  tokensFile: string;
}

export interface AdminConfig {
  enabled: boolean;
  /** Empty = auto-discovered console bundle (`rtdb-web/dist`, or `admin/dist` next to the executable) */
  staticDir: string;
  /**
   * Report the `directory` field of `GET /api/v1/databases/{db}` as an absolute path.
   *
   * Off by default: the endpoint reports the directory **relative to the server working directory**
   * (`rtdb-data/plant_a`), which is what the console shows and keeps the host layout out of the API.
   * Turn it on only for an operator tool that needs the resolved absolute path.
   */
  exposePaths: boolean;
}

export interface CorsConfig {
  /**
   * Origins allowed to call the REST API from another origin (the standalone rtdb-admin form).
   * `*` allows any origin; an empty list disables CORS entirely (the default).
   */
  allowedOrigins: string[];
}

/** Operational monitoring thresholds reported by `GET /api/v1/status` (`disk` block) */
export interface MonitorConfig {
  /** Filesystem path to measure (empty = the configured `dataDir`); both share one mount in the default layout */
  diskPath: string;
  /** Used-percent threshold at or above which `disk.state` becomes `warning` (1..100) */
  diskWarnPercent: number;
  /** Used-percent threshold at or above which `disk.state` becomes `critical` (1..100) */
  diskCriticalPercent: number;
}

/** Scheduled rollup into a summary database (optimization plan §9.2.4) */
export interface RollupConfig {
  enabled: boolean;
  targetDatabase: string;
  sourceDatabases: string[];
  windowMs: number;
  intervalMs: number;
  lookbackWindows: number;
  aggregate: RollupAggregate;
}

/** InfluxDB compatibility: how tags/fields are folded into a metric name */
export type InfluxTagFolding = 'metric' | 'ignore';
export type InfluxFieldFolding = 'metric' | 'reject';
export type InfluxDuplicatePolicy = 'last' | 'first';
/** InfluxDB compatibility: InfluxQL read-only subset availability */
export type InfluxQlMode = 'off' | 'read-only';

/**
 * InfluxDB compatibility layer (`/write`, `/api/v2/write`, `/api/v3/write_lp`, `/ping`, `/query`).
 *
 * The layer is a side adapter: it never changes the native `/api/v1/*` contract, writes through the same
 * `engine.writeBatch` and queries through the same four primitives. See
 * `docs-e/03-详细设计/HTTP接口详细设计.md` for the full endpoint contract.
 */
export interface InfluxCompatConfig {
  /** Master switch (default on): write endpoints, `/ping`, InfluxQL and the 501 table */
  enabled: boolean;
  /** Prefix prepended to folded metric names (e.g. `influx.` to separate them from native metrics) */
  metricPrefix: string;
  /** `metric` folds tags into the name; `ignore` drops them (explicitly lossy) */
  tagFolding: InfluxTagFolding;
  /** `metric` emits one metric per field; `reject` rejects multi-field lines */
  fieldFolding: InfluxFieldFolding;
  /** In-request duplicate `(metric, ms)` resolution: InfluxDB keeps the last write */
  duplicatePolicy: InfluxDuplicatePolicy;
  /** Wire and decoded body cap for compatibility writes (InfluxDB default is 25 MiB) */
  maxBodyBytes: number;
  /** Fallback `org` for `/api/v2/write` when the client omits it (empty = required) */
  defaultOrg: string;
  /** Accept `?u=&p=` / `?access_token=` credentials (disabled by default: credentials leak into logs) */
  allowQueryCredentials: boolean;
  /** Treat `no_sync` as an error instead of accepting it with an explicit `X-Rtdb-NoSync: ignored` header */
  rejectNoSync: boolean;
  /** `off` disables `/query` and `/api/v3/query_influxql`; `read-only` enables the supported subset */
  influxql: InfluxQlMode;
  /** Value of the `X-Influxdb-Version` header (`/ping`); declares the compatibility baseline */
  versionHeader: string;
  /** Warn once when the folded metric count exceeds this threshold */
  cardinalityWarnThreshold: number;
}

export interface CompatConfig {
  influx: InfluxCompatConfig;
}

export interface ServerConfig {
  port: number;
  host: string;
  dataDir: string;
  retentionDays: number;
  archiveDir: string;
  archiveBeforeDelete: boolean;
  /** Quality store policy of the write path (Storage Design §3.1.5; per-database `quality.json` overrides `store`) */
  quality: {
    store: QualityStorePolicy;
    onReject: QualityOnReject;
  };
  auth: AuthConfig;
  admin: AdminConfig;
  cors: CorsConfig;
  monitor: MonitorConfig;
  rollup: RollupConfig;
  compat: CompatConfig;
  write: {
    walEnabled: boolean;
    /** Persist the per-block receive-time window (16B); default true */
    receivedTime: boolean;
    /** Segment format version written for new segments: 1 (default) or 2 (opt-in, spec/format/segment-v2.md) */
    formatVersion: 1 | 2;
    fsyncPolicy: 'wal' | 'none';
    blockTargetPoints: number;
    blockMinPoints: number;
    flushIntervalMs: number;
    maxBufferBytes: number;
    maxPendingPoints: number;
    /** Single-batch point cap (exceeding gives 413 `E_BATCH_TOO_LARGE`, §6.2.3) */
    maxBatch: number;
    /** Disk low-watermark write guard in bytes; 0 disables it (default 0) */
    minFreeBytes: number;
  };
  storage: {
    segment: {
      maxBytes: number;
      maxPerDay: number;
    };
  };
  cache: {
    blocks: number;
    fdGroups: number;
  };
  query: {
    defaultLimit: number;
  };
  /** HTTP request body cap (bytes); exceeding gives 413 `E_BATCH_TOO_LARGE` */
  http: {
    maxBodyBytes: number;
  };
  log: {
    level: LogLevel;
  };
}

export type DeepPartial<T> = {
  [Key in keyof T]?: T[Key] extends object ? DeepPartial<T[Key]> : T[Key];
};

export type PartialServerConfig = DeepPartial<ServerConfig>;

/* ---------- Defaults (item-by-item consistent with the §6.1 example) ---------- */

export const SERVER_CONFIG_DEFAULTS: ServerConfig = {
  port: 6180,
  host: '127.0.0.1',
  dataDir: './rtdb-data',
  retentionDays: 0,
  archiveDir: '',
  archiveBeforeDelete: false,
  quality: { store: 'all', onReject: 'reject' },
  auth: {
    enabled: false,
    mode: 'token',
    token: '',
    tokenFile: './rtdb.token',
    username: 'admin',
    password: '',
    passwordHash: '',
    bootstrapUsername: 'admin',
    bootstrapPassword: 'admin',
    write: true,
    query: true,
    usersFile: '',
    tokensFile: '',
  },
  admin: { enabled: true, staticDir: '', exposePaths: false },
  cors: { allowedOrigins: [] },
  monitor: { diskPath: '', diskWarnPercent: 70, diskCriticalPercent: 80 },
  rollup: {
    enabled: false,
    targetDatabase: 'rollup',
    sourceDatabases: [],
    windowMs: 60_000,
    intervalMs: 60_000,
    lookbackWindows: 3,
    aggregate: 'avg',
  },
  compat: {
    influx: {
      enabled: true,
      metricPrefix: '',
      tagFolding: 'metric',
      fieldFolding: 'metric',
      duplicatePolicy: 'last',
      maxBodyBytes: 26_214_400,
      defaultOrg: '',
      allowQueryCredentials: false,
      rejectNoSync: false,
      influxql: 'read-only',
      versionHeader: '2.7.8',
      cardinalityWarnThreshold: 100_000,
    },
  },
  write: {
    walEnabled: true,
    receivedTime: true,
    formatVersion: 2,
    fsyncPolicy: 'wal',
    blockTargetPoints: 16_384,
    blockMinPoints: 1_024,
    flushIntervalMs: 5_000,
    maxBufferBytes: 268_435_456,
    maxPendingPoints: 2_000_000,
    maxBatch: 1_000_000,
    minFreeBytes: 0,
  },
  storage: { segment: { maxBytes: 209_715_200, maxPerDay: 1_000 } },
  cache: { blocks: 256, fdGroups: 32 },
  query: { defaultLimit: 100_000 },
  http: { maxBodyBytes: 67_108_864 },
  log: { level: 'info' },
};

/* ---------- Loading ---------- */

/**
 * Runtime configuration file, relative to the process working directory. The repository and the release
 * package both ship a `conf` directory next to `bin/`, so starting from the root picks this file up
 * automatically; `--config` / `RTDB_CONFIG` point at another file instead.
 */
export const DEFAULT_CONFIG_FILE_PATH = 'conf/rtdb-server.json';

export interface LoadServerConfigOptions {
  configFilePath?: string;
  env?: NodeJS.ProcessEnv;
  overrides?: PartialServerConfig;
}

export function loadServerConfig(options: LoadServerConfigOptions = {}): ServerConfig {
  const env = options.env ?? process.env;
  const raw = structuredClone(SERVER_CONFIG_DEFAULTS) as unknown as JsonObject;

  const configFilePath = options.configFilePath ?? env.RTDB_CONFIG ?? findDefaultConfigFile();
  if (configFilePath !== undefined && configFilePath.length > 0) {
    mergeDeep(raw, readConfigFile(configFilePath));
  }
  applyEnvironment(raw, env);
  if (options.overrides !== undefined) mergeDeep(raw, options.overrides as unknown as JsonObject);

  return normalizeServerConfig(raw);
}

/** Absolute path of the runtime config file when it exists; `undefined` keeps the built-in defaults */
function findDefaultConfigFile(): string | undefined {
  const candidate = resolve(DEFAULT_CONFIG_FILE_PATH);
  return existsSync(candidate) ? candidate : undefined;
}

function readConfigFile(filePath: string): JsonObject {
  const absolutePath = resolve(filePath);
  let text: string;
  try {
    text = readFileSync(absolutePath, 'utf8');
  } catch (error) {
    throw new RtdbError(ERROR_CODE.Io, `Failed to read config file: ${absolutePath} (${(error as Error).message})`);
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(text) as unknown;
  } catch (error) {
    throw new RtdbError(ERROR_CODE.Internal, `Failed to parse config file: ${absolutePath} (${(error as Error).message})`);
  }
  if (!isPlainObject(parsed)) {
    throw new RtdbError(ERROR_CODE.Internal, `Config file root node must be an object: ${absolutePath}`);
  }
  return parsed;
}

function applyEnvironment(raw: JsonObject, env: NodeJS.ProcessEnv): void {
  setNumberAt(raw, ['port'], env.RTDB_PORT);
  setStringAt(raw, ['host'], env.RTDB_HOST);
  setStringAt(raw, ['dataDir'], env.RTDB_DATA_DIR);
  setNumberAt(raw, ['retentionDays'], env.RTDB_RETENTION_DAYS);
  setStringAt(raw, ['quality', 'store'], env.RTDB_QUALITY_STORE);
  setStringAt(raw, ['quality', 'onReject'], env.RTDB_QUALITY_ON_REJECT);
  setBooleanAt(raw, ['write', 'receivedTime'], env.RTDB_WRITE_RECEIVED_TIME);
  setNumberAt(raw, ['write', 'formatVersion'], env.RTDB_WRITE_FORMAT_VERSION);
  setBooleanAt(raw, ['auth', 'enabled'], env.RTDB_AUTH_ENABLED);
  setStringAt(raw, ['auth', 'token'], env.RTDB_TOKEN);
  setStringAt(raw, ['auth', 'username'], env.RTDB_AUTH_USERNAME);
  setStringAt(raw, ['auth', 'password'], env.RTDB_AUTH_PASSWORD);
  setStringAt(raw, ['auth', 'bootstrapUsername'], env.RTDB_AUTH_BOOTSTRAP_USERNAME);
  setStringAt(raw, ['auth', 'bootstrapPassword'], env.RTDB_AUTH_BOOTSTRAP_PASSWORD);
  setStringAt(raw, ['auth', 'usersFile'], env.RTDB_AUTH_USERS_FILE);
  setStringAt(raw, ['auth', 'tokensFile'], env.RTDB_AUTH_TOKENS_FILE);
  setBooleanAt(raw, ['admin', 'enabled'], env.RTDB_ADMIN_ENABLED);
  setBooleanAt(raw, ['admin', 'exposePaths'], env.RTDB_ADMIN_EXPOSE_PATHS);
  setStringListAt(raw, ['cors', 'allowedOrigins'], env.RTDB_CORS_ALLOWED_ORIGINS);
  setBooleanAt(raw, ['rollup', 'enabled'], env.RTDB_ROLLUP_ENABLED);
  setStringAt(raw, ['rollup', 'targetDatabase'], env.RTDB_ROLLUP_TARGET_DATABASE);
  setStringListAt(raw, ['rollup', 'sourceDatabases'], env.RTDB_ROLLUP_SOURCE_DATABASES);
  setNumberAt(raw, ['rollup', 'windowMs'], env.RTDB_ROLLUP_WINDOW_MS);
  setNumberAt(raw, ['rollup', 'intervalMs'], env.RTDB_ROLLUP_INTERVAL_MS);
  setNumberAt(raw, ['rollup', 'lookbackWindows'], env.RTDB_ROLLUP_LOOKBACK_WINDOWS);
  setStringAt(raw, ['rollup', 'aggregate'], env.RTDB_ROLLUP_AGGREGATE);
  setBooleanAt(raw, ['compat', 'influx', 'enabled'], env.RTDB_COMPAT_INFLUX_ENABLED);
  setStringAt(raw, ['compat', 'influx', 'metricPrefix'], env.RTDB_COMPAT_INFLUX_METRIC_PREFIX);
  setStringAt(raw, ['compat', 'influx', 'tagFolding'], env.RTDB_COMPAT_INFLUX_TAG_FOLDING);
  setStringAt(raw, ['compat', 'influx', 'fieldFolding'], env.RTDB_COMPAT_INFLUX_FIELD_FOLDING);
  setStringAt(raw, ['compat', 'influx', 'duplicatePolicy'], env.RTDB_COMPAT_INFLUX_DUPLICATE_POLICY);
  setNumberAt(raw, ['compat', 'influx', 'maxBodyBytes'], env.RTDB_COMPAT_INFLUX_MAX_BODY_BYTES);
  setStringAt(raw, ['compat', 'influx', 'defaultOrg'], env.RTDB_COMPAT_INFLUX_DEFAULT_ORG);
  setBooleanAt(raw, ['compat', 'influx', 'allowQueryCredentials'], env.RTDB_COMPAT_INFLUX_ALLOW_QUERY_CREDENTIALS);
  setBooleanAt(raw, ['compat', 'influx', 'rejectNoSync'], env.RTDB_COMPAT_INFLUX_REJECT_NO_SYNC);
  setStringAt(raw, ['compat', 'influx', 'influxql'], env.RTDB_COMPAT_INFLUX_INFLUXQL);
  setStringAt(raw, ['compat', 'influx', 'versionHeader'], env.RTDB_COMPAT_INFLUX_VERSION_HEADER);
  setNumberAt(raw, ['compat', 'influx', 'cardinalityWarnThreshold'], env.RTDB_COMPAT_INFLUX_CARDINALITY_WARN_THRESHOLD);
  if (env.RTDB_LOG_LEVEL !== undefined && isLogLevel(env.RTDB_LOG_LEVEL)) {
    setAtPath(raw, ['log', 'level'], env.RTDB_LOG_LEVEL);
  }
}

/** Per-field lenient coercion (invalid values fall back to defaults) to avoid bad config causing runtime type confusion */
function normalizeServerConfig(raw: JsonObject): ServerConfig {
  const defaults = SERVER_CONFIG_DEFAULTS;
  const auth = readObject(raw, 'auth');
  const quality = readObject(raw, 'quality');
  const admin = readObject(raw, 'admin');
  const cors = readObject(raw, 'cors');
  const monitor = readObject(raw, 'monitor');
  const rollup = readObject(raw, 'rollup');
  const compat = readObject(raw, 'compat');
  const influxCompat = readObject(compat, 'influx');
  const write = readObject(raw, 'write');
  const storage = readObject(raw, 'storage');
  const segment = readObject(storage, 'segment');
  const cache = readObject(raw, 'cache');
  const query = readObject(raw, 'query');
  const http = readObject(raw, 'http');
  const log = readObject(raw, 'log');
  const mode = auth.mode;

  return {
    port: asInteger(raw.port, defaults.port),
    host: asString(raw.host, defaults.host),
    dataDir: asString(raw.dataDir, defaults.dataDir),
    retentionDays: asInteger(raw.retentionDays, defaults.retentionDays),
    archiveDir: asString(raw.archiveDir, defaults.archiveDir),
    archiveBeforeDelete: asBoolean(raw.archiveBeforeDelete, defaults.archiveBeforeDelete),
    quality: {
      store:
        quality.store === 'all' || quality.store === 'good-uncertain' || quality.store === 'good'
          ? quality.store
          : defaults.quality.store,
      onReject: quality.onReject === 'drop' ? 'drop' : defaults.quality.onReject,
    },
    auth: {
      enabled: asBoolean(auth.enabled, defaults.auth.enabled),
      mode: isAuthMode(mode) ? mode : defaults.auth.mode,
      token: asString(auth.token, defaults.auth.token),
      tokenFile: asString(auth.tokenFile, defaults.auth.tokenFile),
      username: asString(auth.username, defaults.auth.username),
      password: asString(auth.password, defaults.auth.password),
      passwordHash: asString(auth.passwordHash, defaults.auth.passwordHash),
      bootstrapUsername: asString(auth.bootstrapUsername, defaults.auth.bootstrapUsername),
      bootstrapPassword: asString(auth.bootstrapPassword, defaults.auth.bootstrapPassword),
      write: asBoolean(auth.write, defaults.auth.write),
      query: asBoolean(auth.query, defaults.auth.query),
      usersFile: asString(auth.usersFile, defaults.auth.usersFile),
      tokensFile: asString(auth.tokensFile, defaults.auth.tokensFile),
    },
    admin: {
      enabled: asBoolean(admin.enabled, defaults.admin.enabled),
      staticDir: asString(admin.staticDir, defaults.admin.staticDir),
      exposePaths: asBoolean(admin.exposePaths, defaults.admin.exposePaths),
    },
    cors: { allowedOrigins: asStringList(cors.allowedOrigins, defaults.cors.allowedOrigins) },
    monitor: {
      diskPath: asString(monitor.diskPath, defaults.monitor.diskPath),
      diskWarnPercent: clampPercent(monitor.diskWarnPercent, defaults.monitor.diskWarnPercent),
      diskCriticalPercent: clampPercent(monitor.diskCriticalPercent, defaults.monitor.diskCriticalPercent),
    },
    rollup: {
      enabled: asBoolean(rollup.enabled, defaults.rollup.enabled),
      targetDatabase: asString(rollup.targetDatabase, defaults.rollup.targetDatabase),
      sourceDatabases: asStringList(rollup.sourceDatabases, defaults.rollup.sourceDatabases),
      windowMs: clampIntegerInRange(rollup.windowMs, 1_000, 86_400_000, defaults.rollup.windowMs),
      intervalMs: clampIntegerInRange(rollup.intervalMs, 1_000, 3_600_000, defaults.rollup.intervalMs),
      lookbackWindows: clampIntegerInRange(rollup.lookbackWindows, 1, 1_440, defaults.rollup.lookbackWindows),
      aggregate: isRollupAggregate(rollup.aggregate) ? rollup.aggregate : defaults.rollup.aggregate,
    },
    compat: {
      influx: {
        enabled: asBoolean(influxCompat.enabled, defaults.compat.influx.enabled),
        metricPrefix: asString(influxCompat.metricPrefix, defaults.compat.influx.metricPrefix),
        tagFolding: influxCompat.tagFolding === 'ignore' ? 'ignore' : 'metric',
        fieldFolding: influxCompat.fieldFolding === 'reject' ? 'reject' : 'metric',
        duplicatePolicy: influxCompat.duplicatePolicy === 'first' ? 'first' : 'last',
        maxBodyBytes: Math.max(1_024, asInteger(influxCompat.maxBodyBytes, defaults.compat.influx.maxBodyBytes)),
        defaultOrg: asString(influxCompat.defaultOrg, defaults.compat.influx.defaultOrg),
        allowQueryCredentials: asBoolean(
          influxCompat.allowQueryCredentials,
          defaults.compat.influx.allowQueryCredentials,
        ),
        rejectNoSync: asBoolean(influxCompat.rejectNoSync, defaults.compat.influx.rejectNoSync),
        influxql: influxCompat.influxql === 'off' ? 'off' : 'read-only',
        versionHeader: asString(influxCompat.versionHeader, defaults.compat.influx.versionHeader),
        cardinalityWarnThreshold: Math.max(
          0,
          asInteger(influxCompat.cardinalityWarnThreshold, defaults.compat.influx.cardinalityWarnThreshold),
        ),
      },
    },
    write: {
      walEnabled: asBoolean(write.walEnabled, defaults.write.walEnabled),
      receivedTime: asBoolean(write.receivedTime, defaults.write.receivedTime),
      formatVersion: write.formatVersion === 1 ? 1 : defaults.write.formatVersion,
      fsyncPolicy: write.fsyncPolicy === 'none' ? 'none' : defaults.write.fsyncPolicy,
      blockTargetPoints: asInteger(write.blockTargetPoints, defaults.write.blockTargetPoints),
      blockMinPoints: asInteger(write.blockMinPoints, defaults.write.blockMinPoints),
      flushIntervalMs: asInteger(write.flushIntervalMs, defaults.write.flushIntervalMs),
      maxBufferBytes: asInteger(write.maxBufferBytes, defaults.write.maxBufferBytes),
      maxPendingPoints: asInteger(write.maxPendingPoints, defaults.write.maxPendingPoints),
      maxBatch: asInteger(write.maxBatch, defaults.write.maxBatch),
      minFreeBytes: Math.max(0, asInteger(write.minFreeBytes, defaults.write.minFreeBytes)),
    },
    storage: {
      segment: {
        maxBytes: asInteger(segment.maxBytes, defaults.storage.segment.maxBytes),
        maxPerDay: asInteger(segment.maxPerDay, defaults.storage.segment.maxPerDay),
      },
    },
    cache: {
      blocks: asInteger(cache.blocks, defaults.cache.blocks),
      fdGroups: asInteger(cache.fdGroups, defaults.cache.fdGroups),
    },
    query: { defaultLimit: asInteger(query.defaultLimit, defaults.query.defaultLimit) },
    http: { maxBodyBytes: asInteger(http.maxBodyBytes, defaults.http.maxBodyBytes) },
    log: { level: isLogLevel(log.level) ? log.level : defaults.log.level },
  };
}

/* ---------- Validation (§6.5 semantic conflicts → startup failure) ---------- */

export function validateServerConfig(config: ServerConfig): void {
  // 0 = a random port assigned by the system (test / container scenario extension; §6.2.5 official values are 1~65535)
  if (!Number.isInteger(config.port) || config.port < 0 || config.port > 65_535) {
    throw new RtdbError(ERROR_CODE.Internal, `Invalid port (should be 0~65535, 0 = random port): ${config.port}`);
  }
  if (!isLoopbackHost(config.host) && !config.auth.enabled) {
    throw new RtdbError(
      ERROR_CODE.Auth,
      `Listen address ${config.host} is not loopback; authentication must be enabled (auth.enabled=true)`,
    );
  }
  if (config.write.blockMinPoints > config.write.blockTargetPoints) {
    throw new RtdbError(
      ERROR_CODE.Internal,
      `blockMinPoints(${config.write.blockMinPoints}) must not exceed blockTargetPoints(${config.write.blockTargetPoints})`,
    );
  }
  if (config.write.maxBatch < 1) {
    throw new RtdbError(ERROR_CODE.Internal, `write.maxBatch must be ≥ 1: ${config.write.maxBatch}`);
  }
  const needsPassword = config.auth.mode === 'basic' || config.auth.mode === 'both';
  if (config.auth.enabled && needsPassword && config.auth.password.length === 0 && config.auth.passwordHash.length === 0) {
    throw new RtdbError(
      ERROR_CODE.Auth,
      `${config.auth.mode} auth mode requires a password (auth.password or auth.passwordHash)`,
    );
  }
}

/** Loopback address check (IPv4 127.x, IPv6 ::1, localhost) */
export function isLoopbackHost(host: string): boolean {
  const normalized = host.trim().toLowerCase();
  if (normalized === 'localhost' || normalized === '::1' || normalized === '0:0:0:0:0:0:0:1') return true;
  return /^127(\.\d{1,3}){3}$/.test(normalized);
}

/**
 * Directory string reported by `GET /api/v1/databases/:db`.
 *
 * The default is a path **relative to the process working directory** (`rtdb-data/plant_a`), so the console
 * shows where the data sits inside the runtime layout without disclosing the host layout. `admin.exposePaths`
 * switches to the resolved absolute directory for operator tooling. When the data root lives outside the
 * working directory (or on another Windows drive) the relative form would leak as many `..` segments as the
 * absolute one, so the configured `{dataDir}/{database}` is reported instead.
 */
export function reportedDatabaseDirectory(config: ServerConfig, measuredDirectory: string, database: string): string {
  if (config.admin.exposePaths) return measuredDirectory;
  const relativePath = relative(process.cwd(), measuredDirectory);
  if (relativePath.length === 0) return '.';
  if (isAbsolute(relativePath) || relativePath.startsWith('..')) return join(config.dataDir, database);
  return relativePath;
}

/* ---------- Mapping to engine options ---------- */

export function toEngineOptions(config: ServerConfig): EngineOptions {
  return {
    dataDir: config.dataDir,
    retentionDays: config.retentionDays,
    archiveBeforeDelete: config.archiveBeforeDelete,
    archiveDir: config.archiveDir.length > 0 ? config.archiveDir : undefined,
    qualityStore: config.quality.store,
    qualityOnReject: config.quality.onReject,
    segmentMaxBytes: config.storage.segment.maxBytes,
    segmentMaxPerDay: config.storage.segment.maxPerDay,
    blockTargetPoints: config.write.blockTargetPoints,
    blockMinPoints: config.write.blockMinPoints,
    flushIntervalMs: config.write.flushIntervalMs,
    maxBufferBytes: config.write.maxBufferBytes,
    maxPendingPoints: config.write.maxPendingPoints,
    cacheBlocks: config.cache.blocks,
    cacheFdGroups: config.cache.fdGroups,
    walEnabled: config.write.walEnabled,
    receivedTime: config.write.receivedTime,
    formatVersion: config.write.formatVersion,
    fsyncPolicy: config.write.fsyncPolicy,
    minFreeBytes: config.write.minFreeBytes,
    rollup: config.rollup,
  };
}

/* ---------- Internal utilities ---------- */

type JsonObject = Record<string, unknown>;

function isPlainObject(value: unknown): value is JsonObject {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function readObject(container: JsonObject, key: string): JsonObject {
  const value = container[key];
  return isPlainObject(value) ? value : {};
}

function mergeDeep(target: JsonObject, source: JsonObject): void {
  for (const [key, sourceValue] of Object.entries(source)) {
    if (sourceValue === undefined) continue;
    const targetValue = target[key];
    if (isPlainObject(sourceValue) && isPlainObject(targetValue)) {
      mergeDeep(targetValue, sourceValue);
      continue;
    }
    target[key] = sourceValue;
  }
}

function setAtPath(raw: JsonObject, path: readonly string[], value: unknown): void {
  let cursor = raw;
  for (let index = 0; index < path.length - 1; index += 1) {
    const key = path[index];
    const next = cursor[key];
    if (!isPlainObject(next)) cursor[key] = {};
    cursor = cursor[key] as JsonObject;
  }
  cursor[path[path.length - 1]] = value;
}

function setNumberAt(raw: JsonObject, path: readonly string[], value: string | undefined): void {
  if (value === undefined || value.length === 0) return;
  const numeric = Number(value);
  if (!Number.isFinite(numeric)) return;
  setAtPath(raw, path, numeric);
}

function setBooleanAt(raw: JsonObject, path: readonly string[], value: string | undefined): void {
  if (value === undefined || value.length === 0) return;
  const normalized = value.trim().toLowerCase();
  if (normalized === 'true' || normalized === '1') setAtPath(raw, path, true);
  else if (normalized === 'false' || normalized === '0') setAtPath(raw, path, false);
}

function setStringAt(raw: JsonObject, path: readonly string[], value: string | undefined): void {
  if (value === undefined || value.length === 0) return;
  setAtPath(raw, path, value);
}

/** Comma-separated list, e.g. `RTDB_CORS_ALLOWED_ORIGINS=https://a.example,https://b.example` */
function setStringListAt(raw: JsonObject, path: readonly string[], value: string | undefined): void {
  if (value === undefined || value.length === 0) return;
  const items = value
    .split(',')
    .map((item) => item.trim())
    .filter((item) => item.length > 0);
  if (items.length > 0) setAtPath(raw, path, items);
}

function asStringList(value: unknown, fallback: readonly string[]): string[] {
  if (!Array.isArray(value)) return [...fallback];
  return value.filter((item): item is string => typeof item === 'string' && item.trim().length > 0);
}

function asInteger(value: unknown, fallback: number): number {
  const numeric = typeof value === 'number' ? value : Number(value);
  return Number.isFinite(numeric) ? Math.trunc(numeric) : fallback;
}

/** Integer percentage clamped to 1..100 (out-of-range values saturate instead of disabling the monitor) */
function clampPercent(value: unknown, fallback: number): number {
  const clamped = Math.min(100, Math.max(1, asInteger(value, fallback)));
  return Number.isFinite(clamped) ? clamped : fallback;
}

/** Integer clamped to [min, max] (rollup window / interval / lookback; out-of-range saturates) */
function clampIntegerInRange(value: unknown, min: number, max: number, fallback: number): number {
  const parsed = asInteger(value, fallback);
  return Math.min(max, Math.max(min, parsed));
}

function isRollupAggregate(value: unknown): value is RollupAggregate {
  return typeof value === 'string' && (ROLLUP_AGGREGATES as readonly string[]).includes(value);
}

function asBoolean(value: unknown, fallback: boolean): boolean {
  if (typeof value === 'boolean') return value;
  if (value === 1 || value === '1' || value === 'true') return true;
  if (value === 0 || value === '0' || value === 'false') return false;
  return fallback;
}

function asString(value: unknown, fallback: string): string {
  return typeof value === 'string' ? value : fallback;
}
