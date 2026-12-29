# 11 — Storage format & write path (detailed design)

This page consolidates the design details of the on-disk format and the write path: the physical
segment layout, block encoding and codec selection, CRC scopes, the ten-step write pipeline, the WAL
line format and safe point, startup recovery, and every default constant with its clamp range.
The **generation and rolling rules** of segment files (when a new `.seg` is created) are covered in
[08 — Operations & maintenance](./08-operations.md) §1.1; this page only describes "what the files
look like and how data flows into them".

> Applicability: `@ss/rtdb-core` (Form A) and `rtdb-server` (Form B) are identical — both forms share
> the same engine and the same on-disk format, with no migration.

---

## 1. Data directory and file naming

```text
{dataDir}/
├── lock                        # single-process exclusive lock (one dataDir = one process at a time)
└── {database}/                 # one directory per database (directory-level isolation)
    ├── retention.json          # per-database retention override (optional; beats the global retentionDays)
    ├── quality.json            # per-database quality store override (optional, e.g. {"store":"good"}; beats quality.store)
    ├── metrics.json            # database metric metadata (derived cache, rebuildable; v2 carries per-metric metricInfo, see §1.1)
    ├── aliases.json            # metric aliases for read-side redirection (optional operator config, see spec files-v1 §8.2)
    ├── tag-index.json          # inverted tag index (derived cache built from metrics.json, see spec files-v1 §8.3)
    └── {yyyyMMdd}/             # one directory per day: retention / backup / quarantine unit
        ├── {yyyyMMdd}-NNN.seg  # capacity segment: physical IO / recovery unit; NNN is a 3-digit zero-padded sequence
        ├── {yyyyMMdd}-NNN.idx  # segment index mirror (a replaceable copy of the index region inside the .seg)
        ├── {yyyyMMdd}.metrics  # day metric inventory sidecar (derived cache, rebuildable; written on new keys)
        └── {yyyyMMdd}.wal      # that day's write-ahead log (JSONL)
```

- The 3-digit zero-padded sequence guarantees **lexicographic order = time order**; format version 1
  caps a day at 999 segments (`MAX_SEGMENT_SEQUENCE`).
- `.idx` is a **replaceable mirror** of the index region inside the `.seg` (used to warm queries):
  if missing or inconsistent with the actual block region, recovery rebuilds it from the segment
  file (§7). Only format version 1 sealed segments write `.idx`; format version 2 does not (§2.5).
- `.metrics` is a **derived, rebuildable** day metric inventory (daily distinct metric names, sorted by
  UTF-8 byte order, guarded by a segment fingerprint) backing `GET /api/v1/databases/{db}` `metricCount`;
  it is written atomically when a new key appears or the file is missing, and ignored/rebuilt when stale or
  corrupt; the body holds only stable metric keys, never values or timestamps.
  The `.seg` / `.idx` / WAL formats are unchanged. Full contract: `spec/format/day-metrics-v1.md`.
- The WAL is split **per day**; a batch crossing midnight leaves a byte range in each day's file (§6).

### 1.1 Database metric metadata `metrics.json` (v2)

`{database}/metrics.json` is a second-level derived cache over all day-level `.metrics`; it is equally
deletable and rebuildable, and leaves `.seg` / `.idx` / WAL layouts untouched. A v2 file is one line of
compact JSON with a fixed field order `version` / `database` / `days` / `metrics` / `metricInfo` / `fingerprint`:

```json
{"version":2,"database":"db","days":[{"day":20261205,"fingerprint":"<day fp>"}],"metrics":["a"],"metricInfo":[{"name":"a","valueType":1,"label":"","unit":"","tags":{}}],"fingerprint":"<64hex>"}
```

- `metrics` is the UTF-8-byte-sorted, deduplicated metric-name union backing the `metricCount` fast path;
  `metricInfo` covers the same set in the same order and carries per-metric display data: `name`,
  `valueType` (locked on first write, `1`=f64 / `2`=i64 / `3`=bool / `4`=string, `null` when unknown),
  `label` / `unit` (operator-supplied, default `""`) and flat `tags` (keys sorted by UTF-8 bytes).
  Metrics still held in the write buffer also enter `metricInfo`, with their type probed from block
  headers / the buffer.
