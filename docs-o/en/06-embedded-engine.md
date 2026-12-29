# 06 — Embedded engine (Form A)

Form A embeds the engine directly in your Node process — like SQLite, there is no server, no port and
no network hop. Use it for a single application, an edge box, or anything where "one process owns the
data" is acceptable.

Switching later to Form B requires **no migration**: point `rtdb-server` at the same `dataDir`.

---

## 1. Install and open

```bash
npm install @ss/rtdb-core
```

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();

// … use it …

await rtdb.close();   // flushes, seals the active segment, truncates the WAL, releases the lock
```

Always `close()` on shutdown (register `SIGINT` / `SIGTERM` / `process.on('exit')` handlers). A crash
without `close()` is safe — recovery replays the WAL. With `fsyncPolicy='wal'` (the default) **no points
are lost**: the durability order is "blocks written to the segment → `fsync` the segment → advance the WAL
safe point", so at any instant a point is either inside a segment file (already fsynced) or still inside
the WAL (group-fsynced on every append) — the WAL is only truncated after the points it carried are durable
in a segment. If a WAL append or `fsync` fails, the engine truncates every day file touched by the batch back
to its pre-append length before returning the error (the failed batch enters no buffer and locks no metric
type); if that rollback itself fails, the instance refuses further writes (`E_IO`) until reopened.

### Data-root lock

`open()` acquires an exclusive **data-root lock** (`{dataDir}/lock`, containing the owning pid). A
second process opening the same directory fails with `E_DB_LOCKED`; a lock left by a dead process is
taken over automatically. Two databases *inside* one data root can be written concurrently from the
same process; two *processes* cannot share a data root.

If you need multi-process access, use Form B.

---

## 2. Engine options

All options are optional except `dataDir`.

| Option | Default | Meaning |
| ------ | ------- | ------- |
| `dataDir` | — | **Required.** Data root directory. |
| `retentionDays` | `0` | Global default retention in days; `0` = forever. Per-database override wins. |
| `archiveBeforeDelete` | `false` | `tar.gz` an expiring day directory before deleting it. |
| `archiveDir` | `{dataDir}/archive` | Archive destination (same volume). |
| `segmentMaxBytes` | `209715200` | Segment soft cap (200 MiB); clamped to 16 MiB…4 GiB. |
| `segmentMaxPerDay` | `1000` | Max segments per day directory. |
| `blockTargetPoints` | `16384` | Primary block-finalize trigger. |
| `blockMinPoints` | `1024` | Lower bound for the periodic finalize. |
| `flushIntervalMs` | `5000` | Periodic flush fallback (each sweep runs in slices: the event loop is yielded every 2 metrics, so a high write rate cannot stall the main thread for hundreds of milliseconds in one sweep). |
| `maxBufferBytes` | `268435456` | Memory watermark for buffered points → `E_RATE_LIMITED`. |
| `maxPendingPoints` | `2000000` | Unflushed point watermark → `E_RATE_LIMITED`. |
| `cacheBlocks` | `256` | LRU entries for decoded blocks. |
| `cacheFdGroups` | `32` | LRU entries for open segment handles. |
| `walEnabled` | `true` | Disable only for reloadable data. |
| `fsyncPolicy` | `wal` | `wal` = group fsync per WAL append, plus a segment fsync before the WAL safe point is advanced; `none` = rely on the OS (reloadable data only). |
| `minFreeBytes` | `0` | Disk low-watermark write guard (bytes, clamped to 0..1 PiB): when > 0, a batch is rejected with `E_IO` before touching the WAL while the data-root filesystem has less free space; `0` disables it (default). |
| `qualityStore` | `all` | Quality store threshold: `all` (Good/Uncertain/Bad all stored) \| `good-uncertain` (drop Bad) \| `good` (Good only). A per-database `{database}/quality.json` wins over this global value (read at startup, same style as `retention.json`). |
| `qualityOnReject` | `reject` | Below the threshold: `reject` fails the whole batch with `E_QUALITY_REJECTED` (nothing reaches the WAL); `drop` discards the point and increments `stats.write.qualityDropped`. |

Out-of-range values are clamped (see [02 — Configuration](./02-configuration.md#3-key-reference) for
the clamp table).

---

## 3. Writing

Before changing any state, `writeBatch` runs whole-batch validation, the disk low-watermark check
(`minFreeBytes`) and the backpressure checks: any failure rejects the whole batch (nothing reaches the WAL,
no metric type is locked, no counters change).

```ts
const { accepted } = await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
  { metricName: 'station01.valve.open',     timestamp: Date.now(), value: true },
  { metricName: 'station01.pump.state',     timestamp: Date.now(), value: 'running', quality: 0 },
  // quality is a u8 bit field (0x00 = Good; 0x82 = Bad · CommFailure); storage is decided by qualityStore
  // i64 uses bigint (or a number within ±2^53)
  { metricName: 'station01.counter.pulses', timestamp: Date.now(), value: 9007199254740991n },
]);
```

Type mapping (the metric locks its type on the **first** write):

| JS value | Stored type |
| -------- | ----------- |
| `number` | **f64** (JS numbers are doubles) |
| `bigint` | **i64** (capped at ±2^53) |
| `boolean` | **bool** |
| `string` | **string** (≤256 UTF-8 bytes) |

A later write with a different type throws `E_TYPE_MISMATCH`. Duplicate `(metric, timestamp)` pairs are
counted as duplicates, not as errors — retries are idempotent.

---

## 4. Querying (the four primitives)

```ts
// range — inclusive [start, end]
const series = await rtdb.queryRange('plant_a', 'station01.powerMeter.kwh', {
  start: startMs, end: endMs, limit: 100_000, order: 'asc',
});
// series: { metricName, points: [{ timestamp, value, quality? }], received?: { min, max } }
// received = server receive-time window (ms epoch, block/batch granularity; absent when no hit block carries one)

