// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Scheduled rollup (downsampling) into a summary database (optimization plan §9.2.4).
 *
 * Every `intervalMs` the engine aggregates the completed `windowMs` buckets of the trailing
 * `lookbackWindows` windows for every numeric metric of the selected source databases and writes
 * them into `targetDatabase` under the same metric names. Writes are ordinary idempotent writes
 * keyed by `(metric, windowStart)`, so a tick that repeats already-written windows only produces
 * duplicates; no checkpoint file is needed.
 */

/* ---------- Constants and types ---------- */

export type RollupAggregate = 'avg' | 'sum' | 'min' | 'max' | 'count' | 'last';

export const ROLLUP_AGGREGATES: readonly RollupAggregate[] = ['avg', 'sum', 'min', 'max', 'count', 'last'];

export interface RollupOptions {
  /** Master switch; default false */
  enabled: boolean;
  /** Summary database receiving the rolled-up points; default `rollup` */
  targetDatabase: string;
  /** Source databases; empty = every existing database except the target (discovered on each tick) */
  sourceDatabases: string[];
  /** Aggregate window width in ms (epoch aligned); default 60000 */
  windowMs: number;
  /** Timer interval in ms; default 60000 */
  intervalMs: number;
  /** Number of trailing completed windows recomputed per tick; default 3 */
  lookbackWindows: number;
  /** Aggregate primitive; default `avg` (time-weighted average) */
  aggregate: RollupAggregate;
}

export const ROLLUP_DEFAULTS: RollupOptions = {
  enabled: false,
  targetDatabase: 'rollup',
  sourceDatabases: [],
  windowMs: 60_000,
  intervalMs: 60_000,
  lookbackWindows: 3,
  aggregate: 'avg',
};

export const ROLLUP_CLAMPS = {
  windowMs: { min: 1_000, max: 86_400_000 },
  intervalMs: { min: 1_000, max: 3_600_000 },
  lookbackWindows: { min: 1, max: 1_440 },
} as const;

/** Result of one rollup tick (returned by `RtdbEngine.runRollup`) */
export interface RollupResult {
  enabled: boolean;
  /** Exclusive end of the completed windows processed by this tick (= start of the current window) */
  windowStart: number;
  /** Inclusive start of the processed range */
  rangeStart: number;
  /** Source databases considered by this tick (existing databases, target excluded) */
  sourceDatabases: string[];
  /** Number of metrics that produced at least one rollup point */
  metrics: number;
  /** Number of rollup points sent to the target database */
  points: number;
  /** Points accepted by the target database (after the engine write path) */
  accepted: number;
}

const DATABASE_NAME_PATTERN = /^[a-zA-Z][a-zA-Z0-9_]{0,62}$/;

function clampInteger(value: unknown, min: number, max: number, fallback: number): number {
  // 0 is treated like a missing value so the Go zero-valued RollupOptions normalizes identically
  if (typeof value !== 'number' || !Number.isFinite(value) || value === 0) return fallback;
  const truncated = Math.trunc(value);
  if (truncated < min) return min;
  if (truncated > max) return max;
  return truncated;
}

/**
 * Normalize rollup options leniently: invalid values fall back to the defaults, numeric values are
 * clamped to `ROLLUP_CLAMPS`, source databases are de-duplicated and the target is excluded.
 */
export function normalizeRollupOptions(input?: Partial<RollupOptions>): RollupOptions {
  const raw = input ?? {};
  const targetCandidate = typeof raw.targetDatabase === 'string' ? raw.targetDatabase : '';
  const targetDatabase = DATABASE_NAME_PATTERN.test(targetCandidate) ? targetCandidate : ROLLUP_DEFAULTS.targetDatabase;
  const sourceDatabases: string[] = [];
  if (Array.isArray(raw.sourceDatabases)) {
    for (const candidate of raw.sourceDatabases) {
      if (typeof candidate !== 'string') continue;
      if (!DATABASE_NAME_PATTERN.test(candidate)) continue;
      if (candidate === targetDatabase) continue;
      if (sourceDatabases.includes(candidate)) continue;
      sourceDatabases.push(candidate);
    }
  }
  const aggregate =
    typeof raw.aggregate === 'string' && (ROLLUP_AGGREGATES as readonly string[]).includes(raw.aggregate)
      ? (raw.aggregate as RollupAggregate)
      : ROLLUP_DEFAULTS.aggregate;
  return {
    enabled: typeof raw.enabled === 'boolean' ? raw.enabled : ROLLUP_DEFAULTS.enabled,
    targetDatabase,
    sourceDatabases,
    windowMs: clampInteger(raw.windowMs, ROLLUP_CLAMPS.windowMs.min, ROLLUP_CLAMPS.windowMs.max, ROLLUP_DEFAULTS.windowMs),
    intervalMs: clampInteger(
      raw.intervalMs,
      ROLLUP_CLAMPS.intervalMs.min,
      ROLLUP_CLAMPS.intervalMs.max,
      ROLLUP_DEFAULTS.intervalMs,
    ),
    lookbackWindows: clampInteger(
      raw.lookbackWindows,
      ROLLUP_CLAMPS.lookbackWindows.min,
      ROLLUP_CLAMPS.lookbackWindows.max,
      ROLLUP_DEFAULTS.lookbackWindows,
    ),
    aggregate,
  };
}