- The database fingerprint additionally hashes the canonical `metricInfo` JSON after the day entries
  (fixed field order and tag-key order), so display-data changes are detectable too; a `version` other
  than `2`, a `metricInfo`/`metrics` set mismatch, an invalid `valueType` or a fingerprint mismatch all
  mark the file invalid and trigger a rebuild. The Go reader uses `json.RawMessage` for `valueType` to
  distinguish `null` from a missing field.
- The read/write endpoints `GET` / `PUT /api/v1/metrics/{db}/metadata` (`query` / `write` scope) read and
  merge `label` / `unit` / `tags`; `valueType` is engine-probed and read-only. The Web metric inventory's
  Label / Unit / Tags columns and edit dialog consume this endpoint.
- The full contract (field table, fingerprint algorithm, validation and both golden samples) is in
  `spec/format/database-metrics-v1.md` (v2.0).

---

## 2. Segment file physical layout (format version 1)

Except for the ASCII magic, **every integer is little-endian (LE)**. Top to bottom:

```
┌────────────────────────────┐ 0x00
│ Header (32B)               │
├────────────────────────────┤
│ Block[0]                   │
│ Block[1]                   │   append-only, blocks never split across segments
│ ...                        │
├────────────────────────────┤ ← footer start (end of the block region)
│ Footer (16B)               │
├────────────────────────────┤ ← indexOffset = footer start + 16
│ intra-segment index region │
└────────────────────────────┘ EOF
```

### 2.1 Segment header (fixed 32B, offsets 0x00–0x1F)

| Offset | Size | Field | Meaning |
| ------ | ---- | ----- | ------- |
| 0x00 | 8B | magic | ASCII `"SSRTDB01"` (version 1) / `"SSRTDB02"` (version 2) |
| 0x08 | u16 | version | format version, currently `1` (default) and `2`; must match the magic, otherwise `E_CORRUPT_SEGMENT` |
| 0x0A | u16 | flags | bit0 `zlibBlock` = the segment contains a zlib-wrapped whole block; bit1 `hasBackfillBlock` = the segment contains at least one backfill block (set by the write path when such a block is appended) |
| 0x0C | u32 | date | `yyyyMMdd` |
| 0x10 | i64 | createdAt | ms epoch |
| 0x18 | 8B | reserved | 0 |

Timing constraint for flags: the header is written once at **segment creation** (flags=0); after the
write side appends a zlib-wrapped block or a backfill block it calls `setSegmentHeaderFlag`, which
bitwise-ORs the matching flag (`zlibBlock` / `hasBackfillBlock`) into the **in-memory headerBytes and
the on-disk u16 at 0x0A in sync** — the sync is mandatory because the Footer CRC computed at seal time
covers the **in-memory headerBytes**; an inconsistency with the on-disk header would fail read-side
verification.

### 2.2 Block header (fixed 41B + metric bytes)

