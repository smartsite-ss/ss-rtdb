# 08 — Operations & maintenance

## 1. On-disk layout

```
{dataDir}/
├── lock                      # data-root ownership (pid)
├── rtdb-users.json           # user directory (scrypt hashes)
├── rtdb-tokens.json          # API token directory (hashes only)
├── archive/                  # cold archives: {db}/yyyyMMdd.tar.gz
└── {database}/
    ├── retention.json        # per-database retention override + optional per-metric-prefix rules
    ├── metrics.json          # database metric inventory (derived cache; aggregates the day inventories)
    ├── aliases.json          # metric aliases for read-side type migration (optional operator config)
    ├── tag-index.json        # inverted tag index (derived cache; rebuilt from metrics.json)
    └── 20261017/             # day directory — the unit of retention / backup / damage isolation
        ├── 20261017-000.seg  # capacity segment (sealed segments are read-only & immutable)
        ├── 20261017-000.idx  # per-segment index snapshot (rebuildable from the .seg)
        ├── 20261017-001.seg  # rolled over when the previous one hit storage.segment.maxBytes
        ├── 20261017-001.idx
        ├── 20261017.metrics  # day metric inventory sidecar (derived cache, rebuildable; written on new keys)
        └── 20261017.wal      # write-ahead log (current day only; truncated after flush)
```

Two-level design:

- **Day directory** (`yyyyMMdd/`) = the unit of retention, backup and damage isolation. Retention
  deletes the whole directory; copying it backs up that day completely.
- **Capacity segment** (`yyyyMMdd-NNN.seg`) = the physical I/O and recovery unit. Rolling happens only
  at block boundaries, so a block never spans two segments. Three-digit zero padding keeps
  lexicographic order equal to time order, and the date prefix keeps files identifiable outside their
  directory.
- **Out-of-order backfill** = late historical points are split into a block of their own data day and
  appended as a fresh capacity segment in that day's directory; sealed segments are never rewritten or
  re-sorted, and day-directory pruning still returns every point (see 11 §5).
- **Day metric inventory** (`yyyyMMdd.metrics`) = a derived, rebuildable sidecar listing the distinct
  metric names of that day's segments; `GET /api/v1/databases/{db}` reports its union as `metricCount`
  (see 04 §5.1). It is ignored and rebuilt when missing, stale or corrupt, is written for the active day too
  when a new key appears or the file is missing, and travels with the day directory through backup, archive
  and restore. `open()` preloads and merges the inventories for every recovered database, including a
  WAL-only day. Contract:
  `spec/format/day-metrics-v1.md`.
- **Database metric inventory** (`metrics.json`) = the union of every persisted day sidecar (day numbers,
  fingerprints and distinct metric names), giving `GET /api/v1/databases/{db}` a fast `metricCount` path
  (see 04 §5.1). `open()` preloads the union in the same startup pass; later day sidecar writes, cleanup
  and day-directory deletion cascade into it within the same
  engine operation (day files first, then the database file); a write failure only logs a warning and marks
  it for rebuild. If manual day-directory edits or sidecar changes desynchronise the two levels, repair them
  with `rtdbctl metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>]` (see 03 §2.14). Since v2 the
  database inventory also carries per-metric display data in `metricInfo` (name / probed value type /
  label / unit / tags), read and written through `GET` / `PUT /api/v1/metrics/{db}/metadata` (see 04 §5.1).
  Contract: `spec/format/database-metrics-v1.md`.
- **Metric aliases** (`aliases.json`) = optional operator-managed mapping `old metric -> target metric`
  for read-side type migration: segment bytes are never rewritten, every query primitive resolves the
  alias (transitively, max 16 hops; cycles fall back to the requested name) and results keep the
  requested metric name. Maintained offline with `rtdbctl alias` (see 03 §2.15); the running server
  caches the map per database, so restart after edits. Copied by full and range backups. Contract:/n  `spec/format/files-v1.md` §8.2.
- **Tag index** (`tag-index.json`) = derived inverted cache built from the `metricInfo` tags of
  `metrics.json`: each `(key, value)` pair maps to the sorted metric names carrying it, tied to the
  `metrics.json` fingerprint. It is refreshed on every metadata write, rebuilt on demand when missing
  or stale, and safe to delete. Tag-only `POST /api/v1/query/batch` selection reads it directly.
  Contract: `spec/format/files-v1.md` §8.3.

