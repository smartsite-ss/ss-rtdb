// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Disk-space monitoring for `GET /api/v1/status` and `GET /metrics` (monitor.* configuration).
 *
 * Measures the filesystem that holds `monitor.diskPath` (empty = `dataDir`, so the default layout
 * watches the same mount as the data root, e.g. `/home`). Used percent follows GNU `df`:
 * `used / (used + available) * 100`, where used excludes the filesystem's reserved blocks and
 * available is the unprivileged `bavail`. The same math ships in Go (`diskusage*.go`).
 */

import { statfsSync } from 'node:fs';
import { resolve } from 'node:path';

import type { MonitorConfig, ServerConfig } from './config.ts';

/* ---------- Public types ---------- */

export type DiskState = 'ok' | 'warning' | 'critical';

export interface DiskUsageSnapshot {
  /** Resolved path whose filesystem was measured (`monitor.diskPath`, else `dataDir`) */
  path: string;
  /** Filesystem capacity in bytes (`blocks * bsize`; includes root-reserved blocks) */
  totalBytes: number;
  /** Used bytes (`(blocks - bfree) * bsize`) */
  usedBytes: number;
  /** Bytes available to unprivileged users (`bavail * bsize`) */
  availableBytes: number;
  /** `usedBytes / (usedBytes + availableBytes) * 100`, rounded to 2 decimals (matches `df` Use%) */
  usedPercent: number;
  /** Used-percent threshold at or above which `state` is `warning` */
  warnPercent: number;
  /** Used-percent threshold at or above which `state` is `critical` */
  criticalPercent: number;
  state: DiskState;
}

/* ---------- Classification ---------- */

/** Evaluate the configured thresholds; critical wins when both match */
export function classifyDiskState(usedPercent: number, warnPercent: number, criticalPercent: number): DiskState {
  if (usedPercent >= criticalPercent) return 'critical';
  if (usedPercent >= warnPercent) return 'warning';
  return 'ok';
}

/** Round to 2 decimals matching the status schema rule */
function roundPercent(value: number): number {
  return Math.round(value * 100) / 100;
}

/* ---------- Measurement ---------- */

/**
 * Measure the monitored filesystem. Returns `null` when the path cannot be inspected (missing path
 * or an unsupported platform), so the status endpoint reports `disk: null` instead of failing.
 */
export function measureDiskUsage(config: Pick<ServerConfig, 'dataDir'> & { monitor: MonitorConfig }): DiskUsageSnapshot | null {
  const path = resolve(config.monitor.diskPath.length > 0 ? config.monitor.diskPath : config.dataDir);
  let stats: ReturnType<typeof statfsSync>;
  try {
    stats = statfsSync(path);
  } catch {
    return null;
  }
  const blockSize = Number(stats.bsize);
  const blocks = Number(stats.blocks);
  const freeBlocks = Number(stats.bfree);
  const availableBlocks = Number(stats.bavail);
  if (!Number.isFinite(blockSize) || !Number.isFinite(blocks) || blockSize <= 0 || blocks <= 0) return null;

  const totalBytes = blocks * blockSize;
  const usedBytes = Math.max(0, (blocks - freeBlocks) * blockSize);
  const availableBytes = Math.max(0, availableBlocks * blockSize);
  const usable = usedBytes + availableBytes;
  const usedPercent = usable > 0 ? roundPercent((usedBytes / usable) * 100) : 0;

  return {
    path,
    totalBytes,
    usedBytes,
    availableBytes,
    usedPercent,
    warnPercent: config.monitor.diskWarnPercent,
    criticalPercent: config.monitor.diskCriticalPercent,
    state: classifyDiskState(usedPercent, config.monitor.diskWarnPercent, config.monitor.diskCriticalPercent),
  };
}