| Field | Size | Meaning |
| ----- | ---- | ------- |
| metricLen | u16 | UTF-8 byte length of the metric name (1–65535) |
| metric | metricLen B | metric name |
| pointCount | u32 | points in the block |
| valueType | u8 | 1=`f64` 2=`i64` 3=`bool` 4=`string` |
| tsCodec | u8 | timestamp codecId (currently always 1) |
| valCodec | u8 | value codecId (§3) |
| tsRawLen | u32 | **on-disk** timestamp payload byte count (see below) |
| valRawLen | u32 | **on-disk** value payload byte count (see below) |
| tsMin / tsMax | i64×2 | ms timestamp range within the block |
| flags | u16 | bit0 `backfill` = the block contains at least one backfill point (timestamp strictly earlier than the metric session's high-water mark when accepted); bit2 `qualityPresent` = a 1B-per-point quality array is appended at the block tail; bit3 `receivedTime` = a 16B server receive-time window is appended at the block tail; bit4 `qualitySparse` = format v2 quality section uses sparse encoding (requires bit2) |
| reserved | u16 | 0; for format v2 sparse-quality blocks it stores the quality section byte length (§2.5) |
| crc32 | u32 | covers the whole BlockData (including the quality array and the receive-time window tail, §4) |

Block data: `BlockData = tsEncoded(tsRawLen B) ++ valEncoded(valRawLen B) ++ quality(pointCount B, optional)`;
when flags bit3 is set it is followed by `receivedWindow(16B) = [receivedMin i64][receivedMax i64]`
(ms epoch; `totalLength` and the block CRC scope grow accordingly). Legacy blocks without the flag
parse as `receivedMin/receivedMax = null` with unchanged behavior — the receive-time window is arrival
traceability at **block/batch granularity** (link-latency observation), not stored per point.
The write path sets bit3 by default; setting `write.receivedTime: false` (engine option
`receivedTime` / `ReceivedTimeDisabled` in Go) omits the window for new blocks, while readers accept
both forms. Format v2 omits bit3 by default in the engine; the server config `write.receivedTime`
still defaults to `true` and explicitly overrides that default.

**Quality array (flags bit2)**: one u8 bit field per point, in the same order as `tsEncoded`:
`bit7-6 severity` (00 Good / 01 Uncertain / 10 Bad / 11 Reserved, read as Bad),
`bit5-4 source` (00 Process / 01 Substituted / 10 Interpolated),
`bit3-0 reason` (0 None, 1 SensorFailure, 2 CommFailure, 3 OutOfRange, 4 Overflow, 5 Stale,
6 BadReference, 7 ConfigurationError, 8 Maintenance, 9 Test, 10 Blocked, 11 CalculationError,
12 Inconsistent, 13 Inaccurate, 14 Oscillatory). A block whose points are **all `0x00`** neither sets
the flag nor appends the array, so existing all-Good data keeps its exact byte layout and size; a single
non-zero quality makes the whole block append `pointCount` bytes (format v2 switches to a sparse
quality section when non-good qualities are sparse, see §2.5; compressed together with the payload
under `valCodec=4`). The `.idx` mirror carries no quality — quality is decoded only with the block.

**Key convention**: `tsRawLen` / `valRawLen` carry the **on-disk (encoded) payload byte counts**,
not the decompressed counts — the read side uses them to split BlockData. Timestamps inside a block
are **stably sorted ascending** before encoding (equal timestamps keep write order).

### 2.3 Footer (fixed 16B, immediately after the last block)

| Field | Size | Meaning |
| ----- | ---- | ------- |
| indexOffset | u64 | start of the index region (= footer start + 16) |
| crc32 | u32 | covers Header 32B ++ indexOffset 8B (§4) |
| reserved | u32 | 0 |

### 2.4 Intra-segment index region (indexOffset .. EOF, 38B + metric per entry)

```
[metricLen u16][metric][offset u64][len u64][pointCount u32][tsMin i64][tsMax i64]*
```

- `offset` = absolute byte offset of the block start **within the segment file**; `len` = the
  **whole-block byte count** (block header + data) — a query reads the entire block with a single
  seek, no need to recompute the header length.
- Like the block region, the index region clusters by metric name: blocks of one metric are
  adjacent, and `tsMin/tsMax` serve range pruning.

### 2.5 Format version 2 (`SSRTDB02`)

Format version 2 is the default write format for the server and release packages (`write.formatVersion`
defaults to `2`, or `RTDB_WRITE_FORMAT_VERSION=2`; explicit `1` rolls back to writing v1 segments, while
calling the embedded engine directly still defaults to `1`). v1 and v2 segments may coexist in one data
root and readers dispatch on the segment header `version`. The byte-level contract is `spec/format/segment-v2.md`.

- **Header**: magic `SSRTDB02`, `version = 2` (must match the magic); all other fields and the Footer
  layout are unchanged from v1.
- **No `.idx`**: a sealed v2 segment carries only its in-segment index region. Sealing is detected by
  scanning block headers, accumulating block lengths and probing for a Footer at the block-region end
  (`indexOffset == footer start + 16` with a matching Footer CRC); segment listing and `diagnose`
  use the same logic.
- **Dictionary index region**: `u16 dictionaryCount` + dictionary `{u16 nameLen, UTF-8 metric}` +
  `u32 entryCount` + 38-byte entries `{u16 metricId, u64 offset, u64 length, u32 pointCount, i64 tsMin,
  i64 tsMax}`; metric IDs are assigned `1..N` in first-appearance order.
- **Sparse quality section**: with flags bit2 + bit4 and `reserved` = section length, the section is
  `u32 nonGoodCount` + `nonGoodCount × {u32 pointIndex, u8 quality}` (strictly ascending indices);
  a sparse section is written only when `n` non-good points satisfy `4 + 5n <= 0xffff` and
  `4 + 5n < pointCount`, otherwise it falls back to the dense `pointCount` bytes.
- **Receive-time window**: the engine omits bit3 by default (an explicit `write.receivedTime` wins).
- **Resume and compaction**: resuming an active segment whose version differs from the configured
  one seals it under its own version first; `compact` preserves the source segment version and emits
  no `.idx` for v2; startup recovery skips `.idx` mirror checks/rebuilds for v2 segments.

---

## 3. Encoding and codec selection

codecIds are fixed into the format and **must not be reused or reordered**:

| codecId | Meaning |
| ------- | ------- |
| 0 | raw (fallback, straight binary layout per valueType) |
| 1 | delta-of-delta + varint (timestamps only) |
| 2 | Gorilla XOR (f64 only) |
| 3 | generic RLE (reserved, unused) |
| 4 | zlib whole-block wrapper: `[innerCodecId u8][deflate stream]` |
| 5 | i64 delta + varint |
| 6 | bool RLE bit packing |
| 7 | string dictionary encoding |

- **Timestamps** always use codec 1 (`tsCodec=1`; one shared timestamp sequence per block).
- **Values** are chosen automatically by `encodeValues`: it produces "specialized encoding",
  "specialized + zlib wrap", "raw", and "raw + zlib wrap" (a zlib wrap is kept only when shorter than
  its input) and takes the **byte-smallest**; on ties the priority specialized(0) < zlib(1) < raw(2)
  wins. The chosen codecId is written into the block header `valCodec`.
- Unwrapping zlib is a single step: read `innerCodecId`, then decode as a plain codec.
- The valid value-codecId set is `{0, 2, 4, 5, 6, 7}`; an out-of-set value in a block header is
  treated as a corrupt block.

---

## 4. CRC and integrity

| Check | Scope | Algorithm | On failure |
| ----- | ----- | --------- | ---------- |
| Block CRC | the whole BlockData | chained `crc32(val, crc32(ts))` (node:zlib); when flags bit2 is set the quality array is chained in (`crc32(quality, …)`), and when bit3 is set the 16B receive-time window follows (`crc32(received, …)`) | read side throws `E_CORRUPT_BLOCK` |
| Footer CRC | Header 32B ++ indexOffset 8B | crc32 | read side treats it as `E_CORRUPT_SEGMENT` |

- The segment header itself carries no CRC; it is validated via magic + version + field-range checks
  (`parseSegmentHeader`).
- Block-header parsing (`tryParseBlockHeader`) is defensive: out-of-range fields / `tsMax < tsMin` /
  invalid valueType or codecId / unknown flag bits → returns null, and the scanner uses that to
  detect the **end of the block region** (i.e. the footer start) instead of throwing — this is why a
  power-loss-truncated segment file remains readable up to the last complete block.
- The `.idx` mirror and the in-segment index region hold identical content; the mirror is just a
  cache and can be rebuilt at any time (present for format v1 sealed segments only).

---

## 5. Write path: from a point's arrival to stable storage

One `append` call = one batch; the full pipeline:

1. **Validation**: database name, metric name (≤512 UTF-8 bytes), value bounds (i64 ∈ ±2^53,
   string ≤256 bytes, ms-epoch timestamp), quality as a u8 (`0..255`).
2. **Quality store policy**: resolved per database (`quality.json` first, then the global
   `quality.store`). Below the threshold, `quality.onReject='reject'` fails the whole batch with
   `E_QUALITY_REJECTED` (nothing reaches the WAL); `'drop'` discards the point and counts it in
   `write.qualityDropped`.
3. **Type lock**: a metric's value type is locked on first write; a later mismatch throws
   `E_TYPE_MISMATCH`.
4. **Idempotent dedupe**: duplicate `(metric, timestamp)` points are counted as `duplicates` and not
   written again (clients may retry safely).
5. **WAL append**: the batch is written as a group of JSONL lines (§6); with `fsyncPolicy='wal'` one
   fsync per group; returns a `batchId` plus byte ranges in the day files, and the batch enters the
   FIFO ledger. **From this moment the batch survives power loss.**
6. **Write buffer**: points enter per-metric in-memory buffers (bounded by the `maxBufferBytes` /
   `maxPendingPoints` dual watermark; overflow triggers a synchronous flush or backpressure
   rejection).
7. **Block trigger** (any of): a metric's buffered points ≥ `blockTargetPoints`; the flush timer
   (default 5s) fires with ≥ `blockMinPoints`; an explicit `flush()`; the buffer byte watermark hits
   its ceiling.
8. **Rolling check**: before appending, test "current segment bytes + estimated block size >
   `segmentMaxBytes`" — the three triggers and three no-roll exceptions are in 08 §1.1 (blocks never
   split across segments; empty segments do not roll; at sequence 999 keep appending).