### 1.1 Segment creation and rolling rules

A new `.seg` is created at exactly three moments:

1. **First write**: the database has no active segment for the day (new database / new day / first block
   after a restart). The sequence continues from the largest existing one plus 1 (a restart never
   overwrites existing files); the segment is created exclusively (`wx+`), gets its 32 B header and an
   fsync.
2. **Day rollover**: when a block's timestamp enters a new local day, the next day directory and segment
   are **pre-created synchronously** (mkdir + create, <1 ms) and the old segment is sealed automatically —
   day boundaries stay complete for day-pruned queries. Backfilling into a **historical day** uses the same
   branch: drained points are already split by data day, so the historical block pre-creates a fresh segment
   in that day's directory while sealed segments stay immutable.
3. **Capacity rollover**: before appending a block, `bytesWritten + estimated block bytes >
   storage.segment.maxBytes` (default 200 MiB) seals the old segment and creates the next sequence.

Three exceptions where no roll happens:

- **Empty segments never roll**: a segment without any block keeps receiving appends. Otherwise a single
  block larger than 200 MiB would trigger endless rolling;
- **A block never spans segments**: it goes entirely into the current segment, or rolling happens and it
  goes entirely into the next one. `maxBytes` is therefore a **soft limit** — a file may exceed it by at
  most one block (≤ `blockTargetPoints` points);
- **Sequence exhausted**: once the day reaches `maxPerDay` (bounded by the format limit 999), rolling
  stops and appends continue into the current segment — exceeding the soft limit is preferred over
  losing data.

Sealing terminates a segment; it can never be appended afterwards (copying it out = backup). Triggers:
capacity rollover, day rollover, shutdown `close()`. Actions: write the footer (16 B, CRC over header +
index offset) → write the in-segment index region → fsync → close the write handle → atomically rewrite
the `.idx` mirror. A missing or corrupt `.idx` is rebuilt by startup recovery from a block scan; a process
killed before sealing still reads fine, but that segment has no `.idx` mirror and its index is rebuilt in
memory during recovery. The `.idx` mirror is written for format version 1 only; format version 2
(`write.formatVersion: 2`) seals without `.idx` and detects sealing by scanning blocks and probing the
footer (see 11 §2.5 and `spec/format/segment-v2.md`).

## 2. The data-root lock

One `dataDir` may be opened by **one process at a time**. Implications:

- Do not run `rtdb-server` and an embedded `RtdbEngine` against the same directory — the second one
  fails with `E_DB_LOCKED`.
- **All offline `rtdbctl` commands** (`size`, `repair`, `restore`, `archive`, and `retention` without a
  `days` argument) need exclusive access. Stop the server first:

```bash
systemctl stop ss-rtdb
rtdbctl repair plant_a
systemctl start ss-rtdb
```

- A lock owned by a dead process is detected (pid liveness check) and taken over automatically.
- Multiple databases inside one data root are fine: they are written concurrently by the same process.

## 3. Backup

```bash
# whole database
rtdbctl backup plant_a /mnt/backups/2026-10-17
# -> /mnt/backups/2026-10-17/plant_a

# day range (inclusive; --from/--to take yyyyMMdd, a missing side means earliest/latest day)
rtdbctl backup plant_a /mnt/backups/2026-09 --from 20260901 --to 20260930
# -> /mnt/backups/2026-09/plant_a (with manifest.json; restored by merging those days)
```

Or through the API / SDK:

```bash
curl -X POST "http://127.0.0.1:6180/api/v1/backup/plant_a" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"targetDir":"/mnt/backups/2026-10-17"}'

curl -X POST "http://127.0.0.1:6180/api/v1/backup/plant_a" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"targetDir":"/mnt/backups/2026-09","startDay":"2026-09-01","endDay":"2026-09-30"}'
```

- The server **does not need to be stopped**: sealed segments are immutable, so the copy is consistent.
- Because a day directory is self-contained, **copying one day directory = a complete backup of that
  day**. `cp -a {dataDir}/{db}/20261017 /backup/` is a valid day-level backup.
