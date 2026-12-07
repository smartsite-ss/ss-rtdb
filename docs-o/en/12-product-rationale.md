# 12 — Product rationale: why we built our own time-series database

![Cover](../assets/cover-12-rationale.jpg)

> "There are plenty of existing options — so why write your own?" That is the question a project
> proposal most has to answer, and most easily glosses over.
> This page documents **our own selection method**, not a review or ranking of competing products:
> the tables only record publicly verifiable facts (license terms, product shapes, official docs)
> and what those facts meant **for our** decision. No product is judged as better or worse.
> See §8 for trademarks, licensing and disclaimer.

**Try it online** (no installation needed — open in your browser:
[https://smartsite.top:8081/admin/](https://smartsite.top:8081/admin/))

| Item | Detail |
| ---- | ------ |
| Console URL | <https://smartsite.top:8081/admin/> |
| Sign-in | `admin` / `admin` (bootstrap administrator — change the password right after login) |
| Sample data | Database `smart_site_remote`: 44 simulated metrics (f64 / i64 / bool / string), one sample per second |
| Unauthenticated endpoints | `/healthz`, `/api/v1/status`, `/metrics`, `/api/docs` |

> That port is **TLS-only**: `http://…:8081` fails the handshake (`wrong version number`) — use `https://`.
> The sample data is written by the bundled
> [Smart Site simulation client](./10-smart-site-demo.md) and can be regenerated at any time.

---

## 1. Motivation: the four real reasons

The project was not started to "build a faster database". It was started because four concrete things
could not be achieved otherwise — each one maps to a real delivery problem.

### 1.1 TypeScript, for same-stack integration

The platform's own stack is TypeScript: Vue 3 + TS on the front end, Node / TS on the back end.
Had the storage layer been written in Java, Go or C++, it would have introduced a language boundary —
build artifacts would have to be assembled across languages, type contracts maintained twice,
and debugging would mean switching between two toolchains.

What choosing the **same language** actually buys:

- **Shared type definitions**: SDK, DTOs and internal interfaces derive from one type source,
  so "changed on one side, not the other" cannot happen.
- **Same npm workspace**: `@ss/rtdb-core` is referenced directly by upper layers as a workspace
  package — no subprocess calls, no cross-language serialization, no extra release pipeline.
- **Same quality gates**: `npm run typecheck` / `test` / `check:deps` all run together, with no
  per-component CI pipeline to maintain.
- **Staff reuse**: whoever can modify the platform can modify the storage layer — this is what
  makes in-house development viable for a small team.
- **Easier localization delivery (China domestic OS/CPU targets)**: the runtime closure has zero
  third-party and zero native dependencies (enforced by the `check:deps` gate), so platform
  compatibility reduces to the language runtime itself instead of per-library builds.

Runtime requirement **Node.js ≥ 24** (the sources run directly through Node's native TypeScript type
stripping, with no compile step) — see [01 — Installation](./01-installation.md).

### 1.2 Process-level integration (SDK packages) for different delivery scenarios

The same engine ships in two forms that **share one disk format**:

| Delivery scenario | Form | Why |
| ----------------- | ---- | --- |
| Edge box, one collector process owns the data | **Form A: `@ss/rtdb-core` embedded in-process** | No extra process, no port, no startup hook or daemon; writes degrade to in-process function calls |
| Multiple clients, multiple languages, remote access | **Form B: `rtdb-server` + `rtdbctl` + SDKs** | HTTP API + CLI + Node / Python SDK + built-in console |
| Small now, larger later | **Start with A, move to B** | Hand the same data directory to the server — **no migration at all** |

The scenario changes, the data and the calling code do not — only the entry point changes. Both SDKs
ship as packages (the Node SDK has zero third-party dependencies, the Python SDK relies only on the
standard library — see [05 — Client SDKs](./05-client-sdks.md)), so "which package" is a pure
deployment decision rather than a re-engineering project.

### 1.3 A centralized web admin console, usable out of the box

You get a management UI right after installation (`http://127.0.0.1:6180/admin/`) — no separate
backend service to deploy, no desktop client to install. Five panels cover daily needs
(details in [07 — Web admin console](./07-web-admin.md)):

| Panel | Coverage |
| ----- | -------- |
| **Status** | Uptime, read/write rates, WAL backlog, cache hit rate, latency percentiles, CPU / memory |
| **Databases** | Disk usage (segment / index / WAL split), per-day breakdown, in-place retention policy edits |
| **Metrics** | Inventory + live values (auto-refresh) + trend preview (raw / aggregated / interpolated) + CSV / Excel export |
| **Backup** | One-click backup for a day range; reports mode, range, file count and bytes afterwards |
| **Access control** | Users and roles (create / update / enable / disable / delete), token issuance and revocation, per-token access and write rate |

Two design choices keep it simple: **API-first** (the console bypasses nothing — it consumes exactly
the same public REST surface, so anything a script can do the UI can do and vice versa) and a
**multilingual UI** (English and Chinese built in; no language state on the server). It can also be
deployed **standalone** as a static site, pointed at any instance by entering a remote URL and token.

### 1.4 Fully time-series storage: one directory per day, easy to move, back up and manage

The layout is organized purely by time — the **day directory (`yyyyMMdd/`) is the operations unit**
(see [11 — Storage format & write path](./11-segment-format.md)):

```
{dataDir}/
└── {database}/                 # one directory per database
    └── 20261017/               # one directory per day
        ├── 20261017-000.seg    # size-rolled segment files (read-only and immutable once sealed)
        ├── 20261017-000.idx    # index mirror (rebuildable)
        └── 20261017.wal
```

Direct benefits (commands in [08 — Operations & maintenance](./08-operations.md)):

- **Move / copy = backup**: copying a day directory is a complete backup of that day — `cp`,
  `rsync` or volume snapshots all work. No proprietary export format, no companion tooling.
- **Retention = delete a directory**: expiry removes whole day directories; it never competes with
  active writes and never creates compaction pressure.
- **Damage is contained within one directory**: per-block CRC keeps trouble inside the affected
  block; other days are unaffected.
- **Archival and selective restore**: `tar.gz` cold archives; manifest-based range backups support
  **per-day merge** restores, so you can backfill a few days without touching the rest of history.

In one line: **operations degrade to plain file and directory operations** — field engineers do not
have to learn a new format first.

> None of these four reasons is "we want to build the fastest time-series database in the world".
> The goal was to align storage with how the platform delivers software across four layers —
> language, form factor, interface and file organization. Performance is a result, not a starting point.

---

## 2. Sorting out the facts during selection

Before writing any code, we went through publicly available material on mainstream time-series /
real-time databases: licensing, form factor, query dialects and operations.
The table below contains **only two things**: publicly verifiable facts (license terms, product
shapes, official docs) and what those facts meant for our decision.

> Every statement below is based on upstream public documentation; all these products evolve, so
> consult their latest documents for current terms. If we cannot substantiate a claim, it is not here.

| Product | Publicly verifiable facts | Consequence for our selection |
| ------- | ------------------------- | ----------------------------- |
| **InfluxDB** | 2.x (Flux) and 3.x (SQL + an InfluxQL subset) use different query languages; OSS / Core and Enterprise editions differ in HA and replication features | Binding to its query language means a query-layer rewrite on major upgrades; feature tiers mean "OSS equals full featured" cannot be assumed |
| **TDengine** | The OSS version is AGPLv3 (a commercial license is also offered); backup and remote DR are Enterprise features; its SQL dialect differs from standard SQL; storage and API changed across 1.x → 2.x → 3.x | Whether AGPLv3 is compatible with how we distribute the product must be assessed; dialect differences mean existing queries have to be rewritten; migration windows enter long-term cost |
| **Apache IoTDB** | Ships standalone and clustered (ConfigNode / DataNode multi-role) forms with different features and operational models; session API and config items changed from 0.x to 1.x | The clustered form carries more operational roles — check whether it fits a single-box delivery; API churn needs regression budget |
| **TimescaleDB** | Shipped as a PostgreSQL extension; uses the Timescale License (TSL); some distributed and advanced compression features are in higher tiers / cloud | Adopting it means operating a full PostgreSQL alongside it; license terms must be assessed against the distribution model |
| **VictoriaMetrics** | Uses MetricsQL (an extended PromQL dialect); the data model is numeric-first; downsampling is in higher tiers | Non-numeric data points need a separate channel; without built-in downsampling, long-range analysis needs custom pre-aggregation |
| **QuestDB** | Java service form factor; replication and backup sync are in higher tiers | The runtime stack sets the resource floor — check whether it can go down to edge devices |
| **GreptimeDB** | The distributed form depends on etcd and object storage; the project is relatively new | More components to depend on; maturity should be judged against production case studies |
| **openGemini** | Initiated and led by Huawei; documentation is mainly Chinese | Ecosystem and documentation language should be assessed against delivery regions |
| **DolphinDB** | Commercially licensed; ships its own scripting language, aimed primarily at quantitative finance | License cost and staffing cost belong in long-term budgeting |

Abstracting that table gives five conclusions relevant to selection:

1. **A query language is a long-lived commitment.** Whatever the dialect (Flux, MetricsQL, someone's
   SQL variant), once upper-layer queries are written in it, every later analysis, dashboard and
   report is bound to it.
   Our response: narrow the query surface to **four primitives + Line Protocol** and invent no dialect.
2. **Tiering between open-source and commercial editions has to be accepted up front.** Backup, DR,
   replication, downsampling and multi-node capabilities — things you always need eventually — live in
   higher paid tiers for several of these products.
   Our response: building it ourselves means we set the capability boundary; there is no tier gap.
3. **License terms must be compatible with how you distribute.** AGPLv3, TSL and various community
   edition limits all need clause-by-clause review when you embed software into a product you ship.
   Our response: **own Apache-2.0 implementation** — terms permit closed-source distribution
   (still do your own compliance check; see §8).
4. **Runtime weight decides how far down it can go.** Form factors depending on a full database or a
   heavy runtime do not fit edge boxes, and no amount of tuning fixes that.
   Our response: **the embeddable form** (engine, server, CLI and both SDKs depend only on the
   language standard library).
5. **Background compaction is a major source of complexity.** Several products invest substantial
   engineering in it.
   Our response: **append-only, never merged** — that stage is absent structurally.

---

## 3. Four routes and the decision

| Route | Migration cost | Main uncertainties | Preconditions |
| ----- | -------------- | ------------------ | ------------- |
| A · Keep the existing third-party store, pin the version | Lowest | Long-term maintenance status of its query language; edge-side deployment burden | Short-term transition |
| B · Migrate to TDengine | Query-layer rewrite + license assessment | Medium | Strong localization/performance needs and budget for the commercial license |
| C · Migrate to IoTDB | Query-layer rewrite + Java runtime operations | Medium | Device-tree model fit is high |
| D · **Build ss-rtdb in-house** | One-off investment, delivered in stages | Power-loss consistency, compression engineering, out-of-order backfill | Localization delivery + edge standalone + semantic control: **all three hold** |

**The credibility of any conclusion depends on how conservative its feasibility judgement is.**
The assessment did not say "this will definitely work". It said:

> **Feasible — but only within the boundaries of "narrow query surface + single node + slow variables".**

That sentence matters. Writing your own time-series store is feasible because **the query surface of
an industrial real-time database is an order of magnitude narrower than that of a general-purpose
database**: in-memory hot area + disk history + compressed archive is all there is, and the consuming
scenarios (latest value, trend, period-delta reports, alarms) never need a SQL engine, JOINs or
transactions — which is exactly why complexity can be contained.

### Breaking that judgement down

| Dimension | Verdict | Reasoning |
| --------- | ------- | --------- |
| Technical feasibility | **High** | The essential structure of an industrial RTDB is clear; single-box products such as openPlant / RealHistorian show the commercial threshold is manageable at small-to-medium scale |
| Platform fit | **High** | Every consuming scenario above needs no SQL engine, JOINs or transactions — precisely why complexity can be contained |
| Core risks | **Power-loss consistency and crash recovery (hardest)**, compression engineering, out-of-order backfill | See §4 |
| Delivery approach | Staged, **with hard acceptance criteria per stage** | Stage one's acceptance items were exactly two hard numbers: compression ratio and power-loss — if those fail, nothing later matters |

**Decision**: with all three preconditions holding, the project moved to the POC stage while keeping
the existing route untouched in parallel, and froze the upper storage layer's public methods into a
**storage contract** (a step that pays off under any later route).

---

## 4. Risk list and current state

| # | Hard part | Mitigation | Current state |
| - | --------- | ---------- | ------------- |
| D1 | Power-loss consistency and crash recovery | WAL + per-block CRC + defensive parsing + strict fsync ordering | 20 sampled SIGKILL rounds, 346 200 acknowledged points: **zero loss, zero value divergence**; full-scale 1 000 rounds **pending** |
| D2 | Compression engineering | Per-block codec auto-selection (Gorilla / delta-of-delta / RLE / dictionary / zlib), moving tuning from user to engine | On synthetic data at full-block size (16 384 points): **10.06×** (≈1.59 B/point, acceptance floor 10× — **borderline**); small blocks (144 points) 7.53× |
| D3 | Out-of-order writes and backfill | Blocks are split by data day: late historical points form their own block and a fresh capacity segment in that day's directory; sealed segments are never rewritten or re-sorted | Implemented; `engine.test.ts` covers "write now → backfill yesterday → write now again" across flush and reopen, `write-path.test.ts` covers day-split blocks and directory placement |
| D4 | Aggregation / retention consistent with computation semantics | Aggregation push-down validated against business semantics; retention only deletes whole day directories | Time-weighted `avg` semantics are fixed in the docs and covered by a dedicated unit test (`engine.test.ts`) |
| D5 | Interface discipline | No home-grown SQL; the four primitives were promoted directly from existing public methods | The query surface has remained `range` / `last` / `count` / `aggregate` (plus `at` interpolation) |
| D6 | Single-node form has no built-in HA | File-level backup + restore drills; boundaries documented | `rtdbctl` provides backup / restore / archive / repair, guarded by `E_DB_LOCKED` mutual exclusion |
| D7 | Tooling and ecosystem | Backup / restore / migration / monitoring are release gates — no release without them | Shipped: CLI + Node / Python SDKs + web console + Prometheus metrics |

D1 was the one item tagged as "get it wrong once and you lose industrial credibility". It rests on
three mechanisms rather than promises: WAL fsync first → segment fsync → only then release the WAL;
block parsing tolerates truncation (instead of discarding the whole file); and cross-check tests
confirm consistency across crashes.

> Every conclusion in this section comes from **our own measurements**, published together with the
> scripts, raw results and environment notes so you can reproduce them (benchmark suite: see
> [09 — Developer guide](./09-developer-guide.md)). This is **not an independent third-party
> evaluation**. See §6 for the limits of these numbers.

---

## 5. Our positioning

The above collapses into one table — it is also the validation of the four motivations in §1:
the left column is the **common approach** in this product category, the middle column is ss-rtdb.

| Dimension | Common approach | ss-rtdb | Why it matters |
| --------- | --------------- | ------- | -------------- |
| **Deployment form** | Mostly a standalone database service process | **Embedded library + standalone server, both forms**, sharing one disk format | Edge writes degrade to in-process calls; upgrading to the server form later needs no migration |
| **Runtime dependencies** | Often heavy runtimes or native extensions | **Zero third-party, zero native modules** (engine + server + CLI + both SDKs depend only on the language standard library) | Enforced by the `check:deps` gate; platform compatibility reduces to the runtime itself |
| **License** | Various licenses needing clause-by-clause review against distribution | **Own Apache-2.0 implementation** | Terms permit closed-source distribution (still do your own compliance check) |
| **Background compaction** | Most implementations merge in the background | **Never merged — writes are final** | No write amplification, no background IO spikes, no compaction-time jitter |
| **Operations model** | Usually dedicated tools or proprietary export formats | **Copy the directory to back up**; day directory = retention / backup / damage-containment unit | `cp`, `rsync` and volume snapshots all work — nothing new to learn |
| **Query surface** | Different dialects per vendor | **Four primitives + Line Protocol** | Reduces how tightly applications bind to one query language |
| **Data model** | Flexible tag / label dimensions, but cost rises with cardinality | Flat metric names; no hard limit on metric count | Modelling discipline is no longer a prerequisite for performance |

The **two forms** deserve their own note. Being embeddable into a host process as an in-process
library is uncommon among the products we reviewed, and it happens to solve two problems at once:

- **Edge standalone**: integrate into the collector program — no extra process, no port, no separate daemon.
- **Centralized deployment**: hand the same data directory to `rtdb-server` and it becomes a
  multi-language HTTP service.

Both use the same code and the same data, so there is no "light version vs full version" split.

---

## 6. Boundaries we cannot get around

Any honest write-up needs this section.

**Explicitly out of scope (design choices, not backlog):**

- SQL engine, JOINs, transactions, multi-tenancy
- Clustering (the current version targets single node)
- High-frequency financial scenarios (we target slow-variable industrial data sampled every second to every minute)

**Known gaps (all from our own measurements under a specific environment):**

- Counting and window aggregation are slower than InfluxDB 2's block-level pre-aggregation path (≈3–6×);
- 20 000 rows/batch writes are slower than the TSM engine and TDengine (≈1.5×), with a P99 segment-roll
  spike of 2.8 s observed at that batch size;
- Full-range scanning is slower than InfluxDB 3's columnar + vectorized execution;
- Compatibility-layer semantics differ from native InfluxDB: repeated points across requests are
  first-writer-wins (InfluxDB is last-write-wins), nanoseconds truncate to milliseconds, field types
  are permanently locked, and InfluxQL only sees metrics written through the compatibility layer
  (see [04 — HTTP API](./04-http-api.md) §10).

**Testing not yet finished (please do not cite it as done):**

- Power-loss injection completed only as 20 sampled rounds; full-scale 1 000 rounds pending;
- All three comparison rounds used a single connection with sequential requests — no multi-client
  concurrency or long-duration soak testing.

Stating the boundaries makes the rest more credible: **the design of these acceptance items, their
thresholds and the items that did not pass are published alongside the results.**

---

## 7. Three trade-offs that look right in hindsight

1. **Freeze the interface before writing the engine.** The storage contract (four primitives +
   writeBatch) was frozen before the first line of engine code, so no later optimization could drift
   into "let's add SQL while we are at it".
2. **Put the hardest thing first.** D1 (power-loss consistency) was our top risk, so the POC's first
   acceptance criteria were exactly two hard numbers: compression ratio and power-loss — if those
   fail, a polished UI and toolchain do not matter.
3. **Constraints grow into product features.** Zero dependencies looked like a harsh limitation, and
   it became one of the best delivery properties: platform compatibility plus third-party compliance
   and security review are all handled by one gate, `check:deps`.

---

## 8. Trademarks, licensing and disclaimer

- Third-party product names, trademarks and service names appearing on this page (InfluxDB /
  InfluxQL / Line Protocol, TDengine, TimescaleDB, VictoriaMetrics, QuestDB, GreptimeDB, openGemini,
  DolphinDB, Apache IoTDB, SQLite, PostgreSQL, Grafana, Telegraf, …) belong to their respective
  owners. They are mentioned **solely to describe our selection process and interface compatibility**
  and imply no approval, endorsement or partnership.
- ss-rtdb's compatibility with Line Protocol / InfluxQL is an **independent implementation** based on
  public material, with no affiliation with or endorsement from InfluxData. Scope and known
  differences: see [04 — HTTP API](./04-http-api.md) §10.
- Statements about third-party products rely on their **public documentation and license terms**, and
  are limited to "what that fact meant for this decision". Details change as upstream versions evolve;
  consult each project for the authoritative wording. If anything here is inaccurate, tell us via the
  contacts below and we will correct it.
- Performance figures come from **our own measurements** in a specific environment (16-core dev
  machine, mechanical disk, real-time virus scanning enabled, single connection, sequential requests).
  This is not an independent third-party evaluation and does not represent results in any given
  production environment.

---

## 9. Project links

| Item | Address |
| ---- | ------- |
| **Online demo** | <https://smartsite.top:8081/admin/> (`admin` / `admin`, TLS-only) |
| GitHub | <https://github.com/smartsite-ss/ss-rtdb.git> |
| Gitee (mirror) | <https://gitee.com/stuhu/ss-rtdb.git> |
| Website | <https://smartsite.top/> |
| Contact | zkxxa@qq.com, zcwebms@gmail.com |

---

## 10. Next steps

- [01 — Installation](./01-installation.md) — prepare an environment and get it running
- [06 — Embedded engine (Form A)](./06-embedded-engine.md) — the in-process integration form
- [08 — Operations & maintenance](./08-operations.md) — directory-copy backup, retention, archive, repair
- [11 — Storage format & write path](./11-segment-format.md) — full technical detail behind §1.4

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-30 | Migrated from `docs-e/-/04-…-why we built…md` and numbered 12: four motivations, fact table, routes and decision, risk list (D1–D7), positioning table, boundaries, retrospective trade-offs, trademark disclaimer; added the online demo URL <https://smartsite.top:8081/admin/> and project links; cross-references rewritten to docs-o pages | Hy4-preview |
| 2026-11-07 | D3 current state rewritten to the real implementation (day-split blocks + fresh capacity segments), with the `engine.test.ts` / `write-path.test.ts` cross-day backfill regression cases | Tencent Hunyuan Hy |
| 2026-12-06 | Online demo credentials updated to `admin` / `admin` (the bootstrap administrator when authentication is enabled on an otherwise sign-in-free instance) | Tencent Hunyuan Hy |