9. **Day split + sort + encode**: the drained points are first grouped by the data day of their
   timestamp, with one block per day; timestamps are stably sorted ascending within each block,
   timestamps and values encoded separately (§3), the quality array appended bit-wise, and the block
   header and CRC filled in. **A block never spans two day directories**: the read side prunes by day
   directory, so a cross-day block filed under its earliest timestamp would hide its newer points from
   a query on the later day. Out-of-order backfill (write now → backfill yesterday → write now again)
   therefore lands in two day directories, and late points for a historical day become a fresh capacity
   segment there — sealed segments are never rewritten or re-sorted. A point whose timestamp at
   acceptance is strictly earlier than the metric session's high-water mark (the highest timestamp
   accepted so far, including the WAL replay order) is a backfill point: a block containing one sets
   the block `backfill` bit and its segment sets the header `hasBackfillBlock` bit; strictly ascending
   writes leave both bits clear, so the byte layout and size are unchanged.
10. **Append to segment**: a flush encodes all of its blocks first and then appends them with
    `appendBlock` (whole block bytes plus an index entry) **in ascending data-day order**. Around
    midnight one flush holds both the ending and the new day; appending metric by metric makes every
    block whose day differs from the active segment's day seal that segment, leaving one few-KB
    single-block segment per metric in each day directory (130–360 per database per day, under 1 MB in
    total, but the file count accumulates every day). Day ordering keeps a flush to a single roll at the
    day boundary.
