// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Prometheus text exposition of the §3.4 status metrics (S14).
 *
 * Purpose: expose every field of the `/api/v1/status` report over `GET /metrics` in the
 * Prometheus text format (version 0.0.4) so an external scraper can collect them.
 * Design points:
 *   - Zero dependencies: the text format is rendered by hand, no Prometheus client library.
 *   - One metric family per status field; names and label sets are stable and documented in
 *     the Detailed Design §3.4. Absolute byte / second units are used (the status report uses
 *     size suffixes and milliseconds, which are awkward for Prometheus).
 *   - Metric names, types and HELP text come from the shared catalog in `metrics-catalog.ts`
 *     (`metrics.json`), which the Go runtime embeds as well.
 *   - No database / metric labels: the status report is an aggregate, so samples carry no labels
 *     except the `quantile` label of the query latency family.
 */

import { metricDefinition } from './metrics-catalog.ts';
import { BLOCK_POINT_BUCKETS } from '../../core/src/engine.ts';

import type { DiskUsageSnapshot } from './disk-usage.ts';
import type { EngineStats } from '../../core/src/engine.ts';

/* ---------- Constants ---------- */

/** Prometheus text format content type (version 0.0.4), matching the prometheus/client_golang exposition */
export const PROMETHEUS_METRICS_CONTENT_TYPE = 'text/plain; version=0.0.4; charset=utf-8';

const BYTES_PER_MEBIBYTE = 1_048_576;
const MILLISECONDS_PER_SECOND = 1_000;

/* ---------- Public types ---------- */

export interface PrometheusMetricsInput {
  /** Engine runtime metrics (§3.4) */
  stats: EngineStats;
  /** Line Protocol tag fragments ignored this session (server-layer counter, not part of `EngineStats`) */
  tagsIgnored: number;
  /** InfluxDB compatibility counters (null when the compatibility layer is disabled) */
  compat?: InfluxCompatCounters | null;
  /** Disk usage of the monitored filesystem (null = unavailable; emitted as zero bytes and state 3) */
  disk?: DiskUsageSnapshot | null;
}

/** Minimal structural copy of the compat counters to keep `metrics.ts` free of handler imports */
export interface InfluxCompatCounters {
  requests: number;
  writePoints: number;
  duplicates: number;
  truncatedPoints: number;
  rejectedLines: number;
  tagsFolded: number;
  tagsDropped: number;
  influxqlQueries: number;
  unmappedMetrics: number;
  cardinalityWarn: boolean;
}

interface PrometheusSample {
  /** Pre-rendered label block (e.g. `quantile="0.5"`), omitted when empty */
  labels?: string;
  value: number;
}

/* ---------- Rendering ---------- */

/**
 * Render the §3.4 status metrics as a Prometheus text exposition body.
 * The output always ends with a trailing newline (required by the text format).
 */
