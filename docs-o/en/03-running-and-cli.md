# 03 — Running the server & the `rtdbctl` CLI

## 1. Starting the server

```bash
# From the workspace root (rtdb-node/)
npm start --workspace @ss/rtdb-server

# Or directly
node packages/server/src/main.ts
node packages/server/src/main.ts   # add --config via RTDB_CONFIG
```

> **Runtime config file.** The server loads `conf/rtdb-server.json` from its **working directory** when that
> file exists (see [02 — Configuration](./02-configuration.md) §2). `bin\start-server.bat` runs with the
> repository / release-package root as the working directory, so `conf/rtdb-server.json` applies automatically.
> `npm start --workspace @ss/rtdb-server` runs in `rtdb-node/packages/server` instead — set `RTDB_CONFIG` explicitly
> there, or start with `node rtdb-node/packages/server/src/main.ts` from the root.

Startup log line:

```
rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

Startup sequence: acquire the data-root lock → scan day directories → rebuild missing `.idx` → replay
the current day's WAL → start the flush timer and the retention timer → bind the HTTP listener.

**Stopping.** Send `SIGINT` (Ctrl+C) or `SIGTERM`; the server then flushes buffers, seals the active
segment, truncates the WAL and releases the data-root lock before exiting. Never `SIGKILL` a healthy
server — you lose at most the last ≤5 s of WAL, but you also leave the lock to be recovered.

### Interactive console keys

When stdin is a terminal (`rtdb-server.exe` window, `bin\start-server.bat`, or `npm start` in a shell) the
server listens for single keypresses:

| Key | Action |
| --- | ------ |
| `q` (or `Ctrl+C`) | graceful shutdown — same path as `SIGINT`: stop accepting requests, wait for in-flight ones, flush and close the engine, release the data-root lock, exit `0` |
| `r` | safe restart / reload — stop the listener and engine, re-read the config file (`conf/rtdb-server.json` or the `RTDB_CONFIG` file), then start again **in the same process** |

- Use `r` to apply configuration changes (port, retention defaults, log level, …) without closing the window.
- A failed reload (invalid JSON, port already taken) is logged and the process stays alive: fix the file and
  press `r` again, or `q` to quit.
- Keys are attached only when stdin is a TTY; under systemd / a redirected stdin the process runs silently and
  is controlled by signals.
- `q` / `r` are case-insensitive; every other key is ignored (Ctrl+letter shortcuts are ignored on purpose).

### First-run token

With `auth.enabled = true` (must be enabled explicitly; the default `false` lets the console sign in
without credentials) and `auth.token` empty, the server reads `auth.tokenFile`
(default `./rtdb.token`) or generates a 64-hex-character token, writes it there with mode `0600`, and
logs a `WARN` naming the file. Store it immediately — every write/query needs it.

```bash
cat ./rtdb.token
```

To rotate it: delete the file (or set `auth.token` explicitly) and restart.

### Running as a service

**systemd** (`/etc/systemd/system/ss-rtdb.service`):

```ini
[Unit]
Description=ss-rtdb server
After=network.target