11. **fsync the segment → advance the WAL safe point** (order must not be swapped): with
    `fsyncPolicy='wal'` every committed block triggers an fsync of the active segment file, and only
    **then** may batches complete and the safe point advance (§6) — guaranteeing that "data released
    from the WAL is already stable in the segment file". Finally the FIFO completes batches one by
    one (per metric: "cumulative appended − still buffered ≥ batch cumulative"), and once all are
    complete the WAL is truncated.

---

## 6. WAL: line format, batch ledger, and safe point

### 6.1 Line format (JSONL, one point per line, `\n`-terminated)

```jsonc
{"m":"station01.powerMeter.kwh","t":1699999999999,"v":1.5}
{"m":"station01.breaker","t":1699999999999,"v":"12345678901","vt":2}
```

- i64 is written as decimal text with `"vt":2` (JSON has no BigInt).
- A non-zero quality adds `"q":n` (u8 bit field, omitted when `0x00 = Good`); replay carries the flag back into the write path.
- Metric names forbid newlines and NUL, which makes JSONL naturally safe.

### 6.2 Batch ledger and safe point

- `append` (one call = one batch) returns a `batchId` and per-day byte ranges
  (`{dateNumber, startOffset, endOffset}`; a cross-day batch occupies two ranges).
- After all points are flushed into segments, call `completeBatch(batchId)`, then `commitSafePoint()`.
- **Safe point = the start offset of the earliest incomplete batch**; with no incomplete batch, the
  whole file is cleared.
