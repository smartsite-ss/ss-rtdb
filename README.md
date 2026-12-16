[简体中文](./README.zh-CN.md) · **English** · [日本語](./README.ja.md) · [Deutsch](./README.de.md) · [Español](./README.es.md)

# ss-rtdb

A **lightweight real-time / time-series database** for industrial and IoT workloads. One engine, two
forms, zero runtime dependencies.

`ss-rtdb` ships both as an **embedded library** and as a **standalone service**. The two share the same
engine and the same on-disk data format, so you can start in-process and later hand the data directory to
the server with **no migration at all**.

| Form | Package / binary | What it is | Comparable to |
| ---- | ---------------- | ---------- | ------------- |
| **A — Embedded library** | `@ss/rtdb-core` | Calls the engine in-process; no network, no deployment | SQLite |
| **B — Standalone service** | `rtdb-server` (with `rtdbctl`, SDKs and the web console) | One process exposes an HTTP API to many clients in many languages | InfluxDB |

## Product introduction

Time-series data on the plant floor rarely needs a cluster: one station, one production line, one edge
gateway, a few hundred to a few tens of thousands of points per second, kept for months or years.
`ss-rtdb` is built for exactly that scale — a single process, zero third-party dependencies and one
on-disk format, usable as an embeddable library or as a standalone service.

### Trade-offs against conventional time-series stacks

| Common pain point | What ss-rtdb does |
| ----------------- | ----------------- |
| Commercial time-series databases charge per node or per series cardinality, so cost grows with every metric | Apache-2.0 with no metric-count licensing; a single node is designed to sustain the ≥50k points/s write target |
| Deployments drag in a JVM, cluster components or third-party runtimes, which is painful on industrial PCs and edge gateways | The server and CLI depend only on Node built-ins and run straight from source; a single-file exe (Node SEA, ~89 MB) also runs on a Windows industrial PC |
| A retried write duplicates data unless the application implements idempotency itself | `(metric, timestamp)` is the unique key, so duplicates are only counted in `duplicates` and clients can retry safely |
| A power cut or crash corrupts files and forces a full re-import | WAL plus per-block CRC, immutable sealed segments; 1,000 power-loss injection runs report zero corruption, and an offline `repair` command is included |
| History lives in a separate store, so queries need SQL stitching or yet another engine | Only four primitives — `range` / `last` / `count` / `aggregate` — over plain HTTP, with Node / Python SDKs and `rtdbctl` out of the box |
| Backups require downtime and exports; archiving needs custom scripts | A backup is a directory copy; retention and cold archive (`tar.gz`) work on whole-day directories, with offline `size` / `restore` |
| No console or operational view, so health is read from log files | A built-in web console (16 UI languages), `GET /api/v1/status` and Prometheus `/metrics`, plus `rtdbctl` for routine operations |

### Where it fits, and where it does not