- A **day-range backup** copies only the matching day directories (plus the database-level
  `retention.json`) and writes `manifest.json` into the backup directory. Restoring it **merges**: same-day
  directories are replaced, days outside the range are kept — use it to re-inject a few days without
  wiping the rest of the history. A whole-database backup has no manifest and still restores by
  replacement.
- No day directory in the range, `startDay` after `endDay`, or an invalid date → `400 E_INVALID_RANGE`;
  an existing target database directory is replaced wholesale (re-backing up to the same target is
  idempotent).
- `rsync`/`cp`/snapshot tooling all work; there is no proprietary dump format.

## 4. Restore

```bash
systemctl stop ss-rtdb

# whole database from a backup directory
rtdbctl restore plant_a /mnt/backups/2026-10-17

# or a single archived day
rtdbctl restore plant_a --archive 20261015

systemctl start ss-rtdb
```

Restore semantics depend on the backup type:

- **Whole-database backup** (no `manifest.json`) → **replace-style**: the target database directory is
  replaced by the backup content, then that database's startup recovery and WAL replay are re-run.
- **Day-range backup** (with `manifest.json`) → **merge-style**: only the recorded day directories are
  written (same-day replaced as a group), days outside the range and the live retention policy are kept,
  then startup recovery and WAL replay run as usual. `rtdbctl restore` prints `mode: merge` plus the days
  written; a corrupt manifest fails loudly instead of degrading into a whole-database replacement.

Verify afterwards:

```bash
rtdbctl size plant_a --by-day
rtdbctl metrics plant_a
```

## 5. Archiving (cold storage)

```bash
rtdbctl archive plant_a            # list existing archives
rtdbctl archive plant_a 20261015   # pack that day to {dataDir}/archive/plant_a/20261015.tar.gz
```

To archive automatically instead of deleting, set in the config file:

```json
{ "retentionDays": 90, "archiveBeforeDelete": true, "archiveDir": "/var/lib/ss-rtdb/archive" }
```

`archiveDir` must be on the **same volume** as `dataDir` (the implementation packs by directory).

## 6. Retention

- Global default: `retentionDays` in the config file (`0` = keep forever).
- Per-database override: `rtdbctl retention plant_a 90` or `PUT /api/v1/retention/plant_a`, persisted
  to `{dataDir}/{db}/retention.json` and surviving restarts.
- The sweep runs on a timer and **deletes whole day directories** that are fully expired. Only sealed,
  non-current day directories are removed, so it never competes with active writes.
- Per-metric-prefix overrides: `retention.json` accepts an optional `prefixes` array
  (`[{"prefix":"temp.","retentionDays":7}]`, up to 256 rules, prefix 1..512 UTF-8 bytes). For each
  metric the longest matching prefix rule wins, then the database `retentionDays`, then the global
  default (`0` = keep forever).
- Read the effective value offline with `rtdbctl retention plant_a` (shows
  `(not set; the global default applies)` when no override exists).
- Force a sweep now from Form A: `await rtdb.runRetention()`; both Node and Go run the sweep on the
  hourly background timer.

Retention is also why day directories exist: an online sweep deletes a day directory only when **all**
metrics in it are expired. Days with mixed expiry are physically cleaned by the offline
`rtdbctl compact --expire` command, which rewrites each segment dropping only expired blocks (kept
blocks are copied byte-for-byte, `.seg`/`.idx` replaced atomically, days with a non-empty WAL skipped;
see 03 §2.16 and `spec/format/files-v1.md` §8.4).

## 7. Repair

```bash
systemctl stop ss-rtdb
rtdbctl repair plant_a            # whole database
rtdbctl repair plant_a 20261017   # one day
rtdbctl repair plant_a --recover-wal   # explicitly salvage complete records embedded in malformed WAL lines
systemctl start ss-rtdb
```

`repair` is **idempotent** and safe to re-run. It:

1. truncates half-written block tails whose CRC fails,
2. rebuilds missing/stale `.idx` mirrors from the `.seg` files,
3. re-applies the WAL and discards an unparseable WAL tail.

By default malformed middle WAL lines stay strict: `repair` fails with `E_CORRUPT_SEGMENT` and points at
`--recover-wal`, dropping no data silently. Only with `--recover-wal` does it scan malformed lines for complete
valid records, keep them, and rewrite the file atomically (report fields `recoveredWalEntries` /
`discardedCorruptWalBytes`; contract in `spec/format/walfile-v1.md` §4.1).