- Two truncation modes: with nothing to retain, `truncateSync` zeroes the file directly; with a
  retained region, an **atomic rewrite** (tmp file + fsync + rename, then reopen the append handle) —
  a power loss mid-truncation cannot corrupt the retained region. (Windows disallows `ftruncate` on
  an open append handle, hence the atomic rewrite.)
- **Adopted batch** (`WAL_ADOPTED_BATCH_ID = 0`): if the day's WAL already has content on open
  (leftover from a crash), it is registered wholesale as one incomplete batch so the taking-over
  instance keeps advancing the safe point; otherwise the leftover lines would never be released.
- **Releasing a stalled safe point**: the safe point only moves past a batch once *every* metric of
  that batch reached a segment, while the fallback flush only drains metrics with ≥ `blockMinPoints`
  buffered. A metric that stops reporting keeps a small tail that never becomes a block, so the FIFO
  head never completes and **every WAL byte after that batch** (including batches that reached storage
  long ago) stays retained — the reason the public demo instance accumulated 1 GB within a day. The
  engine decides per metric and only force-flushes the ones actually blocking the head:
  - Idle metric: when its buffered point count stays unchanged for 12 consecutive fallback sweeps
    (5 s each by default, about a minute), it is force-flushed (below `blockMinPoints` if needed); the
    queue then drains and truncation resumes.
  - Still-growing metric: while its buffered point count keeps increasing on every sweep, it is left
    alone so it reaches `blockMinPoints` / `blockTargetPoints` and forms a normally sized block. If it
    grows too slowly to ever reach the lower bound, it is force-flushed after at most 180 sweeps
    (about fifteen minutes) so the WAL cannot grow without bound.
  Healthy, continuously written metrics are therefore no longer split into tiny blocks every minute,
  which keeps the compression ratio of the segment files from degrading.

### 6.3 Why the WAL "fills up and resets" (the sawtooth is normal)

The default `flushIntervalMs = 5000` advances the safe point every 5 seconds. At 20,000 points/s one
cycle is ~100,000 points → WAL peaks at ≈5.6 MB; once blocks are committed, fsynced, and batches
complete, the safe point reaches the file head → `truncate(0)`. The segment data written in the same
cycle is only ~140 KB (6 MB of JSONL ↔ 140 KB of segment bytes, tens-fold compression), so **"WAL
reset to zero with only a small segment growth" is data conservation, not data loss**. Judge stored
volume by `count` / `/api/v1/status`.
The sawtooth assumes the FIFO head keeps completing; once a metric stops reporting (see the safe-point
release in §6.2), the WAL grows monotonically instead, and `wal.pendingBytes` plus
`wal.outstandingBatches` rising together is the symptom.

---

## 7. Startup recovery

When a process opens the data root (`recoverDataRoot`):

1. Scan database-by-database, day-by-day: read the segment header (magic / version check), parse
   blocks sequentially (defensively, see §4), and stop at the footer or the first damage — a
   power-loss-truncated segment still yields every complete block.
2. If the in-segment index region is missing or inconsistent with the actual block region, rebuild it
   from the actual blocks and atomically rewrite the `.idx` mirror (skipped for format v2 segments).
3. Read the WAL (the day's JSONL) and replay points **not yet in segments** (judged by batch
   completion state) into the engine in write order (through the normal write path, including dedupe
   and the type lock); leftover WAL content is registered as the adopted batch (§6.2). Replay runs
   in bounded 64K-point chunks in both runtimes, then flushes the remaining buffers and completes the
   adopted batch before opening the listener. This bounds peak startup memory instead of allocating a
   second full copy of a large crash window.
