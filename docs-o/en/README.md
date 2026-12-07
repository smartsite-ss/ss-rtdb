# ss-rtdb — Documentation (English)

**ss-rtdb** is a general-purpose, lightweight real-time / time-series database for industrial and IoT
workloads. It ships in **two forms** that share *one engine* and *one on-disk data format*:

| Form | Package / binary | Shape | Comparable to |
| ---- | ---------------- | ----- | ------------- |
| **A — Embedded library** | `@ss/rtdb-core` | In-process, direct engine calls, no network, no deployment | SQLite |
| **B — Standalone server** | `rtdb-server` (+ `rtdbctl`, SDKs, Web console) | One process exposing an HTTP API, multi-client, multi-language | InfluxDB |

Because both forms use the same data directory format, you can start embedded and later hand the
directory to `rtdb-server` with **zero migration**.

---

## 1. What you get

- **Write**: InfluxDB Line Protocol compatible *and* JSON batch writes; ≥50k points/s target throughput.
- **Query**: exactly four primitives — `range`, `last`, `count`, `aggregate`
  (`avg` / `sum` / `min` / `max` / `count` / `last`).
- **Storage**: one directory per day, capacity-rolled segment files inside it, block encoding with
  Gorilla / delta-of-delta / RLE / dictionary codecs (≥10× compression on full blocks).
- **Durability**: WAL + CRC per block; sealed segments are immutable; power-loss injection shows zero
  corruption.
- **Operations**: retention by whole day directory, cold archive (`tar.gz`), copy-a-directory backup,
  offline repair, built-in status / Prometheus metrics / liveness probe.
- **Zero runtime dependencies**: the engine, server, CLI and both SDKs depend on nothing but the Node /
  Python standard library. No native modules, no `.node` / `.exe` artifacts.
- **Multi-user**: roles `admin` / `write` / `readonly`, scrypt password hashes, revocable API tokens.

### Non-goals (by design)

Single node only (no clustering in the current release); no SQL engine, no JOINs, no transactions, no
multi-tenancy beyond directory-per-database isolation.

---

## 2. Documentation index

| # | Document | Read it when you want to… |
| - | -------- | ------------------------- |
| 01 | [Installation](./01-installation.md) | Install prerequisites, build from source, verify the build |
| 02 | [Configuration](./02-configuration.md) | Configure port, dataDir, auth, retention, storage, logging |
| 03 | [Running the server & `rtdbctl` CLI](./03-running-and-cli.md) | Start/stop the server; use every CLI subcommand |
| 04 | [HTTP API](./04-http-api.md) | Call the REST endpoints directly (curl / any language) |
| 05 | [Client SDKs (Node & Python)](./05-client-sdks.md) | Integrate from application code |
| 06 | [Embedded engine (Form A)](./06-embedded-engine.md) | Embed the engine inside your own Node process |
| 07 | [Web admin console](./07-web-admin.md) | Use / deploy the browser management console |
| 08 | [Operations & maintenance](./08-operations.md) | Backup, restore, archive, retention, repair, monitoring |
| 09 | [Developer guide](./09-developer-guide.md) | Repository layout, tests, benchmarks, contributing |
| 10 | [Smart Site demo client](./10-smart-site-demo.md) | Stream Smart Site shaped real-time data into the server (integration / load / acceptance) |
| 11 | [Storage format & write path (detailed design)](./11-segment-format.md) | Understand the physical segment layout, block encoding & CRCs, write pipeline, WAL and recovery internals |
| 12 | [Product rationale: why we built ss-rtdb](./12-product-rationale.md) | Understand the motivations, selection method and boundaries; includes the online demo at https://smartsite.top:8081/admin/ |

New users should read **01 → 03 → 04**; operators should read **02 → 08**.

---

## 3. Five-minute quickstart

Requirements: **Node.js ≥ 24** (the sources run directly through Node's native TypeScript type
stripping) and npm.

```bash
# 1. Get the source and install Node workspace dependencies
cd ss-rtdb/rtdb-node
npm install

# 2. (Optional) build the Web console — a separate npm project; skip it and /admin simply 404s
cd ../rtdb-web
npm install
npm run build

# 3. Start the server (foreground; sources run directly, no build needed)
cd ../rtdb-node
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

When authentication is explicitly enabled (`auth.enabled = true`, off by default) and no token is
configured, the server **generates a token and writes it to `./rtdb.token`** (permissions `0600`). Read it:

```bash
cat rtdb.token          # Linux / macOS
type rtdb.token         # Windows cmd
```

The console at `/admin/` opens without signing in by default (`auth.enabled = false`). Set that switch to
`true` to require a sign-in form; a fresh instance then creates the default administrator `admin` / `admin`
when the user directory is empty (see [02 — Configuration](./02-configuration.md) §6.4) and trades those
credentials for an API token. The login endpoint can also be called directly (see
[04 — HTTP API](./04-http-api.md) §7.3):

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

Write two points (Line Protocol), then read them back:

```bash
TOKEN=$(cat rtdb.token)