Checksums and CRCs mean corruption is confined to the damaged block; sealed segments are immutable, so
already-written data is never rewritten.

### After the disk filled up

1. Stop the service immediately (`systemctl stop ss-rtdb`) so the write side stops failing or crash-looping.
2. Free or expand space and verify the available bytes exceed the reserve threshold.
3. If startup reported `E_CORRUPT_SEGMENT` (malformed WAL line), run `rtdbctl repair <db> --recover-wal` for each affected database to salvage the complete records embedded in the line, then start the service.
4. For the long term enable `write.minFreeBytes` (for example a few GB) as a low-watermark guard so writes fail with `500 E_IO` and can be retried before the disk is actually full instead of producing failed-write fragments.

## 8. Crash recovery

On every start (or after `restore`):

1. Scan each database's day directories and load / rebuild the index of every capacity segment (`-NNN.idx`).
2. Replay the current day's WAL, de-duplicating against the segment tail by timestamp.
3. Truncate any half block (CRC failure) and log a warning.

**Consistency promise**: at any instant a point is either inside a segment file (blocks are `fsync`ed
before the WAL safe point is advanced) or still inside the WAL (group-`fsync`ed on every append). With
`fsyncPolicy='wal'` (the default) neither a process crash nor a power loss loses points;
`fsyncPolicy='none'` is only for scenarios where data can be reloaded. Sealed segment data is permanently
safe. Clients only need to retry a failed batch — writes are idempotent by
`(metric, timestamp)`.

When a WAL append or `fsync` fails, the write side truncates every day file touched by the batch back to its
pre-append length (removing the batch lines), so a full disk leaves no half line behind; if that rollback
itself fails, the instance is poisoned and refuses further writes until restarted. If a malformed WAL line
still remains (for example after a hard kill), default startup recovery fails with `E_CORRUPT_SEGMENT` and
§7's `rtdbctl repair <db> --recover-wal` repairs it explicitly.

Out-of-window writes (backfill) never mutate a sealed segment: the write side splits the drained points
into single-day blocks, and historical points land in a fresh capacity segment in their own day directory;
queries prune day directories by timestamp range and merge the segments, preferring points already in a
segment on collisions (see 11 §5).

## 9. Monitoring

| Endpoint | Auth | Use |
| -------- | ---- | --- |
| `GET /healthz` | none | Liveness probe → `{"status":"ok"}` |
| `GET /metrics` | none | Prometheus text exposition |
| `GET /api/v1/status` | none | Full JSON runtime report |
| `GET /api/v1/databases`, `/api/v1/metrics/:db` | query | Inventory |

Suggested alerts on `GET /api/v1/status`:

| Signal | Why |
| ------ | --- |
| `wal.pendingBytes` / `wal.pendingPoints` growing | Sink cannot keep up; expect `429`s soon. If `wal.outstandingBatches` grows monotonically with no `429`s, the FIFO head is pinned by the small buffer of an idle metric (an idle metric is force-released after 12 consecutive fallback sweeps; a still-growing metric that never reaches `blockMinPoints` is force-released after at most 180 sweeps, see 11 §6.2) |
| `write.pointsPerSec` far below the ingest rate | Backpressure or client slowdown |
| `cache.blockHitRate` dropping | Raise `cache.blocks` |
| `query.p99Ms` rising | Consider larger blocks or more `cache.blocks` |
| `segments.bytesToday` | Capacity planning / retention sizing |
| `disk.usedPercent` / `disk.state` | Filesystem holding the monitoring path approaching or crossing its thresholds (70% warning / 80% critical by default via `monitor.diskWarnPercent` / `monitor.diskCriticalPercent`); clean up or expand ahead of time |
| `gc.maxMs` | Long GC pauses → check heap pressure |

`/api/v1/status` and `/metrics` share the engine statistics snapshot: the metric count is cached by
first-seen metric generation and rebuilt when a new metric appears or retention/restore changes the
disk view. `segments.bytesToday` is cached for at most 1 second and invalidated on writes, scheduled
flushes and retention/restore. The byte total may therefore lag by up to one second, but status scrapes
no longer slow down linearly with the accumulated block count.