4. The whole process holds the `{dataDir}/lock` exclusive lock; offline commands (`size` / `repair` /
   `restore` / `archive` / `retention` without `days`) return `E_DB_LOCKED` while the server runs.

---

## 8. Constants and clamps

Engine defaults (`ENGINE_DEFAULTS`) and clamp ranges (`ENGINE_CLAMPS`):

| Option | Default | Clamp | Meaning |
| ------ | ------- | ----- | ------- |
| retentionDays | 0 | 0–3650 | 0 = no day-based expiry |
| segmentMaxBytes | 209715200 (200MB) | 16MiB–4GiB | soft segment limit (counts `.seg` only) |
| segmentMaxPerDay | 1000 | 1–1000 | bounded by the format limit 999 |
| blockTargetPoints | 16384 | 4096–65536 | target points per block |
| blockMinPoints | 1024 | 64–65536 | minimum points for a timer-flushed block |
| flushIntervalMs | 5000 | 200–60000 | flush timer period |
| maxBufferBytes | 268435456 (256MB) | 16MiB–2GiB | write-buffer byte ceiling |
| maxPendingPoints | 2000000 | 100k–10M | write-buffer point ceiling |
| cacheBlocks | 256 | 16–4096 | block cache capacity |
| cacheFdGroups | 32 | 4–256 | per-day file-handle group cache count |
| walEnabled | true | — | disabling it makes writes unrecoverable after power loss (reloadable scenarios only) |
| fsyncPolicy | `'wal'` | `'wal' \| 'none'` | `'none'` skips both the group-commit fsync and the segment fsync |
| formatVersion | 1 | `1 \| 2` | embedded engine default `1`; server config and release packages default to `2`; either writes v1/v2 segments (v2 in §2.5) |
| qualityStore | `'all'` | `'all' \| 'good-uncertain' \| 'good'` | quality store threshold; per-database `quality.json` wins |
| qualityOnReject | `'reject'` | `'reject' \| 'drop'` | below the threshold: fail the batch or drop and count in `write.qualityDropped` |

Write limits (`WRITE_LIMITS`): metric names ≤512 UTF-8 bytes; string values ≤256 UTF-8 bytes;
i64 ∈ ±2^53; ms-epoch timestamps; quality is an integer `0..255` (out of range throws `E_INVALID_POINT`).

---

## 9. Implementation index