// last — latest point at or before `before` (omit = latest overall)
const last = await rtdb.queryLast('plant_a', 'station01.powerMeter.kwh', { before: endMs });

// at — batch point-in-time lookup (step = previous-value hold / linear = piecewise-linear; state: exact|interpolated|extrapolated|no-data)
// Results carry quality (omitted when Good): exact/extrapolated inherit the source point; interpolated
// takes the worse severity + source=Interpolated (0x20) + the worse point's reason
const atPoints = await rtdb.queryAt('plant_a', 'station01.powerMeter.kwh', {
  timestamps: [startMs, startMs + 60_000], mode: 'linear',
});

// count — index estimate by default, exact when requested
const count = await rtdb.queryCount('plant_a', 'station01.powerMeter.kwh',
  { start: startMs, end: endMs, exact: false });

// aggregate — six operators, avg is time-weighted
const windows = await rtdb.queryAggregate('plant_a', 'station01.powerMeter.kwh', {
  start: startMs, end: endMs, type: 'avg', windowMs: 60_000,
});
// [{ start, end, value, count }, ...]
```

More than 100 000 windows in a single `queryAggregate` throws `E_INVALID_RANGE`.
In `linear` mode `queryAt` rounds i64 metrics half away from zero (e.g. `-1.5` → `-2`) and still
returns i64; an empty `timestamps` array or more than 10 000 entries throws `E_INVALID_POINT`.

---

## 5. Management

```ts
await rtdb.listDatabases();                  // string[]
await rtdb.listMetrics('plant_a');           // MetricSummary[] — { metricName, firstTs, lastTs, valueType }
await rtdb.hasMetric('plant_a', 'm.kwh');    // boolean — existence only (cached per-segment name set); far cheaper than listMetrics
await rtdb.metricCount('plant_a');           // number — distinct metric names across all existing day directories plus buffered metrics
await rtdb.rebuildMetricMetadata('plant_a', { startDay: 20261001, endDay: 20261017 }); // repair manual two-level metadata drift
await rtdb.setRetention('plant_a', 90);      // persists {dataDir}/plant_a/retention.json
await rtdb.runRetention();                   // sweep now (also runs on a timer)
await rtdb.backup('plant_a', '/mnt/backups/2026-10-17');
await rtdb.restore('/mnt/backups/2026-10-17', 'plant_a');
const stats = await rtdb.stats();            // runtime metrics (see §7)
```

`setRetention` writes a per-database override that survives restarts; when absent, the global
`retentionDays` applies.

`metricCount(database)` returns the number of distinct metric names in the database (the union of all
existing day directories plus metrics buffered in memory; Go: `Engine.MetricCount(ctx, database)`),
excluding archived and retention-deleted days and returning `0` for an empty database. It is backed by
two levels of derived metadata: per-day `{yyyyMMdd}.metrics` sidecars and the database-level
`{database}/metrics.json` (see `spec/format/day-metrics-v1.md` and
`spec/format/database-metrics-v1.md`). The two metadata levels are preloaded during `open()` (including
stable metric names replayed from WAL and WAL-only days); afterwards the fast path reads the database
file and overlays today's / the active day's names plus buffered metrics; invalidation triggers a
cascaded rebuild. This is also the value reported as `metricCount` by the HTTP database detail endpoint.

`rebuildMetricMetadata(database, { startDay?, endDay? })` (Go: `Engine.RebuildMetricMetadata(ctx, database,
MetricMetadataRebuildOptions{StartDay, EndDay})`) repairs two-level metadata drift caused by manually adding
or removing day directories or editing a sidecar. Every existing day in the range is force-rebuilt from
segments (today and the active day are persisted as well); missing or invalid sidecars outside the range are
rebuilt as a fallback; the database file is then written atomically and engine caches are cleared. It returns
`{ database, startDay, endDay, rebuiltDays, metricCount }`; an invalid day or `startDay > endDay` throws
`E_INVALID_RANGE`. See `spec/format/database-metrics-v1.md` §6.3.

Read-side metric aliases and tag selection:/n/n```ts
rtdb.resolveMetricAlias('plant_a', 'old.metric');            // Go: Engine.ResolveMetricAlias(database, metric)
await rtdb.listMetricNamesByTags('plant_a', [['site', 'A']]); // Go: Engine.ListMetricNamesByTags(ctx, database, [][2]string)
```

`resolveMetricAlias` follows `{database}/aliases.json` transitively (max 16 hops; unknown names, cycles
and over-long chains return the requested name). `resolveMetricAlias` and the read primitives
(`queryRange`, `queryLast`, `queryLastMany`, `queryCount`, `queryAggregate`, `queryAt`, `hasMetric`)
resolve aliases; `listMetricNamesByTags` returns canonical metric names matching all tag pairs and uses
the derived `tag-index.json` cache (rebuilt when missing or stale). Offline maintenance helpers are
exported from the package entry points: Node `compactDatabase(dataDir, database, { expire, dateNumber?,
 defaultRetentionDays?, nowMs? })` plus `readMetricAliases` / `writeMetricAliases` /
`validateMetricAliasesRecord` / `hasMetricAliasCycle` / `encodeMetricAliasesFile` and the tag-index
helpers; Go `rtdbcore.CompactDatabase`, `rtdbcore.CompactionOptions`, `rtdbcore.CompactionSummary` and
the matching `rtdbcore/store` alias/tag-index functions. Formats: `spec/format/files-v1.md` §4.1 and
§8.2–§8.4.

---

## 6. Errors

```ts
import { ERROR_CODE, RtdbError, isRtdbError } from '@ss/rtdb-core';