curl -X POST "http://127.0.0.1:6180/api/v1/write?db=plant_a" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: text/plain" \
  --data-binary $'station01.powerMeter.kwh 1024.5\nstation01.powerMeter.kwh 1030.25'

curl -X POST "http://127.0.0.1:6180/api/v1/query/last" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"db":"plant_a","metricName":"station01.powerMeter.kwh"}'
```

Sanity checks that need no credential:

```bash
curl http://127.0.0.1:6180/healthz     # {"status":"ok"}
curl http://127.0.0.1:6180/api/v1/status
curl http://127.0.0.1:6180/metrics     # Prometheus exposition
```

Open the Web console at <http://127.0.0.1:6180/admin/> (requires `npm install && npm run build` in
`rtdb-web/` — see [07](./07-web-admin.md)).

---

## 4. Repository layout

```
ss-rtdb/
├── rtdb-node/                   # Node backend — npm workspace root (package.json lives here)
│   ├── packages/
│   │   ├── core/                # @ss/rtdb-core      — engine, zero dependencies
│   │   ├── server/              # @ss/rtdb-server    — Form B HTTP service (rtdb-server)
│   │   ├── cli/                 # @ss/rtdb-cli       — rtdbctl
│   │   └── client-node/         # @ss/rtdb-client    — Node.js SDK (HTTP only)
│   ├── __tests__/               # unit / integration tests
│   ├── scripts/                 # dependency audit, throughput regression gate
│   └── package.json             # workspace root scripts
├── demo/                        # cross-runtime demo assets (not npm workspaces)
│   ├── client-python/           # ss-rtdb-client     — Python SDK (stdlib only)
│   ├── client-smart-site/       # Smart Site real-time data simulator
│   ├── conf/                    # rtdb-server.json / client-smart-site.json
│   └── data/                    # runtime data (gitignored)
├── rtdb-web/                    # Web console — independent npm project (own lockfile + build)
│   ├── src/                     # Vue 3 + Vite sources (consumes the public REST API only)
│   ├── tests/                   # node:test suites for the console helpers
│   └── package.json             # console scripts (dev / build / typecheck / test)
└── docs-o/en/                   # this documentation
```

---

## 5. Data model at a glance

```
data root (dataDir)
 └── database            # created automatically on first write; directory-level isolation
      └── metric         # flat name, e.g. "station01.powerMeter.kwh"; value type locked on first write
           └── point { timestamp: ms epoch, value: f64 | i64 | bool | string, quality?: u8 }
```

- **Value types**: `f64`, `i64`, `bool`, `string`. The first write to a metric locks its type; a later
  mismatch returns `E_TYPE_MISMATCH`.
- **i64** is limited to ±2^53 so that SDK-side numbers stay exact; **string** values are limited to
  256 UTF-8 bytes; **metric names** to 512 UTF-8 bytes.
- **Timestamps** are millisecond epoch. Line Protocol timestamps are nanoseconds and are truncated to ms.
- **Database names**: first character a letter, then letters / digits / `_`, at most 63 characters.

---

## 6. License and contact

Apache License 2.0. Every source file carries the standard Apache-2.0 header; see
[09-developer-guide.md](./09-developer-guide.md#6-coding-conventions) before submitting a patch.

- Website: <https://smartsite.top/>
- Contact: zkxxa@qq.com, zcwebms@gmail.com

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-30 | Documentation index: added 12 — Product rationale: why we built ss-rtdb (includes the online demo URL; migrated from `docs-e/-/promo`, cross-references rewritten to docs-o pages) | Hy4-preview |
| 2026-10-17 | Revision-history section introduced (earlier revisions of this page predate the log) | DeepSeek-V4.1-Flash |
| 2026-10-17 | Documentation index: added 10 — Smart Site demo client | DeepSeek-V4.1-Flash |
| 2026-10-17 | Quick start: documented console sign-in (default administrator `admin` / `ss-rtdb`) and the `POST /api/v1/auth/login` example | DeepSeek-V4.1-Flash |
| 2026-10-17 | Documentation index: added 11 — Storage format & write path (detailed design) | GLM-5.3-Flash |
| 2026-12-05 | Repository restructured for the dual-runtime layout: the Node workspace moved from `src/` to `rtdb-node/` and the Web console was extracted from `packages/admin` to the standalone `rtdb-web/` project (own `package.json`, lockfile and build); commands and paths updated accordingly | DeepSeek-V4.1-Flash |
| 2026-12-06 | Quick start now describes the default sign-in-free console (`auth.enabled = false`) and the `admin` / `admin` bootstrap credentials when authentication is enabled | Tencent Hunyuan Hy |
| 2026-12-05 | Cross-runtime demo assets moved out of `rtdb-node/packages/demo`: `client-python` / `client-smart-site` / `conf` now live in the repository-level `demo/` while `client-node` stays at `rtdb-node/packages/client-node`; §4 repository layout updated | DeepSeek-V4.1-Flash |