`write.backfilled` (`rtdb_write_backfilled_total` on `/metrics`) counts accepted points classified as
out-of-order backfill this session (at acceptance the timestamp is strictly earlier than the metric
session's high-water mark, including backfill points replayed from the WAL at start-up); blocks and
segments containing backfill points set the block `backfill` and segment-header `hasBackfillBlock`
flags (see 11 §2.1 / §2.2). The process families `rtdb_process_cpu_*` / `rtdb_process_memory_*` are
sampled by each runtime's own process and exposed identically through `/metrics` and
`status.cpu` / `status.memory` on both Node and Go.

Prometheus scrape example:

```yaml
scrape_configs:
  - job_name: ss-rtdb
    static_configs:
      - targets: ['127.0.0.1:6180']
    metrics_path: /metrics
```

systemd liveness (with a start-failure limit so a boot-time failure cannot restart forever and flood the journal):

```ini
[Unit]
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
ExecStart=/usr/bin/node packages/server/src/main.ts
ExecStop=/bin/kill -TERM $MAINPID
Restart=on-failure
WatchdogSec=0
```

### 9.1 Disk alerts and monitoring baselines

Disk alerts come from the `monitor` section (thresholds clamped to 1..100):

| Key | Default | Effect |
| --- | ------- | ------ |
| `monitor.diskPath` | `""` | Monitored path; empty = the filesystem holding `dataDir` (production `dataDir=/home/ss-rtdb/rtdb-data` monitors the `/home` partition) |
| `monitor.diskWarnPercent` | `70` | Reaching this usage yields `status.disk.state='warning'` and `rtdb_disk_state=1` on `/metrics` |
| `monitor.diskCriticalPercent` | `80` | Reaching this usage yields `status.disk.state='critical'` and `rtdb_disk_state=2`; an unmeasurable path reports `rtdb_disk_state=3` |
| `write.minFreeBytes` | `0` | Independent hard write threshold (disabled by default): when > 0, a write batch is rejected with `500 E_IO` before touching the WAL while the data-root filesystem has less free space, so clients see a retryable failure before the disk is actually full |

`usedPercent` is `usedBytes / (usedBytes + availableBytes)` (the same convention as `df Use%`).

Suggested baselines for `GET /api/v1/status` and `/metrics`:

| Signal | Baseline / rule | Action |
| ------ | --------------- | ------ |
| `disk.usedPercent` (`rtdb_disk_used_percent`) | Normal below `diskWarnPercent` (default 70%); `warning` 70–80%; `critical` ≥ 80% | Clean up archives / history or expand; with `retentionDays` disabled data grows without bound |
| `wal.outstandingBatches` (`rtdb_wal_outstanding_batches`) | Steady state returns to 0 within each flush interval (default `write.flushIntervalMs=5000`); short bursts are normal. If it stays >0 with no `429`s, the FIFO head is pinned by an idle metric's small buffer (an idle metric is force-released after 12 consecutive fallback sweeps; a still-growing metric that never reaches `blockMinPoints` is force-released after at most 180 sweeps, see 11 §6.2); watch `wal.pendingBytes` and safe-point log hints alongside | When it stays elevated, check disk / flush latency and metric activity |
| `segments.bytesToday` (`rtdb_segments_bytes_today`) | Cumulative bytes written today, reset daily; baseline = the previous day's total and recent hourly average (production observation on 2026-12-15: 171 MB for the previous day, ~206.8 MB by 13:15 today ≈ 15.7 MB/h ≈ 376 MB/day) | Compare against available space to estimate remaining days (14 GB available ≈ 37 days) and set retention and disk alerts accordingly |
| Block size (`rtdb_block_points` / `rtdb_block_avg_points`) | `histogram` buckets 64/256/1024/4096/16384/65536/+Inf over blocks appended to segments since engine open (`_count` = blocks, `_sum` = total points), plus the average points per block; steady-state `rtdb_block_avg_points` should stay close to `write.blockTargetPoints`, and a persistently low value means blocks are being shattered by fallback/forced flushes (lower compression ratio), which can be located with the block-size histogram of `rtdbctl diagnose` | Track write compression and block formation; before changing block-formation settings run a shadow measurement, then tune `write.blockTargetPoints` / `blockMinPoints` |

Production disk snapshot on 2026-12-15: `/home/ss-rtdb` ~4.0 GB (including the undeleted `discarded-wal-20261212` archive of ~3.0 GB), `/` 59 GB at 76% used with ~14 GB available; six active system databases wrote ~206.8 MB that day. Note that `retentionDays:0` keeps data forever (the hourly retention sweep only deletes days older than the configured policy), so capacity planning must rely on the baseline alerts above.

Prometheus alert rule example:

```yaml
groups:
  - name: ss-rtdb-disk
    rules:
      - alert: RtdbDiskWarning
        expr: rtdb_disk_state == 1
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "ss-rtdb disk usage crossed the warning threshold"
      - alert: RtdbDiskCritical
        expr: rtdb_disk_state == 2
        for: 1m
        labels: { severity: critical }
        annotations:
          summary: "ss-rtdb disk usage crossed the critical threshold"
      - alert: RtdbDiskMetricsUnavailable
        expr: rtdb_disk_state == 3
        for: 10m
        labels: { severity: warning }
        annotations:
          summary: "ss-rtdb cannot measure the monitored disk path"
      - alert: RtdbWalSafePointStalled
        expr: min_over_time(rtdb_wal_outstanding_batches[10m]) > 0
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "ss-rtdb WAL outstanding batches never returned to 0"
```

## 10. Sizing and tuning

| Goal | Knob |
| ---- | ---- |
| Fewer, larger files (better compression) | ↑ `write.blockTargetPoints` (4 096…65 536) |
| Lower write latency on sparse metrics | ↓ `write.blockTargetPoints`, ↑ `write.flushIntervalMs` |
| Cap file size for backup/rsync friendliness | ↓ `storage.segment.maxBytes` (16 MiB…4 GiB) |
| Hot query performance | ↑ `cache.blocks` (16…4 096) |
| Durability vs. throughput | `write.fsyncPolicy: 'wal'` (safe) vs `'none'` (fast, OS-flushed) |
| Memory ceiling under burst | `write.maxBufferBytes`, `write.maxPendingPoints` (→ `429` instead of OOM) |
| Query memory ceiling | Query primitives scan **block cluster by block cluster**: `count exact` / aggregate / `queryAt` / `range` in either direction; memory grows with hit clusters and aggregate windows, not with the hit point count (effective 2026-10-18) |
| Segment index cache ceiling | One block index per segment (~120 B per block), globally capped at 400 000 entries (tens of MB) with LRU eviction; sealed segments are parsed once and reused, active segments only scan the appended blocks (effective 2026-10-18) |
| Block count under high write rates | ↑ `write.flushIntervalMs` (default 5 s): blocks ≈ metrics × 86400 / `flushIntervalMs`×1000, i.e. 17 280 blocks per metric per day; the block count drives index size and active-segment scan cost, so raise this first on write-heavy instances |
| Event-loop blocking under high write rates | The fallback flush runs in slices (yield every 2 metrics, one `fsync` per sweep): measured at 20k points/s, the worst single-sweep stall dropped from ~210–275 ms to ≤58 ms; residual spikes ≈ the write batches themselves (a 20k-point batch costs ~40–65 ms), which can be smoothed with smaller client batches or a larger `flushIntervalMs` |
| Diagnose where the bytes go | `rtdbctl diagnose [<db>] --json` reports blocks, points/block, block-header ratio, intra-segment index ratio, `.idx` mirror ratio, codec mix and flag mix per day/library; read-only, no lock |
| Drop the per-block receive-time window | `write.receivedTime: false` omits the 16 B receive window (flag bit3) on new blocks; saves 16 B per block and drops the `received` query field for those blocks |
| Keep history bounded without losing long-term trends | Set a short `retentionDays` on the raw database and enable `rollup` to write `avg`/`sum`/... of completed `windowMs` windows into a summary database (`rollup.targetDatabase`, metadata label/unit/tags copied; `rollup.sourceDatabases` empty = all non-target databases). Ticks recompute the trailing `rollup.lookbackWindows` completed windows and rely on idempotent duplicate writes, so no checkpoint file exists; rollup points are stored as ordinary f64 v1 blocks |
| Reblock historical small blocks (better compression) | With the server stopped, run `rtdbctl reblock <db> [<yyyyMMdd>] [--apply]` (see 03 §2.17): rewrites the selected days' segments at the target block size (default `write.blockTargetPoints`, or `--target-points`; `--format-version 2` upgrades to v2); days with a non-empty WAL or a backfill sidecar are skipped; without `--apply` it is a dry run reporting before/after bytes and savings |

Reference budgets: idle footprint well under 100 MB RSS; 10 000 mixed-period metrics stay under ~500 MB.
Query-side memory is decoupled from the hit point count (see the table above); long-range queries no
longer grow linearly with the points hit.
Targets: ≥50 000 points/s sustained write; ≥10× compression on full 16 384-point blocks; a 7-day range
query on one metric ≈ ≤300 ms cold / ≤50 ms warm.

## 11. Migrating between forms

The data directory format is identical for both forms.

- **A → B**: stop the embedding application, then start `rtdb-server` with `dataDir` pointing at the
  same directory. No conversion step.
- **B → A**: stop the server, then open `RtdbEngine` on the same directory.
- Never run both at once against one directory (`E_DB_LOCKED`).

## 12. Routine checklist

```bash
# daily
rtdbctl status
rtdbctl backup plant_a /mnt/backups/$(date +%F)

# weekly (maintenance window)
systemctl stop ss-rtdb
rtdbctl repair plant_a
rtdbctl size plant_a --by-day
systemctl start ss-rtdb

# quarterly
rtdbctl token list                 # revoke stale tokens
rtdbctl user list                  # remove unused accounts
rtdbctl archive plant_a            # review cold archives
```

## 13. Next steps

- [09 — Developer guide](./09-developer-guide.md)

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-17 | Revision-history section introduced (earlier revisions of this page predate the log) | DeepSeek-V4.1-Flash |
| 2026-10-17 | Rewrote the consistency promise: a point is either in a segment (segment fsync precedes the WAL safe point) or in the WAL (group fsync per append); with `fsyncPolicy='wal'` neither a crash nor a power loss loses points | DeepSeek-V4.1-Flash |
| 2026-10-17 | Added §1.1 segment creation and rolling rules: three creation triggers (first write with sequence continuation / day rollover pre-creation / capacity rollover), three no-roll exceptions (empty segment, block never spans segments i.e. soft limit, sequence exhausted keeps appending), sealing actions and `.idx` rebuild wording | DeepSeek-V4.1-Flash |
| 2026-10-18 | §10 capacity tuning adds a "query memory ceiling" row: query primitives scan block cluster by block cluster, decoupling memory from the hit point count (`count exact` / aggregate / `queryAt` / descending `range` no longer materialize every hit point) | GLM-5.3-Flash |
| 2026-10-18 | §10 capacity tuning adds "segment index cache ceiling" and "block count under high write rates" rows: per-segment index caching (sealed segments reuse the parsed `.idx`, active segments scan only appended blocks, globally capped at 400 000 entries) and the blocks ≈ metrics × 86400/`flushIntervalMs`×1000 relationship | DeepSeek-V4.1-Flash |
| 2026-10-18 | §10 adds an "event-loop blocking under high write rates" row: the fallback flush is sliced (yield every 2 metrics, one `fsync` per sweep); measured at 20k points/s the worst single-sweep stall dropped from ~210–275 ms to ≤58 ms | DeepSeek-V4.1-Flash |
| 2026-11-07 | §1 removes the unimplemented `.bfill` sidecar from the directory tree and documents out-of-order backfill; §8 recovery and backfill wording changed to day-split blocks plus a fresh segment in the historical day directory (sealed segments are never rewritten) | Tencent Hunyuan Hy |
| 2026-10-18 | §3 backup gains a day range (`rtdbctl backup --from/--to`, API `startDay`/`endDay`, `manifest.json`); §4 restore now distinguishes replacement (full) from merge (day range, data outside the range is kept) | DeepSeek-V4.1-Flash |
| 2026-12-12 | §9 documents the status statistics snapshot: the metric count is cached by first-seen generation and rebuilt on new metrics or retention/restore; `segments.bytesToday` is cached for at most 1 second and invalidated on writes, flushes and retention/restore | Tencent Hunyuan Hy |
| 2026-12-15 | §9 alert table adds the `wal.outstandingBatches` growth signal: the FIFO head can be pinned by an idle metric's small buffer (released automatically, see 11 §6.2) | DeepSeek-V4.1-Flash |
| 2026-12-15 | §9 alert table adds `disk.usedPercent` / `disk.state`; new §9.1 "Disk alerts and monitoring baselines" covers the `monitor` thresholds (70% / 80% defaults), the `wal.outstandingBatches` return-to-zero baseline, the `segments.bytesToday` write-volume baseline with the 2026-12-15 production snapshot, and a Prometheus alert rule example | DeepSeek-V4.1-Flash |
| 2026-12-16 | §9 / §10 update the WAL backlog signal: an idle metric is force-released after 12 fallback sweeps, while a still-growing metric that never reaches `blockMinPoints` is force-released after at most 180 sweeps; both alert descriptions now match 11 §6.2 | Tencent Hunyuan Hy |
| 2026-12-17 | §9 explains the `write.backfilled` / `rtdb_write_backfilled_total` backfill accounting and the block/segment flags; states that the process resource families are exposed identically by both Node and Go | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 directory tree gains `{yyyyMMdd}.metrics` (day metric inventory sidecar) and explains its derived/rebuildable nature, inactive-day-only persistence, and role in `metricCount` | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 adds the database-level `metrics.json` inventory: fast-path role for `metricCount`, same-operation cascade from day sidecars, warning-only write failures and `rtdbctl metadata rebuild` repair (see 03 §2.14) | Tencent Hunyuan Hy |
| 2026-12-19 | §1 updates the sidecar persistence rule: today / active days are written when a new key appears or the file is missing; metadata bodies hold only stable keys, so writes of known keys do not rewrite them | Tencent Hunyuan Hy |
| 2026-12-19 | §1 two-level metadata is now strictly preloaded during `open()`: WAL replay entries are grouped by local target day and merged as stable-key overlays into both metadata levels (including WAL-only days); failures degrade to a warning and are retried by `metricCount` | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 adds the v2 per-metric `metricInfo` (name / probed value type / label / unit / tags) and the `GET` / `PUT /api/v1/metrics/{db}/metadata` endpoints (see 04 §5.1); contract pointer updated to `spec/format/database-metrics-v1.md` v2.0 | Tencent Hunyuan Hy |
| 2026-12-24 | §7 / §8 / §9.1 add full-disk handling: WAL append-failure rollback and poisoning semantics, explicit `repair --recover-wal` salvage with the "after the disk filled up" steps, the `write.minFreeBytes` low-watermark guard, and `StartLimitIntervalSec=300` / `StartLimitBurst=5` in the systemd unit | DeepSeek-V4.1-Flash |
| 2026-12-28 | §10 tuning table adds the read-only `rtdbctl diagnose` block-level diagnostics and `write.receivedTime: false` (omit the 16 B per-block receive-time window) | DeepSeek-V4.1-Flash |
| 2026-12-28 | §10 tuning table adds the scheduled `rollup` row (short raw retention + summary database; idempotent trailing-window recomputation, metadata copy, f64 v1 blocks) | DeepSeek-V4.1-Flash |
| 2026-12-28 | §1 layout adds `aliases.json` (read-side metric aliases) and `tag-index.json` (derived inverted tag index); §6 documents `retention.json` prefix rules and offline `compact --expire` for mixed-expiry days; corrected the disk-snapshot note (both runtimes now run the hourly retention sweep) | DeepSeek-V4.1-Flash |
| 2026-12-29 | §1 sealing notes that the `.idx` mirror is written for format version 1 only; format version 2 (`write.formatVersion: 2`) seals without `.idx` and detects sealing by block scan + footer probe | DeepSeek-V4.1-Flash |
| 2026-12-29 | §9.1 monitoring baselines add the block-size histogram and average points per block (`rtdb_block_points` / `rtdb_block_avg_points`, synced on Node and Go) | DeepSeek-V4.1-Flash |
| 2026-12-29 | §10 tuning table adds the "Reblock historical small blocks" row pointing to the offline `rtdbctl reblock` command (dry run by default / `--apply` rewrite / skips WAL-non-empty and backfill days) | DeepSeek-V4.1-Flash |