try {
  await rtdb.writeBatch('plant_a', points);
} catch (error) {
  if (isRtdbError(error)) {
    console.error(error.code, error.message, error.details);
    if (error.code === ERROR_CODE.RateLimited) {
      await new Promise((r) => setTimeout(r, 1000));   // backpressure — retry later
    }
  }
  throw error;
}
```

Codes: `E_INVALID_POINT`, `E_INVALID_RANGE`, `E_BAD_METRIC_NAME`, `E_TYPE_MISMATCH`, `E_AUTH`,
`E_DB_NOT_FOUND`, `E_METRIC_NOT_FOUND`, `E_DB_LOCKED`, `E_BATCH_TOO_LARGE`, `E_RATE_LIMITED`, `E_IO`,
`E_CORRUPT_BLOCK`, `E_CORRUPT_SEGMENT`, `E_INTERNAL`.

---

## 7. Runtime metrics (`stats()`)

```ts
const stats = await rtdb.stats();
```

| Group | Fields |
| ----- | ------ |
| `uptimeMs`, `databases`, `metrics` | instance scale |
| `write` | `pointsPerSec`, `bufferedPoints`, `duplicatePoints`, `backfilledPoints`, `qualityDropped` |
| `wal` | `pendingBytes`, `pendingPoints`, `outstandingBatches`, `lastFsyncMs` |
| `segments` | `openFiles`, `bytesToday` |
| `cpu` | `percent` (percent of one core, may exceed 100), `systemPercent` (whole machine, 0–100), `userMs`, `systemMs` |
| `memory` | `rssMb`, `heapTotalMb`, `heapUsedMb`, `externalMb`, `systemTotalMb`, `systemPercent`, `heapPercent` |
| `cache` | `blocks`, `blockHitRate`, `heapUsedMb`, `externalMb` |
| `gc` | `count`, `totalMs`, `maxMs` |
| `query` | `count`, `p50Ms`, `p95Ms`, `p99Ms`, `maxMs` |

Watch `wal.pendingBytes` and `write.buffered` — sustained growth means the sink cannot keep up; watch
`cache.blockHitRate` to size `cacheBlocks`.

`cpu.percent` is the delta between two consecutive `stats()` calls with a 1-second sampling floor (denser
calls reuse the previous value); `cpu.userMs` / `cpu.systemMs` are cumulative since `open()`.
`memory.rssMb` is the process resident set, `memory.systemPercent` = RSS / host total memory, and
`memory.heapPercent` = `heapUsedMb` / `heapTotalMb`.
`write.backfilledPoints` counts accepted points classified as out-of-order backfill since `open()`
(timestamp earlier than the metric session's high-water mark, WAL replay included) and is exported as
`rtdb_write_backfilled_total` on `/metrics`.

---

## 8. Complete example

```ts
import { RtdbEngine, isRtdbError } from '@ss/rtdb-core';