export function encodePrometheusMetrics(input: PrometheusMetricsInput): string {
  const { stats, tagsIgnored, compat } = input;
  const lines: string[] = [];

  appendFamily(lines, 'rtdb_uptime_seconds', [{ value: stats.uptimeMs / MILLISECONDS_PER_SECOND }]);
  appendFamily(lines, 'rtdb_databases', [{ value: stats.databases }]);
  appendFamily(lines, 'rtdb_metrics', [{ value: stats.metrics }]);

  appendFamily(lines, 'rtdb_write_points_per_second', [{ value: stats.write.pointsPerSec }]);
  appendFamily(lines, 'rtdb_write_buffered_points', [{ value: stats.write.bufferedPoints }]);
  appendFamily(lines, 'rtdb_write_duplicate_points_total', [{ value: stats.write.duplicatePoints }]);
  appendFamily(lines, 'rtdb_write_backfilled_total', [{ value: stats.write.backfilledPoints }]);
  appendFamily(lines, 'rtdb_write_quality_dropped_total', [{ value: stats.write.qualityDropped }]);
  appendFamily(lines, 'rtdb_write_tags_ignored_total', [{ value: tagsIgnored }]);
  appendBlockPointHistogram(lines, stats.blocks);
  appendFamily(lines, 'rtdb_block_avg_points', [{ value: stats.blocks.avgPoints }]);

  appendFamily(lines, 'rtdb_wal_pending_bytes', [{ value: stats.wal.pendingBytes }]);
  appendFamily(lines, 'rtdb_wal_outstanding_batches', [{ value: stats.wal.outstandingBatches }]);
  appendFamily(lines, 'rtdb_wal_pending_points', [{ value: stats.wal.pendingPoints }]);
  appendFamily(lines, 'rtdb_wal_last_fsync_timestamp_seconds', [{ value: stats.wal.lastFsyncMs / MILLISECONDS_PER_SECOND }]);

  appendFamily(lines, 'rtdb_segments_open_files', [{ value: stats.segments.openFiles }]);
  appendFamily(lines, 'rtdb_segments_bytes_today', [{ value: stats.segments.bytesToday }]);

  const disk = input.disk ?? null;
  appendFamily(lines, 'rtdb_disk_total_bytes', [{ value: disk === null ? 0 : disk.totalBytes }]);
  appendFamily(lines, 'rtdb_disk_used_bytes', [{ value: disk === null ? 0 : disk.usedBytes }]);
  appendFamily(lines, 'rtdb_disk_available_bytes', [{ value: disk === null ? 0 : disk.availableBytes }]);
  appendFamily(lines, 'rtdb_disk_used_percent', [{ value: disk === null ? 0 : disk.usedPercent }]);
  appendFamily(lines, 'rtdb_disk_state', [{ value: disk === null ? 3 : diskStateCode(disk.state) }]);

  appendFamily(lines, 'rtdb_process_cpu_percent', [{ value: stats.cpu.percent }]);
  appendFamily(lines, 'rtdb_process_cpu_system_percent', [{ value: stats.cpu.systemPercent }]);
  appendFamily(lines, 'rtdb_process_cpu_user_seconds_total', [{ value: stats.cpu.userMs / MILLISECONDS_PER_SECOND }]);
  appendFamily(lines, 'rtdb_process_cpu_system_seconds_total', [{ value: stats.cpu.systemMs / MILLISECONDS_PER_SECOND }]);
  appendFamily(lines, 'rtdb_process_resident_memory_bytes', [{ value: stats.memory.rssMb * BYTES_PER_MEBIBYTE }]);
  appendFamily(lines, 'rtdb_process_memory_usage_percent', [{ value: stats.memory.systemPercent }]);
  appendFamily(lines, 'rtdb_process_heap_total_bytes', [{ value: stats.memory.heapTotalMb * BYTES_PER_MEBIBYTE }]);
  appendFamily(lines, 'rtdb_process_heap_usage_percent', [{ value: stats.memory.heapPercent }]);

  appendFamily(lines, 'rtdb_cache_blocks', [{ value: stats.cache.blocks }]);
  appendFamily(lines, 'rtdb_cache_block_hit_rate', [{ value: stats.cache.blockHitRate }]);
  appendFamily(lines, 'rtdb_process_heap_used_bytes', [{ value: stats.cache.heapUsedMb * BYTES_PER_MEBIBYTE }]);
  appendFamily(lines, 'rtdb_process_external_bytes', [{ value: stats.cache.externalMb * BYTES_PER_MEBIBYTE }]);

  appendFamily(lines, 'rtdb_gc_count_total', [{ value: stats.gc.count }]);
  appendFamily(lines, 'rtdb_gc_pause_total_seconds', [{ value: stats.gc.totalMs / MILLISECONDS_PER_SECOND }]);
  appendFamily(lines, 'rtdb_gc_pause_max_seconds', [{ value: stats.gc.maxMs / MILLISECONDS_PER_SECOND }]);

  appendFamily(lines, 'rtdb_query_count_total', [{ value: stats.query.count }]);
  appendFamily(lines, 'rtdb_query_duration_seconds', [
    { labels: 'quantile="0.5"', value: stats.query.p50Ms / MILLISECONDS_PER_SECOND },
    { labels: 'quantile="0.95"', value: stats.query.p95Ms / MILLISECONDS_PER_SECOND },
    { labels: 'quantile="0.99"', value: stats.query.p99Ms / MILLISECONDS_PER_SECOND },
  ]);
  appendFamily(lines, 'rtdb_query_duration_max_seconds', [{ value: stats.query.maxMs / MILLISECONDS_PER_SECOND }]);

  if (compat !== undefined && compat !== null) {
    appendFamily(lines, 'rtdb_compat_influx_requests_total', [{ value: compat.requests }]);
    appendFamily(lines, 'rtdb_compat_influx_write_points_total', [{ value: compat.writePoints }]);
    appendFamily(lines, 'rtdb_compat_influx_write_duplicates_total', [{ value: compat.duplicates }]);
    appendFamily(lines, 'rtdb_compat_influx_truncated_points_total', [{ value: compat.truncatedPoints }]);
    appendFamily(lines, 'rtdb_compat_influx_rejected_lines_total', [{ value: compat.rejectedLines }]);
    appendFamily(lines, 'rtdb_compat_influx_tags_folded_total', [{ value: compat.tagsFolded }]);
    appendFamily(lines, 'rtdb_compat_influx_tags_dropped_total', [{ value: compat.tagsDropped }]);
    appendFamily(lines, 'rtdb_compat_influx_influxql_queries_total', [{ value: compat.influxqlQueries }]);
    appendFamily(lines, 'rtdb_compat_influx_unmapped_metrics_total', [{ value: compat.unmappedMetrics }]);
    appendFamily(lines, 'rtdb_compat_influx_cardinality_warn', [{ value: compat.cardinalityWarn ? 1 : 0 }]);
  }

  return `${lines.join('\n')}\n`;
}