[Service]
Type=simple
User=ssrtdb
WorkingDirectory=/opt/ss-rtdb/rtdb-node
Environment=RTDB_CONFIG=/etc/rtdb/rtdb.config.json
ExecStart=/usr/bin/node packages/server/src/main.ts
ExecStop=/bin/kill -TERM $MAINPID
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now ss-rtdb
journalctl -u ss-rtdb -f
```

**Windows**: run under a service wrapper (NSSM or similar) with `node packages/server/src/main.ts`;
the same `SIGINT`/`SIGTERM` contract is honoured. Alternatively use `rtdbctl serve`, which installs
its own `SIGINT` handler and shuts down cleanly.

---

## 2. `rtdbctl` — command-line interface

`rtdbctl` drives both a running server (**online** commands, over HTTP) and a data directory directly
(**offline** commands). Offline commands need exclusive ownership of the data root, so **stop the
server before running them** — otherwise you get `E_DB_LOCKED`.

### 2.1 Usage

```
rtdbctl <command> [arguments] [options]
```

| Option | Meaning |
| ------ | ------- |
| `--config <path>` | Config file path (also `RTDB_CONFIG`) |
| `--data-dir <path>` | Local data root for offline commands (also `RTDB_DATA_DIR`) |
| `--url <baseUrl>` | Server base URL for online commands (also `RTDB_URL`) |
| `--token <token>` | Access token (also `RTDB_TOKEN`) |
| `--timeout <ms>` | Per-request timeout for online commands |
| `--role <role>` | `admin` \| `write` \| `readonly` |
| `--password <pw>` | User password (`user add` / `user passwd`) |
| `--label <text>` | Token label (`token issue`) |
| `--ttl <ms>` | Token lifetime in ms (`token issue`; omitted = never expires) |
| `--disabled` | Create the user disabled (`user add`) |
| `--json` | Machine-readable JSON output |
| `--by-day` | Include per-day detail (`size`) |
| `-h`, `--help` | Help |
| `-v`, `--version` | Version |

**Exit codes**: `0` success · `1` runtime failure · `2` usage failure (bad/missing arguments).

### 2.2 Command summary

| Command | Transport | Description |
| ------- | --------- | ----------- |
| `serve [--config <path>]` | in-process | Start the server in the foreground |
| `status [--json]` | HTTP `GET /api/v1/status` | Print the runtime status report |
| `metrics <db> [--prefix <p>]` | HTTP `GET /api/v1/metrics/:db` | List metrics with first/last timestamps |
| `backup <db> <dir> [--from <day>] [--to <day>]` | HTTP `POST /api/v1/backup/:db` | Back a database up to `<dir>/<db>`; `--from`/`--to` restrict the day range (`yyyyMMdd`, inclusive) |
| `retention <db> [days]` | HTTP `PUT` / local read | Print (no `days`) or set the retention policy |
| `size <db> [--by-day]` | offline | On-disk size of a database |
| `diagnose [<db>] [--json]` | offline, read-only | Block-level storage diagnostics (segments, blocks, points/block, headers, index sizes, codec/flag mix); reads only `.seg`/`.idx`, takes no lock and may run while the server is up |
| `repair <db> [<yyyyMMdd>] [--recover-wal]` | offline | Rebuild indexes, truncate corrupt block tails; `--recover-wal` salvages WAL records embedded in malformed lines |
| `metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>]` | offline | Rebuild the day and database metric inventories (derived caches) |
| `alias <db> [<old> <new>] [--remove <old>]` | offline | List, set or remove metric aliases in `aliases.json` (read-side type migration); setting/removing requires the server stopped |
| `compact <db> [<yyyyMMdd>] [--expire]` | offline | Plan (default) or apply fine-grained retention compaction of day segments; requires the server stopped |
| `reblock <db> [<yyyyMMdd>] [--apply] [--target-points <n>] [--format-version <1\|2>]` | offline | Plan (default) or apply per-day reblocking (re-split and re-encode blocks at the target block size); requires the server stopped |
| `restore <db> <dir>` | offline | Restore a database from `<dir>/<db>` |
| `restore <db> --archive <yyyyMMdd>` | offline | Restore one archived day |
| `archive <db> [<yyyyMMdd>]` | offline | Archive a day (no date = list archives) |
| `user add\|list\|remove\|passwd` | HTTP `/api/v1/admin/users` | User administration (scope `admin`) |
| `token issue\|list\|revoke` | HTTP `/api/v1/admin/tokens` | API token administration (scope `admin`) |

### 2.3 `serve`

```bash
rtdbctl serve --config ./rtdb.config.json
# rtdbctl serve: listening on http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

Starts `RtdbServer` **inside the CLI process** using the same configuration resolution as every other
subcommand, then waits for `SIGINT` / `SIGTERM` to shut down gracefully.

### 2.4 `status`

