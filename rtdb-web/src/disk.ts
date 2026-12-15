// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Disk monitoring helpers for the status dashboard.
 *
 * The server classifies the configured monitoring path as `ok` / `warning` / `critical`; the console
 * only maps that state to a banner level and the threshold that was crossed.
 */

import type { RtdbStatusDisk } from './api.ts';

export interface DiskAlert {
  level: 'warning' | 'critical';
  /** Threshold percentage that the current usage reached */
  thresholdPercent: number;
}

/** Map a status disk block to its alert banner; `null` when healthy or unavailable */
export function resolveDiskAlert(disk: RtdbStatusDisk | null | undefined): DiskAlert | null {
  if (disk === null || disk === undefined) return null;
  if (disk.state === 'critical') return { level: 'critical', thresholdPercent: disk.criticalPercent };
  if (disk.state === 'warning') return { level: 'warning', thresholdPercent: disk.warnPercent };
  return null;
}