function appendFamily(lines: string[], name: string, samples: readonly PrometheusSample[]): void {
  const definition = metricDefinition(name);
  lines.push(`# HELP ${name} ${definition.help}`);
  lines.push(`# TYPE ${name} ${definition.type}`);
  for (const sample of samples) {
    if (sample.labels === undefined) {
      lines.push(`${name} ${formatMetricValue(sample.value)}`);
    } else {
      lines.push(`${name}{${sample.labels}} ${formatMetricValue(sample.value)}`);
    }
  }
}

/** Render the `rtdb_block_points` histogram family (`_bucket{le=…}`, `_sum`, `_count`) */
function appendBlockPointHistogram(lines: string[], blocks: EngineStats['blocks']): void {
  const name = 'rtdb_block_points';
  const definition = metricDefinition(name);
  lines.push(`# HELP ${name} ${definition.help}`);
  lines.push(`# TYPE ${name} ${definition.type}`);
  for (let index = 0; index < blocks.buckets.length; index += 1) {
    const bound = index < BLOCK_POINT_BUCKETS.length ? String(BLOCK_POINT_BUCKETS[index]) : '+Inf';
    lines.push(`${name}_bucket{le="${bound}"} ${formatMetricValue(blocks.buckets[index] ?? 0)}`);
  }
  lines.push(`${name}_sum ${formatMetricValue(blocks.sumPoints)}`);
  lines.push(`${name}_count ${formatMetricValue(blocks.count)}`);
}

/** Numeric encoding of `disk.state` for Prometheus (`unknown` when measurement is unavailable) */
function diskStateCode(state: DiskUsageSnapshot['state']): number {
  if (state === 'ok') return 0;
  if (state === 'warning') return 1;
  if (state === 'critical') return 2;
  return 3;
}

/** Render a sample value; the text format uses the Gleam-style `NaN` / `+Inf` / `-Inf` spellings */
function formatMetricValue(value: number): string {
  if (Number.isFinite(value)) return String(value);
  if (Number.isNaN(value)) return 'NaN';
  return value > 0 ? '+Inf' : '-Inf';
}