const METRIC = 'station01.powerMeter.kwh';
const rtdb = new RtdbEngine({
  dataDir: './rtdb-data',
  retentionDays: 90,
  blockTargetPoints: 16_384,
});

async function main(): Promise<void> {
  await rtdb.open();

  // simulate one hour of one-second samples
  const end = Date.now();
  const start = end - 3_600_000;
  const points = [];
  for (let ts = start; ts <= end; ts += 1_000) {
    points.push({ metricName: METRIC, timestamp: ts, value: 1000 + Math.random() * 50 });
  }
  console.log('accepted', (await rtdb.writeBatch('plant_a', points)).accepted);

  // one-minute average over the last 10 minutes
  const windows = await rtdb.queryAggregate('plant_a', METRIC, {
    start: end - 600_000, end, type: 'avg', windowMs: 60_000,
  });
  for (const w of windows) console.log(new Date(w.start).toISOString(), w.value, w.count);

  console.log(await rtdb.stats());
}

main()
  .catch((error: unknown) => {
    if (isRtdbError(error)) console.error(`[${error.code}] ${error.message}`);
    else console.error(error);
    process.exitCode = 1;
  })
  .finally(async () => {
    await rtdb.close();
  });
```

## 9. Next steps

- [07 — Web admin console](./07-web-admin.md)
- [08 — Operations & maintenance](./08-operations.md)

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-17 | Revision-history section introduced (earlier revisions of this page predate the log) | DeepSeek-V4.1-Flash |
| 2026-10-17 | Corrected the crash-loss wording: with `fsyncPolicy='wal'` no points are lost (block append → segment fsync → WAL safe point; the former "lose at most ≤5 s" described the pre-fix behavior) | DeepSeek-V4.1-Flash |
| 2026-10-17 | `MetricSummary` returned by `listMetrics` now includes the `valueType` field | GLM-5.3-Flash |
| 2026-10-17 | `Series` returned by `queryRange` gains the optional `received` field (server receive-time window, block/batch granularity) | GLM-5.3-Flash |
| 2026-10-17 | `RtdbEngine` adds the fifth query primitive `queryAt` (batch point-in-time interpolated lookup, `step`/`linear`, `state` provenance markers; see the Interpolation Detailed Design) | GLM-5.3-Flash |
| 2026-10-18 | Adds `hasMetric(database, metricName)` (existence only, cached per-segment name sets); fixes `readBlockValueType` probing too few bytes, which made `listMetrics` re-probe every block of the same metric (the HTTP layer validates the metric on every query; measured ~1.4 s → ~0.15 s per endpoint) | DeepSeek-V4.1-Flash |
| 2026-10-18 | The periodic flush fallback now runs in slices: the event loop is yielded every 2 metrics and the whole sweep performs a single segment `fsync` (measured at 20k points/s: the worst single-sweep stall dropped from ~210–275 ms to ≤58 ms; the residual jitter comes from the write batches themselves) | DeepSeek-V4.1-Flash |
| 2026-10-18 | §7 `stats()` gains the `cpu` / `memory` groups (process CPU and memory usage) | DeepSeek-V4.1-Flash |
| 2026-10-18 | Quality flags wired in: §2 gains `qualityStore` / `qualityOnReject` (with the per-database `quality.json` override); §3 describes the u8 `quality` bit field; §4 documents `queryAt` quality propagation; §7 `stats().write` gains `qualityDropped` | DeepSeek-V4.1-Flash |
| 2026-12-17 | §4 adds the `queryAt` i64 rounding rule (half away from zero) and the `timestamps` cap error code; §7 `stats().write` gains `backfilledPoints` with its semantics | DeepSeek-V4.1-Flash |
| 2026-12-19 | §5 adds `metricCount(database)` (Go `Engine.MetricCount`): distinct metric names across existing day directories plus buffered metrics, backed by rebuildable per-day `.metrics` sidecars | DeepSeek-V4.1-Flash |
| 2026-12-19 | §5 adds the `rebuildMetricMetadata` (Go `Engine.RebuildMetricMetadata`) range-rebuild API and the two-level metadata description; contract in `spec/format/database-metrics-v1.md` | DeepSeek-V4.1-Flash |
| 2026-12-19 | §5 `metricCount` / `rebuildMetricMetadata` now persist today and the active day; a new metric key refreshes the derived files once, with only stable keys stored | Tencent Hunyuan Hy |
| 2026-12-19 | §5 documents that the two metadata levels are preloaded during `open()` (including WAL-replayed stable keys and WAL-only days); the `metricCount` fast-path wording follows | DeepSeek-V4.1-Flash |
| 2026-12-24 | §1 / §2 / §3 add WAL append-failure rollback (all touched day files are truncated back; a failed rollback makes the instance refuse further writes) and the `minFreeBytes` disk low-watermark write guard (default 0 disabled; below the threshold a batch fails with `E_IO` and no state changes) | DeepSeek-V4.1-Flash |
| 2026-12-28 | §5 adds `resolveMetricAlias` / `listMetricNamesByTags`, offline `compactDatabase` and the alias/tag-index helper exports (Node/Go), with format pointers | DeepSeek-V4.1-Flash |