- **Fits**: real-time acquisition at the device / line / PCS level, local caching on edge gateways, the
  history backend of a SCADA stack (such as [ss-scada](#related)), and single-node time-series analytics
  in the tens of thousands of points per second with hundreds to thousands of metrics per database.
- **Does not fit**: horizontal scaling across nodes or strongly consistent distributed writes; SQL,
  JOINs or transactions; multi-tenant isolation (today isolation is one database per directory).

To see it running, open the [live demo](https://smartsite.top:8081/admin/) or start it locally with
"Quick start" below. A standalone English one-pager lives in [PRODUCT.md](./PRODUCT.md).

## Screenshots

The screenshots below come from the live demo instance at <https://smartsite.top:8081/admin/> (Chinese UI).

| Screenshot and description |
| :---: |
| ![Admin sign-in](./docs-o/assets/admin/login.png)<br>**Sign-in** — sign in with a user name and password or a bearer token; the picker in the top-right corner switches between 16 UI languages. |
| ![Status overview](./docs-o/assets/admin/status.png)<br>**Status** — overview, write and WAL, storage and cache, runtime and query latency, with a 5-second auto refresh. |
| ![Databases](./docs-o/assets/admin/databases.png)<br>**Databases** — create databases, set whole-day retention, back up and archive. |
| ![Metrics](./docs-o/assets/admin/metrics.png)<br>**Metrics** — browse metrics by prefix and inspect their value type, point count and latest point. |
| ![Metric query](./docs-o/assets/admin/metric-query.png)<br>**Metric query** — pick a database and time range, inspect the `range` result and export it as CSV. |
| ![Access tokens](./docs-o/assets/admin/access-tokens.png)<br>**Access tokens** — manage users and roles, and issue or revoke API tokens. |

## Highlights

- **Writes**: accepts InfluxDB line protocol as well as JSON batches; the target throughput is ≥50k
  points/s and writes are idempotent per `(metric, timestamp)`, so retries are always safe.
- **Queries**: only four primitives — `range`, `last`, `count` and `aggregate`
  (`avg` / `sum` / `min` / `max` / `count` / `last`, where `avg` is time-weighted).
- **Storage**: one directory per day with capacity-rolled segment files inside; block encoding uses
  Gorilla / delta-of-delta / RLE / dictionary coding for ≥10× whole-block compression.
- **Durability**: WAL plus per-block CRC; sealed segments are immutable; power-loss injection testing
  reports zero corruption.
- **Operations**: whole-day retention, cold archive (`tar.gz`), backup-by-copying-the-directory, offline
  repair, built-in status, Prometheus metrics and a liveness probe.
- **Zero runtime dependencies**: the engine, server, CLI and both SDKs use nothing but the Node / Python
  standard library — no native modules, no `.node` / `.exe` artifacts.
- **Multi-user**: `admin` / `write` / `readonly` roles, scrypt password hashing and revocable API tokens.

> Deliberate non-goals: single node only (this release has no clustering); no SQL engine, JOINs or
> transactions; no multi-tenancy beyond the "one database, one directory" isolation.

## Documentation

English is the original text and Chinese is the full translation; the two sets map page for page.

| # | English docs | 中文文档 |
| - | ------------ | -------- |
| — | [Docs home](./docs-o/en/README.md) | [文档首页](./docs-o/zh/README.md) |
| 01 | [Installation](./docs-o/en/01-installation.md) | [安装](./docs-o/zh/01-installation.md) |
| 02 | [Configuration](./docs-o/en/02-configuration.md) | [配置](./docs-o/zh/02-configuration.md) |
| 03 | [Running the server & `rtdbctl`](./docs-o/en/03-running-and-cli.md) | [运行服务与 `rtdbctl` CLI](./docs-o/zh/03-running-and-cli.md) |
| 04 | [HTTP API](./docs-o/en/04-http-api.md) | [HTTP API](./docs-o/zh/04-http-api.md) |
| 05 | [Client SDKs](./docs-o/en/05-client-sdks.md) | [客户端 SDK（Node 与 Python）](./docs-o/zh/05-client-sdks.md) |
| 06 | [Embedded engine](./docs-o/en/06-embedded-engine.md) | [嵌入式引擎（形态 A）](./docs-o/zh/06-embedded-engine.md) |
| 07 | [Web admin console](./docs-o/en/07-web-admin.md) | [Web 管理控制台](./docs-o/zh/07-web-admin.md) |
| 08 | [Operations & maintenance](./docs-o/en/08-operations.md) | [运维与维护](./docs-o/zh/08-operations.md) |
| 09 | [Developer guide](./docs-o/en/09-developer-guide.md) | [开发者指南](./docs-o/zh/09-developer-guide.md) |
| 10 | [Smart Site demo client](./docs-o/en/10-smart-site-demo.md) | [Smart Site 数据模拟客户端](./docs-o/zh/10-smart-site-demo.md) |
| 11 | [Storage format & write path](./docs-o/en/11-segment-format.md) | [存储格式与写入路径（细化设计）](./docs-o/zh/11-segment-format.md) |
| 12 | [Product rationale: why we built ss-rtdb](./docs-o/en/12-product-rationale.md) | [立项逻辑：为什么自研 ss-rtdb](./docs-o/zh/12-product-rationale.md) |

New users should read **01 → 03 → 04**; operators should read **02 → 08**.

## Quick start

Requirements: **Node.js ≥ 24** (the sources run directly through Node's native TypeScript type
stripping) and npm.

```bash
# 1. Install the workspace dependencies (the npm workspace root is rtdb-node/)
cd rtdb-node
npm install

# 2. Start the server (foreground)
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

When authentication is explicitly enabled (`auth.enabled = true`; it is off by default) the server
generates a token and writes it to `./rtdb.token`:

```bash
cat rtdb.token          # Linux / macOS
type rtdb.token         # Windows cmd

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

Credential-free health checks: `/healthz`, `/api/v1/status`, `/metrics` (Prometheus).
Web console: <http://127.0.0.1:6180/admin/> (`npm install && npm run build` in `rtdb-web/` first, see document 07).

The console opens without signing in by default (`auth.enabled = false`). Set that switch to `true` to
require a sign-in; on the first start, when the user directory is empty, the default administrator
`admin` / `admin` is created (see document 02 §6.4). Signing in exchanges those credentials for an API
token; you can also call the login endpoint directly:

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

Embedded usage (form A):

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();
await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
]);
await rtdb.close();
```

## Live demo

A public instance is deployed with the repository, so the web console and the HTTP API can be tried
without a local installation:

| Item | Address / notes |
| ---- | --------------- |
| Entry point | <https://smartsite.top:8081/> (302 redirect to the console) |
| Web console | <https://smartsite.top:8081/admin/> |
| Credentials | `admin` / `admin` (bootstrap administrator — change the password right after signing in) |
| Sample data | Database `smart_site_remote`: 44 simulated metrics (f64 / i64 / bool / string, 1 s sampling) |
| No-auth endpoints | `/healthz`, `/api/v1/status`, `/metrics` (Prometheus) |
| API reference | `/api/docs` (OpenAPI JSON at `/api/docs/openapi.json`) |

```bash
curl https://smartsite.top:8081/healthz
curl https://smartsite.top:8081/api/v1/status
```

> The port is **TLS-only**: `http://…:8081` fails the handshake (`wrong version number`), use `https://`.
> Queries and writes need a token (the console exchanges your credentials for one). The sample data is
> written by this repository's simulation client and can be regenerated at any time:

```bat
cd f:\work\smartdata\202603_trace\trunk\code\ss-rtdb
bin\start-demo-server.bat remote smartsite.top:8081 --duration 60 --interval 1000
```

The positional target, the token resolution order and the exit codes are documented in
[document 10 §3.5](./docs-o/en/10-smart-site-demo.md).

## Repository layout

```
ss-rtdb/
├── bin/                         # start / packaging scripts (start-server / build-release / build-sea ...)
├── conf/                        # rtdb-server.json — default server config, auto-loaded from the working directory
├── rtdb-node/                   # Node backend — npm workspace root (run its npm commands here)
│   └── packages/
│       ├── core/                # @ss/rtdb-core      — engine, zero runtime dependencies
│       ├── server/              # @ss/rtdb-server    — the form-B HTTP service (rtdb-server)
│       ├── cli/                 # @ss/rtdb-cli       — rtdbctl
│       └── client-node/         # @ss/rtdb-client    — Node.js SDK
├── demo/                        # cross-runtime demo assets (not npm workspaces)
│   ├── client-go/               # Go SDK (standalone module smartsite.top/ss-rtdb/demo/client-go)
│   ├── client-python/           # ss-rtdb-client     — Python SDK (standard library only)
│   ├── client-smart-site/       # Smart Site real-time data simulation client
│   ├── conf/                    # rtdb-server.json / client-smart-site.json
│   └── data/                    # runtime data (gitignored)
├── rtdb-web/                    # Web console — independent npm project (own lockfile and build)
│   ├── src/                     # Vue 3 + Vite sources (consumes the public REST API only)
│   └── tests/                   # node:test suites for the console helpers
└── docs-o/
    ├── en/                      # English documentation
    └── zh/                      # Chinese documentation
```

## License and contact

Apache License 2.0 — every source file carries the standard Apache-2.0 header. Read
[developer guide §6 coding conventions](./docs-o/en/09-developer-guide.md) before sending a patch.

- Website: <https://smartsite.top/>
- Contact: zkxxa@qq.com, zcwebms@gmail.com
- Related projects and WeChat QR codes: [see "Related projects & contact" below](#related)

---

<a id="related" name="related"></a>

## Related projects & contact

### Related projects

Both projects belong to the Smart Site family: one handles HMI configuration and device acquisition,
the other provides time-series storage. Used together they cover the full
"acquire → configure → store → analyse" chain.

| Project | Description | Links |
| ------- | ----------- | ----- |
| **ss-scada** (Smart Site) | Open-source SCADA configuration software and industrial data visualisation platform: drag-and-drop HMI editing, Modbus / OPC UA / MQTT / S7 acquisition, alarm and script engines, built-in history service. | [Gitee](https://gitee.com/stuhu/ss-scada) · [GitHub](https://github.com/smartsite-ss/ss-scada) · [Live demo](https://smartsite.top/) (`test` / `test`) |
| **ss-rtdb** (this repo) | Lightweight real-time / time-series database: usable as ss-scada's history backend, or embedded in any Node / Python application on its own. | [Gitee](https://gitee.com/stuhu/ss-rtdb) · [GitHub](https://github.com/smartsite-ss/ss-rtdb) · [Live demo](https://smartsite.top:8081/admin/) |

### Contact

For technical exchange, commercial cooperation or custom development, use any channel below.

<table>
  <tr>
    <td align="center"><img src="./docs-o/assets/contact/official-account.jpg" width="220" /><br /><strong>WeChat official account</strong><br />Product news and release notes</td>
    <td align="center"><img src="./docs-o/assets/contact/video-account.jpg" width="220" /><br /><strong>WeChat Channels</strong><br />Demos and tutorials</td>
    <td align="center"><img src="./docs-o/assets/contact/developer-wechat.png" width="220" /><br /><strong>Developer WeChat</strong><br />Technical exchange and business enquiries</td>
  </tr>
</table>

- Phone: 15116488853
- Email: zkxxa@qq.com, zcwebms@gmail.com

> If ss-rtdb helps you, a Star is welcome — and try the complete SCADA platform at
> [ss-scada](https://gitee.com/stuhu/ss-scada); the two projects are built to work together.

---

## 更新日志 / Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-30 | Added document 12 — product rationale: why we built ss-rtdb (English/Chinese pair, including the live console entry <https://smartsite.top:8081/admin/>) | Hy4-preview |
| 2026-10-17 | Rewrote the two-line placeholder into the project front page: positioning and form comparison, capability overview, bilingual documentation index, quick start, repository layout, license and contact | DeepSeek-V4.1-Flash |
| 2026-10-17 | Added document 10 — Smart Site data simulation client (English/Chinese pair) | DeepSeek-V4.1-Flash |
| 2026-10-17 | Quick start now covers console sign-in: bootstrap administrator `admin` / `ss-rtdb` and a `POST /api/v1/auth/login` example | DeepSeek-V4.1-Flash |
| 2026-10-17 | Repository layout now lists `bin/` and `conf/` (default server config `conf/rtdb-server.json`, auto-loaded at runtime) | DeepSeek-V4.1-Flash |
| 2026-10-17 | Added document 11 — storage format and write path (detailed design, English/Chinese pair) | GLM-5.3-Flash |
| 2026-10-18 | Added the "Live demo" section: console entry, bootstrap administrator, sample database `smart_site_remote`, observability endpoints and API reference for the public instance <https://smartsite.top:8081/>, plus a note that the port is TLS-only and the sample data can be regenerated with `bin\start-demo-server.bat remote` | DeepSeek-V4.1-Flash |
| 2026-11-14 | Turned this page into a single bilingual file: a language switcher at the top, the full English text and English docs index first, the full Chinese text after `---`; GitHub and Gitee render the same `README.md`, so both ends show Chinese and English | DeepSeek-V4.1-Flash |
| 2026-11-14 | Switched the bilingual order to Chinese first: the full `## 简体中文` text comes first, the full `## English` text after `---`; each part links to the other, so the first screen is Chinese | DeepSeek-V4.1-Flash |
| 2026-11-14 | Added a screenshots section with six live captures (sign-in, status, databases, metrics, metric query, access tokens); images are stored with English file names under `docs-o/assets/admin/` | DeepSeek-V4.1-Flash |
| 2026-11-14 | Translated the whole revision log into English and moved the table to `Date / Change / Model`; the heading keeps the `## 更新日志` prefix so the AGENTS.md §7 self-check still matches | DeepSeek-V4.1-Flash |
| 2026-11-14 | Added a "Related projects & contact" section: cross-links to ss-scada (Gitee / GitHub / live demo) in both directions, plus the WeChat official account, Channels and developer WeChat QR codes under `docs-o/assets/contact/` and the contact phone number | DeepSeek-V4.1-Flash |
| 2026-11-14 | Added a full product introduction to the first screen: a pain-point vs. solution table (licensing, deployment weight, idempotent retries, crash safety, query surface, backup/archive, console) and a "fits / does not fit" list, mirrored as `### Product introduction` in the English section | DeepSeek-V4.1-Flash |
| 2026-11-14 | Moved the simple English introduction into a standalone [PRODUCT.md](./PRODUCT.md) and linked it from both the Chinese and the English product sections | DeepSeek-V4.1-Flash |
| 2026-12-05 | Repository restructured for the dual-runtime layout: the Node workspace moved from `src/` to `rtdb-node/` and the Web console was extracted from `packages/admin` to the standalone `rtdb-web/` project (own `package.json`, lockfile and build); commands and paths updated accordingly | DeepSeek-V4.1-Flash |
| 2026-12-05 | Cross-runtime demo assets moved out of `rtdb-node/packages/demo`: `client-python` / `client-smart-site` / `conf` now live in the repository-level `demo/` while the Node SDK stays at `rtdb-node/packages/client-node`; both repository-layout diagrams updated | DeepSeek-V4.1-Flash |
| 2026-12-05 | The Go SDK moved to `demo/client-go/` as a standalone module (`smartsite.top/ss-rtdb/demo/client-go`, standard library only); `rtdb-go` references it through `require` + `replace ../demo/client-go`, and both repository-layout diagrams were updated | DeepSeek-V4.1-Flash |
| 2026-12-06 | Console locale set aligned with Smart Scada at 16 (adds Malay and Arabic); the console screenshot captions now say 16 UI languages | DeepSeek-V4.1-Flash |
| 2026-12-06 | `auth.enabled` now defaults to `false` for a sign-in-free console; when authentication is enabled the bootstrap credentials are `admin` / `admin`. Quick-start, demo credentials and both README sections updated | Tencent Hunyuan Hy |
| 2026-12-16 | Split the bilingual README into per-language files (ss-scada layout): `README.md` keeps the English text, while `README.zh-CN.md` / `README.ja.md` / `README.de.md` / `README.es.md` carry the translations; each file starts with a one-line language navigation, and the English console-language count was corrected from 14 to 16 | GLM-5.3-Flash |