| Topic | Source |
| ----- | ------ |
| Segment/block/footer/index layouts, CRCs, constants | `rtdb-node/packages/core/src/format.ts` |
| Segment lifecycle: create / roll / seal / `.idx` / fsync | `rtdb-node/packages/core/src/segment-store.ts` |
| Write buffering, block triggering, block encoding | `rtdb-node/packages/core/src/segment-writer.ts` |
| Codec registry and automatic selection | `rtdb-node/packages/core/src/encoder/registry.ts` (plus `encoder/*-codec.ts`) |
| WAL: line format / batches / safe point / truncation | `rtdb-node/packages/core/src/wal.ts` |
| Write orchestration, batch ledger, recovery replay (64K-point chunks) | `rtdb-node/packages/core/src/engine.ts`; `rtdb-go/rtdbcore/engine.go` |
| Database metric metadata v2 (`metricInfo` / fingerprint / validation) | `rtdb-node/packages/core/src/{database-metrics,engine}.ts`; `rtdb-go/rtdbcore/store/dbmetrics.go`, `rtdbcore/daymetrics.go`; contract `spec/format/database-metrics-v1.md` |

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-17 | Page created: segment physical layout, encoding & CRCs, ten-step write path, WAL line format & safe point (including the "WAL fills then resets" explanation), startup recovery, constants & clamp table | GLM-5.3-Flash |
| 2026-10-17 | §2.2 block flags add bit3 `receivedTime`: 16B `[receivedMin][receivedMax]` server receive-time window at the block tail (included in `totalLength` and the CRC chain); §4 CRC chain updated | GLM-5.3-Flash |
| 2026-10-18 | Quality flags implemented: §1 directory tree gains `retention.json` / `quality.json`; §2.2 flag bit2 `qualityPresent` turns from reserved into real (a `pointCount`-byte quality array at the block tail, zero cost for all-Good blocks); §4 CRC chain includes the quality array; §5 write path gains the quality store policy step (reject / drop); §6 WAL `q` semantics updated; §8 constants add `qualityStore` / `qualityOnReject` and the quality value range | DeepSeek-V4.1-Flash |
| 2026-11-07 | §2.1 / §2.2 mark the backfill flag bits as reserved; §5 step 9 documents the data-day block split — a cross-day block makes day-directory pruning lose points, so backfilled data becomes a fresh segment in the historical day directory | Tencent Hunyuan Hy |
| 2026-12-05 | Repository restructured for the dual-runtime layout: the Node workspace moved from `src/` to `rtdb-node/` and the Web console was extracted from `packages/admin` to the standalone `rtdb-web/` project (own `package.json`, lockfile and build); commands and paths updated accordingly | DeepSeek-V4.1-Flash |
| 2026-12-12 | §7 startup recovery documents 64K-point chunked WAL replay in Go and Node, with a final buffer flush and adopted-batch completion before the listener opens; §9 implementation index lists both engine files | DeepSeek-V4.1-Flash |
| 2026-12-15 | §5 step 10 now encodes a whole flush first and appends in ascending data-day order, so a midnight boundary no longer leaves one single-block segment per metric; §6.2 adds the safe-point stall release (force-flush the blocking metrics after 12 fallback sweeps without progress) and §6.3 the monotonic-growth symptom | DeepSeek-V4.1-Flash |
| 2026-12-16 | §6.2 refines safe-point stall release: only blocked metrics that are idle (unchanged buffer for 12 sweeps) or stay below `blockMinPoints` for 180 sweeps are force-flushed; still-growing metrics keep accumulating into normal blocks instead of being split into tiny blocks every minute | Tencent Hunyuan Hy |
| 2026-12-17 | §2.1 / §2.2 `hasBackfillBlock` and `backfill` are no longer reserved: the write path classifies backfill points against the metric session high-water mark and sets the block/segment flag; §5 step 9 defines a backfill point; strictly ascending writes keep the layout unchanged | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 file naming gains `{yyyyMMdd}.metrics` (derived day metric inventory sidecar, inactive days only, rebuildable) and states that `.seg` / `.idx` / WAL layouts are unchanged; contract in `spec/format/day-metrics-v1.md` | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 updates the sidecar rule: written on new keys / missing files (today and active days included), body holds stable keys only; `.seg` / `.idx` / WAL layouts unchanged | Tencent Hunyuan Hy |
| 2026-12-19 | §1 directory tree gains the database-level `metrics.json`; new §1.1 defines the v2 format (`metricInfo` display data, fingerprint and validation, `GET`/`PUT` endpoints); §9 gains the implementation index and contract pointer | Tencent Hunyuan Hy |
| 2026-12-28 | §2.2 notes that block flag bit3 is now configurable: `write.receivedTime: false` omits the 16 B receive window for new blocks, readers accept both forms | DeepSeek-V4.1-Flash |
| 2026-12-28 | §1 directory tree adds `aliases.json` (read-side metric aliases) and `tag-index.json` (derived inverted tag index); segment/WAL layouts unchanged | DeepSeek-V4.1-Flash |
| 2026-12-29 | §2.1 / §2.2 / §2.5 add format version 2 (`SSRTDB02`, no `.idx`, dictionary index region, sparse quality bit4 with length in `reserved`, engine defaults to omitting the receive-time window); §1 / §4 / §7 note `.idx` is written for v1 sealed segments only; §8 adds `formatVersion`; byte-level contract in `spec/format/segment-v2.md` | DeepSeek-V4.1-Flash |
| 2026-12-29 | §2.5 and §8 default-write table updated: server config and release packages default to `write.formatVersion = 2` (`1` is an explicit rollback), while the embedded engine still defaults to `1` | DeepSeek-V4.1-Flash |