```bash
rtdbctl status
rtdbctl status --json
```

```
uptimeMs: 12,345
databases: 2
metrics: 1,204
cpu.percent: 12.50 %
cpu.systemPercent: 1.56 %
memory.rssMb: 96.40 MiB
memory.systemPercent: 1.18 %
memory.heapPercent: 45.39 %
write.pointsPerSec: 51,230
write.buffered: 0
write.duplicates: 13
write.backfilled: 0
write.qualityDropped: 0
write.tagsIgnored: 0
wal.pendingBytes: 0 B
wal.outstandingBatches: 0
segments.openFiles: 3
cache.blocks: 256
disk.path: /home/ss-rtdb/rtdb-data
disk.usedPercent: 78.8 %
disk.state: warning
```

`cpu.percent` is in **percent of one core** (a multi-core saturation can exceed 100) and
`cpu.systemPercent` is the share of the whole machine; `memory.rssMb` is resident memory,
`memory.systemPercent` = RSS / host total memory, and `memory.heapPercent` = heap used / heap total.
`write.backfilled` counts accepted points classified as out-of-order backfill this session (timestamp
earlier than the metric session's high-water mark; see [04 — HTTP API](./04-http-api.md) §8).
`disk.*` report the monitored path's capacity state and render `-` when the path is unmeasurable.
The Node and Go `rtdbctl` binaries emit the same text fields in the same order.

The `--json` form emits the full report, including `wal.pendingPoints`, `wal.lastFsyncMs`,
`segments.bytesToday`, `cpu.userMs`/`cpu.systemMs`, `memory.heapTotalMb`/`systemTotalMb`,
`cache.blockHitRate`, `cache.heapUsedMb`, `gc.*` and `query.p50/p95/p99/maxMs`.

### 2.5 `metrics`

```bash
rtdbctl metrics plant_a
rtdbctl metrics plant_a --prefix station01 --json
```

```
Metric                        First                 Last
----------------------------  --------------------  --------------------
station01.powerMeter.kwh      2026-10-17 09:00:00   2026-10-17 09:05:00
station01.powerMeter.voltage  2026-10-17 09:00:00   2026-10-17 09:05:00
2 metric(s)
```

### 2.6 `backup`

```bash
# whole database
rtdbctl backup plant_a /mnt/backups

# only September 2026 (both ends inclusive)
rtdbctl backup plant_a /mnt/backups/2026-09 --from 20260901 --to 20260930
```

Copies the whole database directory to `/mnt/backups/plant_a` and reports `mode` / `files` / `totalBytes`.
This copies **sealed** data plus the current day's active segment; because sealed segments are
immutable, the copy is consistent without stopping the server.

With `--from` / `--to` only the day directories inside the range are copied (plus the database-level
`retention.json`) and a `manifest.json` is written; `mode` is `range` and `days` lists what was copied.
Such a backup is restored by **merging** those days — days outside the range are never deleted (see
[08 — Operations](./08-operations.md) §3 and §4).

### 2.7 `restore`

```bash
# Whole database (server must be stopped)
rtdbctl restore plant_a /mnt/backups

# One archived day
rtdbctl restore plant_a --archive 20261015
```

Restoration is a **replace-style copy**: the target database directory is replaced by the backup
content, then that database's startup recovery and WAL replay are re-run.

### 2.8 `archive`

```bash
rtdbctl archive plant_a            # list existing archives
rtdbctl archive plant_a 20261015   # pack that day into {dataDir}/archive/plant_a/20261015.tar.gz
```

### 2.9 `retention`

```bash
rtdbctl retention plant_a          # read the effective retention
rtdbctl retention plant_a 90       # set 90 days (via the server)
rtdbctl retention plant_a 0        # keep forever
```

Reading is offline (reads `{dataDir}/{db}/retention.json`); **setting** is an online call and requires
a running server. Output when unset: `retentionDays: (not set; the global default applies)`.

### 2.10 `size`

```bash
rtdbctl size plant_a --by-day
rtdbctl size plant_a --json
```

```
database: plant_a
directory: /var/lib/ss-rtdb/plant_a
files: 42
size: 1.8 GiB (1932735283 bytes)
retentionDays: 90

Day         Files  Size
----------  -----  -------
20261015       12  512 MiB
20261016       14  540 MiB
20261017       16  610 MiB
```

With `--json --by-day`, each `days[]` entry also includes a `files` array of
`{"name","bytes"}` pairs. `name` is relative to the day directory (nested files
use `/`) and the array is sorted by name; the human-readable table above stays
aggregate-only.

### 2.11 `repair`

```bash
rtdbctl repair plant_a             # whole database
rtdbctl repair plant_a 20261017    # one day only
rtdbctl repair plant_a --recover-wal   # also salvage complete records embedded in malformed WAL lines
```

Idempotent offline maintenance: truncates half-written block tails (CRC failure), rebuilds `.idx`
mirrors from the `.seg` files, and replays/discards the WAL tail. Safe to re-run. Reports
`truncatedSegments`, `rebuiltIndexes`, `replayedWalEntries`, `discardedWalTailBytes`.

In the default strict mode a malformed middle WAL line fails with `E_CORRUPT_SEGMENT` (the error
message points at `--recover-wal`); no data is dropped silently. With `--recover-wal`, each malformed
line is scanned for complete valid records (glued records or records wrapped in fragments), which are
re-encoded and kept, while bytes that cannot be attributed to a valid record are dropped; the report
carries `recoveredWalEntries` / `discardedCorruptWalBytes`. The file is rewritten atomically and the
operation is idempotent (contract in `spec/format/walfile-v1.md` §4.1).

### 2.12 `user`

```bash
rtdbctl user add alice --password 'S3cret!' --role write
rtdbctl user add bob   --password 'S3cret!' --role readonly --disabled
rtdbctl user list
rtdbctl user passwd alice --password 'N3wSecret!'
rtdbctl user remove bob
```

Default role for `user add` is `write`. Passwords are stored only as scrypt hashes; the API never
returns password material. All `user` subcommands require an **admin** credential.

### 2.13 `token`

```bash
rtdbctl token issue alice --label 'collector-01' --ttl 2592000000
rtdbctl token list
rtdbctl token revoke 7f3c9a1e...
```

The plaintext token is **shown exactly once** at issue time (`token: …`); only its hash is stored.
`token issue` defaults the role to the owner's role (or `write` when the user does not exist) and to
no expiry when `--ttl` is omitted. `token list` shows the state column: `active` / `revoked` /
`expired`.

### 2.14 `metadata rebuild`

```bash
rtdbctl metadata rebuild plant_a
rtdbctl metadata rebuild plant_a --from 20261201 --to 20261219
```

Offline maintenance of the derived metric inventories: the per-day `{yyyyMMdd}/{yyyyMMdd}.metrics`
sidecars and the database-level `{database}/metrics.json` union. Days inside the optional inclusive
`yyyyMMdd` range are force-rebuilt from the segment files; days outside it are reused when their sidecar
is still valid. Today and the active segment's day are persisted as well, with buffered keys merged in. Like `repair`,
this command must run with the server stopped. `--json` reports `database`, `startDay` / `endDay` (numbers
or `null`), `rebuiltDays` (ascending) and `metricCount`. Formats: `spec/format/day-metrics-v1.md` and
`spec/format/database-metrics-v1.md`; operational context: 08 §1.

### 2.15 `alias`

```bash
rtdbctl alias plant_a                              # list aliases (read-only, no lock)
rtdbctl alias plant_a old.metric new.metric        # set old.metric -> new.metric
rtdbctl alias plant_a --remove old.metric          # remove one mapping
rtdbctl alias plant_a --json                       # machine-readable payload
```

Metric aliases implement read-side type migration: write a new metric with the new value type and map
the old name to it; queries issued with the old name are redirected to the target at read time without
rewriting segment bytes. Setting or removing entries takes the data-root lock (the server must be
stopped and the process answers `E_DB_LOCKED` otherwise) and rejects cycles and self mappings
(`E_INVALID_POINT`); the mapping file lives at `{dataDir}/{db}/aliases.json` (format:/n`spec/format/files-v1.md` §8.2). Listing only reads the file and takes no lock. The running server
caches aliases per database, so restart it after offline edits. `--json` returns `{"database",
"aliases"}` for the list form, `{"database", "old", "new", "aliases"}` for set, and `{"database",
"old", "removed", "aliases"}` for `--remove`.

### 2.16 `compact`

```bash
rtdbctl compact plant_a                 # dry run: report planned drops, modify nothing
rtdbctl compact plant_a 20261220        # dry run restricted to one yyyyMMdd day
rtdbctl compact plant_a --expire        # rewrite segments / delete days for real
```

Offline fine-grained retention compaction. Online sweeps can only delete a whole day directory when
**every** metric in it has expired; `compact` handles mixed days by rewriting each segment and dropping
only the blocks whose effective retention (longest matching `retention.json` `prefixes` rule, else the
database `retentionDays`, else the global default) has expired for that day. Kept blocks are copied
byte-for-byte; segment header flags, Footer CRC and the index region are recomputed and `.seg` / `.idx`
are replaced atomically. A segment with no remaining block is deleted, and a day directory with no
remaining segment is removed and listed in `deletedDays`. Days whose WAL file is non-empty are skipped
(`skippedDays`) so unflushed points are never lost. Both modes take the data-root lock. `--json` returns
`{"database", "expire", "dryRun", "dateNumber", "scannedDays", "rewrittenSegments",
"deletedSegments", "droppedBlocks", "droppedPoints", "deletedDays", "skippedDays", "freedBytes"}`
(`dateNumber` is `null` when unbounded; day lists are ascending).

### 2.17 `reblock`

```bash
rtdbctl reblock plant_a                           # dry run: measure reencoded output, modify nothing
rtdbctl reblock plant_a 20261220                  # dry run restricted to one yyyyMMdd day
rtdbctl reblock plant_a --apply                   # rewrite the day segments (default target 16 384)
rtdbctl reblock plant_a --apply --target-points 4096 --format-version 2
```

Offline per-day reblocking. It reads all points of the selected day directories (per-block CRC check,
merge, timestamp sort and dedupe, matching the query read path), splits them into `--target-points`
blocks (default `write.blockTargetPoints`, clamped 4096..65536) and re-encodes them through the normal
write path (`--format-version` defaults to preserving the day's source segment version, taking the
higher one when mixed). Output is built in a hidden temporary directory inside the database directory
(same volume) and swapped in: old `.seg` / `.idx` files are first renamed to `.reblock-old` backups,
restored if installing the new segments fails, and deleted on success before derived metadata is
refreshed. Reblocked blocks omit the 16 B receive-time window and clear block backfill flags (points
are re-sequenced by timestamp). Days whose WAL is non-empty or that contain the reserved backfill
sidecar `yyyyMMdd.bfill.seg` are skipped (`skippedDays`). The dry run still encodes the plan to measure
the exact output bytes, but writes only to the temporary directory, removes it afterwards and modifies
no data-root file; both modes take the data-root lock. `--json` returns `{"database", "dryRun",
"dateNumber", "targetPoints", "scannedDays", "rewrittenDays", "skippedDays", "scannedSegments",
"scannedBlocks", "scannedPoints", "writtenSegments", "writtenBlocks", "beforeBytes", "afterBytes",
"savedBytes"}` (`dateNumber` is `null` when unbounded; day lists are ascending).

### Release upload with a private deploy config

`bin\upload-rtdb.bat` builds the package and uploads the zip plus its `.sha256` over SCP. Besides CLI
options and `RTDB_DEPLOY_*` environment variables, it reads `release/private/deploy.conf.json` (ignored
by git, same shape as the ss-v7 deploy config) for `server.host|port|username|password`,
`deploy.remoteRoot` and `release.tag|backend|targetOs|arch`. Explicit arguments win over the config.
When no `--key` is supplied, `server.password` is passed to OpenSSH through `bin\lib\ssh-askpass.bat`;
the password is never printed or stored outside the private config. Keep that directory out of version
control. The generated `.sha256` file uses LF line endings so `sha256sum -c` works on Linux, and the
zip is created with Windows `tar.exe` (bsdtar) so its entries use forward-slash relative paths and can
be extracted directly on Linux.

Adding `--restart` makes the script update the running service. Two modes are available:

- **Built-in installer (default)**: `bin\lib\remote-install.sh` is copied next to the archive and run
  over SSH as `sh remote-install.sh <zip> <install-root>`. The installer stops the service (systemd
  unit, `ss-rtdb` by default, falling back to `pkill` when the unit is absent), unpacks the archive into
  `<install-root>/releases/<version>` (`<version>` comes from the packaged `VERSION.json`), backs up and
  syncs `<install-root>/admin/dist`, flips the `<install-root>/current` symlink, starts the service and
  polls `/api/v1/status` until `build.version` reports the new release (180 s by default, adjustable
  with `RTDB_WAIT`; a large data root spends 30–60 s on segment recovery and WAL replay before the port
  opens). **Re-publishing the same tag
  overwrites the install in place**: the service is stopped before the release directory is replaced, so
  the running binary is never overwritten in place (`ETXTBSY`); a failed version check stops the
  still-starting new instance first, then rolls back to the release that was active before and
  restarts it (so a slow new process cannot survive under the old symlink). Previous release
  directories are kept, so
  `ln -sfn` switches back instantly. The install root defaults to `/home/ss-rtdb` and can be set with
  `--install-root=<dir>`, `RTDB_DEPLOY_INSTALL_ROOT` or `deploy.installRoot` in the private config; the
  installer never touches `conf/` or `rtdb-data/`.
- **Custom command**: when `RTDB_DEPLOY_RESTART_CMD` is set it runs instead of the installer, which suits
  servers that do not use the `releases/current` layout.

---

## 3. Typical operator session

```bash
# 1. Check health and load (no credential needed)
curl http://127.0.0.1:6180/healthz
rtdbctl status

# 2. Create a least-privilege writer
rtdbctl user add collector --password "$COLLECTOR_PW" --role write
rtdbctl token issue collector --label 'edge-gateway-1'

# 3. Daily backup (server stays up)
rtdbctl backup plant_a /mnt/backups/$(date +%F)

# 4. Weekly maintenance window: stop, repair + size, start
systemctl stop ss-rtdb
rtdbctl repair plant_a
rtdbctl size plant_a --by-day
systemctl start ss-rtdb
```

## 4. Next steps

- [04 — HTTP API](./04-http-api.md) — the contract behind every online command.
- [08 — Operations & maintenance](./08-operations.md) — backup strategy, retention, monitoring.

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-17 | Revision-history section introduced (earlier revisions of this page predate the log) | DeepSeek-V4.1-Flash |
| 2026-10-17 | §1 notes the runtime config file `conf/rtdb-server.json` (working-directory relative) and how the two start paths differ | DeepSeek-V4.1-Flash |
| 2026-10-17 | Added "Interactive console keys": `q` = graceful shutdown, `r` = safe restart that re-reads the configuration in place (TTY only) | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2.2 command table and §2.6 `backup` gain `--from` / `--to` (copy only the day directories in range, write `manifest.json`, restore merges by day) | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2.4 `status` output gains `cpu.percent`, `cpu.systemPercent`, `memory.rssMb`, `memory.systemPercent` and `memory.heapPercent`, with the single-core vs machine-share wording | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2.4 `status` output gains `write.qualityDropped` (points discarded by the quality store policy) | DeepSeek-V4.1-Flash |
| 2026-12-05 | Repository restructured for the dual-runtime layout: the Node workspace moved from `src/` to `rtdb-node/` and the Web console was extracted from `packages/admin` to the standalone `rtdb-web/` project (own `package.json`, lockfile and build); commands and paths updated accordingly | DeepSeek-V4.1-Flash |
| 2026-12-06 | "First-run token" now applies only when `auth.enabled = true` is explicitly set (off by default, so the console signs in without credentials) | Tencent Hunyuan Hy |
| 2026-12-12 | §2.10 documents that `size --by-day --json` adds `days[].files[]` with each file's relative name and byte size | Tencent Hunyuan Hy |
| 2026-12-12 | §2 documents the gitignored private deploy config fallback and ssh-askpass password handling for `bin\upload-rtdb.bat` | Tencent Hunyuan Hy |
| 2026-12-12 | `.sha256` files are now written with LF endings so Linux `sha256sum -c` verifies them correctly | Tencent Hunyuan Hy |
| 2026-12-12 | Release zips are now written by Windows `tar.exe` with forward-slash entries, so Linux extraction keeps valid relative paths | Tencent Hunyuan Hy |
| 2026-12-12 | Graceful `SIGINT`/`SIGTERM` shutdown now exits 0 when closing the listener returns a wrapped `net.ErrClosed` (previously systemd recorded the stop as failed) | DeepSeek-V4.1-Flash |
| 2026-12-14 | §2 documents the two `--restart` modes: the built-in installer `bin/lib/remote-install.sh` (stop → swap release → sync console → flip symlink → start → version check, with rollback and in-place overwrite for the same tag) and the `RTDB_DEPLOY_RESTART_CMD` override; adds `--install-root` / `RTDB_DEPLOY_INSTALL_ROOT` | DeepSeek-V4.1-Flash |
| 2026-12-17 | §2.4 `status` output adds `write.backfilled` and the `disk.*` lines with their definitions; the Go `rtdbctl status` text output now includes `cpu.*` / `memory.*` / `segments.openFiles` / `cache.blocks`, matching the Node output fields and order | DeepSeek-V4.1-Flash |
| 2026-12-17 | §2 `--restart` built-in installer: the version-check wait defaults to 180 s instead of 30 s (`RTDB_WAIT` overrides; large data roots take 30–60 s to start); rollback now stops a still-starting new instance before restoring the previous release, so no new process lingers under the old symlink | DeepSeek-V4.1-Flash |
| 2026-12-19 | §2 adds the offline `metadata rebuild <db> [--from/--to]` subcommand to the command table and §2.14 (day + database metric inventories, `--json` payload, server-stopped requirement); 08 §1 now cross-references §2.14 | Tencent Hunyuan Hy |
| 2026-12-19 | §2.14 now states that today and the active day are persisted too, with buffered metric keys merged in | Tencent Hunyuan Hy |
| 2026-12-24 | §2.2 command table and §2.11 `repair` document the `--recover-wal` boolean switch (explicit offline salvage of complete WAL records embedded in malformed lines, atomic rewrite, idempotent; the report adds `recoveredWalEntries` / `discardedCorruptWalBytes`; the default stays strict with `E_CORRUPT_SEGMENT`) | DeepSeek-V4.1-Flash |
| 2026-12-28 | §2.2 command table adds the read-only offline `diagnose [<db>] [--json]` subcommand (block-level storage summary; no data-root lock required) | DeepSeek-V4.1-Flash |
| 2026-12-28 | §2.2 command table and new §2.15 / §2.16 document the offline `alias` (list/set/remove metric aliases) and `compact` (dry-run / `--expire` prefix-retention segment rewrite) subcommands with their lock rules and `--json` payloads | DeepSeek-V4.1-Flash |
| 2026-12-29 | §2.2 command table and new §2.17 document the offline `reblock` subcommand (dry run by default / `--apply` / `--target-points` / `--format-version`; day-segment reblocking, WAL/backfill-sidecar day skip, backup rollback, `--json` payload) | DeepSeek-V4.1-Flash |
