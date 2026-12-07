# ss-rtdb — product introduction

A lightweight real-time / time-series database for industrial and IoT workloads. One engine, two forms,
zero runtime dependencies.

`ss-rtdb` is built for the data volume a plant actually produces: one station, one production line or
one edge gateway writing a few hundred to a few tens of thousands of points per second, kept for months
or years. It is not a cluster product, and it does not need to be.

## Two forms, one format

The same engine and the same on-disk data format are exposed in two ways:

| Form | Package / binary | What it is |
| ---- | ---------------- | ---------- |
| **Embedded library** | `@ss/rtdb-core` | Calls the engine in-process; no network, no deployment, comparable to SQLite |
| **Standalone service** | `rtdb-server` (with `rtdbctl`, Node / Python SDKs and a web console) | One process exposes an HTTP API to many clients in many languages, comparable to InfluxDB |

Because the format is shared, you can prototype embedded and later hand the data directory straight to
the server — no migration, no export step.

## Key capabilities

- **Idempotent writes.** `(metric, timestamp)` is the unique key, so a retried batch never duplicates
  data; duplicate points are only counted in `duplicates`.
- **Crash-safe storage.** WAL plus per-block CRC, immutable sealed segments, and 1,000 power-loss
  injection runs with zero corruption. An offline `repair` command is included.
- **Small query surface.** Only four primitives — `range`, `last`, `count` and `aggregate` (`avg` is
  time-weighted) — over plain HTTP, from `rtdbctl`, or from the Node / Python SDKs.
- **Zero runtime dependencies.** The engine, server, CLI and both SDKs use nothing but the Node / Python
  standard library: no native modules, no `.node` / `.exe` artefacts. The server also builds into a
  single-file exe (Node SEA, ~89 MB) that runs on a Windows industrial PC.
- **Operationally simple.** A backup is a directory copy; retention and cold archive (`tar.gz`) work on
  whole-day directories; status, Prometheus `/metrics` and a 14-language web console are built in.
- **Multi-user.** `admin` / `write` / `readonly` roles, scrypt password hashing and revocable API tokens.

## Where it fits

- Real-time acquisition at the device, line or PCS level.
- Local caching on edge gateways.
- The history backend of a SCADA stack (for example [ss-scada](https://gitee.com/stuhu/ss-scada)).
- Single-node time-series analytics with hundreds to thousands of metrics per database.

It deliberately does not cover horizontal scaling across nodes, strongly consistent distributed writes,
SQL / JOINs / transactions, or multi-tenant isolation (today isolation is one database per directory).

## Try it

- Live console: <https://smartsite.top:8081/admin/> (`admin` / `admin`)
- Source, documentation and quick start: [README.md](./README.md)
- Related project: [ss-scada](https://gitee.com/stuhu/ss-scada) — open-source SCADA configuration
  software and industrial data visualisation platform

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-11-14 | Created the standalone English product introduction (two forms, key capabilities, fit and non-goals, where to try it) | DeepSeek-V4.1-Flash |
| 2026-12-06 | Live console credentials updated to `admin` / `admin` | Tencent Hunyuan Hy |
