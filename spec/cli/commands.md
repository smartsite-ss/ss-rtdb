# `rtdbctl` 命令契约（`cliVersion` = 1）

> 版本 v1.7 · 2026-12-28 · 适用实现：`rtdb-node`（参考实现 v0.1.0）、`rtdb-go`（对等实现）
>
> 本文件定义 `rtdbctl` 的**外部可观察行为**：语法、参数、传输方式、退出码、`--json` 载荷结构。
> 两个实现必须逐项一致；文本排版的空格与列宽不属于契约，`--json` 的键名与类型属于契约。

---

## 1. 调用形式

```
rtdbctl <command> [arguments] [options]
```

| 全局选项 | 取值 | 说明 |
| -------- | ---- | ---- |
| `--config <path>` | 文件路径 | 配置文件；等价于环境变量 `RTDB_CONFIG`。**取代**工作目录下的 `conf/rtdb-server.json`，不叠加 |
| `--data-dir <path>` | 目录 | 离线命令使用的数据根；等价于 `RTDB_DATA_DIR` |
| `--url <baseUrl>` | URL | 远程命令的服务地址；等价于 `RTDB_URL`；默认 `http://127.0.0.1:<config.port>` |
| `--token <token>` | 字符串 | 访问令牌；等价于 `RTDB_TOKEN`；默认取配置里的 `auth.token`（`basic` 模式下为空） |
| `--timeout <ms>` | 正整数 | 单个远程请求的超时；缺省用客户端默认值 |
| `--json` | 开关 | 输出机器可读 JSON（2 空格缩进）而不是文本报表 |
| `-h`, `--help` | 开关 | 打印用法并退出 `0`；无子命令时同样打印用法 |
| `-v`, `--version` | 开关 | 打印 `rtdbctl <version>` 并退出 `0` |

参数解析规则：第一个非选项词是子命令，其后非选项词按位置顺序进入 `positionals`；`--key value` 与 `--key=value`
等价；布尔开关只认 `--key` 形式（`--key=true` 视为字符串，按缺失处理）。

## 2. 配置与凭据解析顺序（低 → 高）

1. 内置默认值（见 [`../config/rtdb-server.schema.json`](../config/rtdb-server.schema.json)）。
2. 配置文件：`--config` > `RTDB_CONFIG` > 工作目录 `conf/rtdb-server.json`（存在时）。
3. 环境变量：`RTDB_DATA_DIR`、`RTDB_URL`、`RTDB_TOKEN`，以及配置 schema 中列出的其余环境变量。
4. 显式命令行参数：`--data-dir`、`--url`、`--token`、`--timeout`。

`serve` 与离线命令共用同一份配置加载逻辑，因此两者对 `dataDir` 的理解永远一致。

## 3. 退出码

| 退出码 | 含义 |
| ------ | ---- |
| `0` | 成功（含「没有数据」这类正常空结果） |
| `1` | 运行期失败：配置错误、传输失败、引擎错误、锁冲突 |
| `2` | 用法错误：未知子命令、缺少位置参数、参数格式非法 |

`serve` 在前台运行，收到 `SIGINT` / `SIGTERM` 后优雅停止并退出 `0`。

## 4. 命令表

| 命令 | 语法 | 传输 | 所需 scope | 离线 |
| ---- | ---- | ---- | ---------- | ---- |
| `serve` | `serve [--config <path>]` | 进程内启动 `rtdb-server` | — | 否 |
| `status` | `status [--json]` | `GET /api/v1/status` | 无（公开） | 否 |
| `metrics` | `metrics <db> [--prefix <text>]` | `GET /api/v1/metrics/{db}`，前缀在客户端过滤 | query | 否 |
| `backup` | `backup <db> <dir> [--from <yyyyMMdd>] [--to <yyyyMMdd>]` | `POST /api/v1/backup/{db}` | write | 否 |
| `restore` | `restore <db> <dir>` | 直接读写数据根 | — | **是** |
| `restore`（单日） | `restore <db> --archive <yyyyMMdd>` | 直接读写数据根 | — | **是** |
| `archive` | `archive <db> [<yyyyMMdd>]` | 直接读写数据根；无日期时仅列出已有归档 | — | **是** |
| `retention`（读） | `retention <db>` | 直接读 `retention.json` | — | **是** |
| `retention`（写） | `retention <db> <days>` | `PUT /api/v1/retention/{db}` | write | 否 |
| `size` | `size <db> [--by-day]` | 直接统计数据根 | — | **是** |
| `diagnose` | `diagnose [<db>]` | 直接只读扫描数据根（`.seg`/`.idx`，不加锁） | — | **是**（只读，可在线） |
| `alias`（读） | `alias <db>` | 直接读库目录 `aliases.json` | — | **是**（只读，可在线） |
| `alias`（写） | `alias <db> <old> <new>` / `alias <db> --remove <old>` | 直接读写库目录 `aliases.json`（持数据根锁） | — | **是**（须停服） |
| `compact` | `compact <db> [<yyyyMMdd>] [--expire]` | 直接读写数据根；按前缀保留规则重写段 | — | **是**（须停服，干跑也持锁） |
| `reblock` | `reblock <db> [<yyyyMMdd>] [--apply] [--target-points <n>] [--format-version <1\|2>]` | 直接读写数据根；读出日数据按目标块大小重新切块/编码并替换段 | — | **是**（须停服，干跑也持锁） |
| `repair` | `repair <db> [<yyyyMMdd>] [--recover-wal]` | 直接读写数据根 | — | **是** |
| `metadata rebuild` | `metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>]` | 直接读写数据根；重建日级 `.metrics` 与库级 `metrics.json` | — | **是** |
| `user add` | `user add <name> --password <pw> [--role <role>] [--disabled]` | `POST /api/v1/admin/users` | admin | 否 |
| `user list` | `user list [--json]` | `GET /api/v1/admin/users` | admin | 否 |
| `user remove` | `user remove <name>` | `DELETE /api/v1/admin/users/{name}` | admin | 否 |
| `user passwd` | `user passwd <name> --password <pw>` | `PUT /api/v1/admin/users/{name}` | admin | 否 |
| `token issue` | `token issue <user> [--role <role>] [--label <text>] [--ttl <ms>]` | `POST /api/v1/admin/tokens` | admin | 否 |
| `token list` | `token list [--json]` | `GET /api/v1/admin/tokens` | admin | 否 |
| `token revoke` | `token revoke <tokenId>` | `DELETE /api/v1/admin/tokens/{tokenId}` | admin | 否 |

`--role` 取值 `admin` / `write` / `readonly`；`user add` 缺省 `write`，`token issue` 缺省沿用用户角色。

`--recover-wal` 是 `repair` 的**布尔开关**（离线，不带值）：缺省时 `repair` 只截断 WAL 尾部半行，遇到中间
坏行按启动恢复规则返回 `E_CORRUPT_SEGMENT`（退出码 `1`）；加 `--recover-wal` 时改为逐行回收坏行内嵌的完整
合法记录并原子重写文件，同时通过报告字段 `recoveredWalEntries` 与 `discardedCorruptWalBytes` 暴露回收量
（语义见 [`../format/walfile-v1.md`](../format/walfile-v1.md) §4.1）。

### 4.1 离线命令的锁约束

`size`、`repair`、`restore`、`archive`、`metadata rebuild`、`retention <db>`（不带天数）、`alias`（写）、`compact`、`reblock` 直接打开数据根，必须**在服务停止后**执行：
数据根被运行中的实例持有时，返回 `E_DB_LOCKED`（退出码 `1`）。这类命令不得绕过锁写入（`compact` / `reblock` 的干跑同样获取数据根锁）。
`diagnose` 与 `alias <db>`（只读列表）是**只读**命令：只读取 `.seg`/`.idx` 或 `aliases.json`、不打开引擎也不获取数据根锁，因此可在服务运行时执行；
`diagnose` 无法解析的段文件计入 `corruptSegments` 并跳过。

`alias` 的写形式校验名称（1..512 字节、非空、源与目标不同）并拒绝形成环的映射（`E_INVALID_POINT`，退出码 `1`）；数据库目录不存在返回 `E_DB_NOT_FOUND`（退出码 `1`）。
`compact` 缺省为干跑（只统计不改文件），加 `--expire` 才删除/重写；WAL 非空的日计入 `skippedDays` 并保持原样；`retention.json` 的 `prefixes` 前缀规则按最长匹配生效（见 `../format/files-v1.md` §4.1 与 §8.4）。
`reblock` 缺省为干跑（在库目录下的临时目录完成编码并精确统计输出字节，不改任何数据根文件），加 `--apply` 才替换段；目标块大小 `--target-points` 缺省取 `write.blockTargetPoints`（钳制 4096..65536），`--format-version` 缺省保留该日源段版本（多版本取较高者）；WAL 非空或含保留的回填侧车 `yyyyMMdd.bfill.seg` 的日计入 `skippedDays`。重封块省略 16 B 接收时间窗并清除块回填标志（按时间戳重新排序），旧段先改名为 `.reblock-old` 备份、新段换入失败时回滚，成功后刷新派生指标元数据。

### 4.2 日期与路径

- 日期一律 `yyyyMMdd`（本地时区），`backup --from/--to` 与 `metadata rebuild --from/--to` 含两端，`compact` 的可选日期为单个 `yyyyMMdd`；非法日期、
  `metadata rebuild` 的 `startDay > endDay` 都是用法错误（退出码 `2`）。
- 备份落地目录固定为 `{dir}/{db}`；`restore` 从同一形状读取。
- 归档目录固定为 `{dataDir}/archive/{db}/yyyyMMdd.tar.gz`。

## 5. `--json` 载荷

所有 JSON 都是单个对象（不是数组），`--json` 时不再打印文本标题或表格。

| 命令 | 顶层结构 |
| ---- | -------- |
| `status` | 与 `GET /api/v1/status` 响应体逐字段相同（见 [`../http/status.schema.json`](../http/status.schema.json)） |
| `metrics` | `{"database": string, "metrics": [{"metricName","firstTs","lastTs","valueType"}]}` |
| `backup` | `{"database","targetDirectory","files","totalBytes","partial","range","days"}`，`range` 为 `null` 或 `{"startDay","endDay","dayCount","startTimestamp","endTimestamp"}`，`days` 为 `null` 或 `number[]` |
| `restore` | `{"database","sourceDirectory","targetDirectory","fileCount","totalBytes","mode","days"?}`，`mode` 为 `replace` / `merge` |
| `restore --archive` | `{"database","dayLabel","sourceArchiveFilePath","targetDayDirectory","fileCount","totalBytes"}` |
| `archive`（列出） | `{"database","archiveDirectory","archives":[{"dateNumber","dayLabel","archiveFilePath","totalBytes"}]}` |
| `archive <day>` | `{"database","dayLabel","archiveFilePath","entryCount","totalBytes"}` |
| `retention`（读） | `{"database","retentionDays"}`，`null` 表示未设置（沿用全局默认） |
| `retention`（写） | `{"database","retentionDays","ok":true}` |
| `diagnose` | `{"dataDir","databases":[{"database","days":[{"day","segmentFiles", …totals字段…}],"totals"}],"totals"}`；`day` 为 `yyyyMMdd` 数值，`segmentFiles` 为段文件名数组；`totals` 含 `segments`/`sealedSegments`/`unsealedSegments`/`corruptSegments`/`blocks`/`points`/`avgPointsPerBlock`/`segmentBytes`/`blockBytes`/`blockHeaderBytes`/`indexRegionBytes`/`indexMirrorBytes`/`trailingBytes`/`blockHeaderRatio`/`indexRegionRatio`/`indexMirrorRatio`/`qualityBlocks`/`receivedTimeBlocks`/`backfillBlocks` 与映射 `timestampCodecs`/`valueCodecs`/`valueTypes`（键为 codec 或 valueType 名称，值为块数） |
| `size` | 不带 `--by-day`：`{"database","directory","fileCount","totalBytes","retentionDays"}`；带 `--by-day` 时追加 `"breakdown":{"segmentBytes","indexBytes","walBytes","otherBytes"}` 与 `"days":[{"dateNumber","dayLabel","fileCount","totalBytes","files":[{"name","bytes"}]}]`（`files` 中的 `name` 为相对日目录的路径，按名称排序） |
| `repair` | `{"database","dateNumber","segmentCount","truncatedSegmentCount","truncatedBytes","rebuiltIndexCount","rebuiltSegmentIndexes","replayedEntryCount","discardedWalTailBytes","recoveredWalEntries","discardedCorruptWalBytes"}`，`dateNumber` 为 `null` 表示整库；`recoveredWalEntries` / `discardedCorruptWalBytes` 仅在 `--recover-wal` 时可能非零，缺省 `0` |
| `metadata rebuild` | `{"database","startDay","endDay","rebuiltDays","metricCount"}`，`startDay` / `endDay` 为 `null` 或 `yyyyMMdd` 数值，`rebuiltDays` 为升序数值数组 |
| `alias`（读） | `{"database","aliases":{...}}`，`aliases` 为按 UTF-8 字节序键排序的旧名→目标名映射（无别名时为 `{}`） |
| `alias`（写） | `{"database","old","new","aliases":{...}}`（设置）或 `{"database","old","removed":bool,"aliases":{...}}`（`--remove`，删除不存在的映射时 `removed` 为 `false`） |
| `compact` | `{"database","expire","dryRun","dateNumber","scannedDays","rewrittenSegments","deletedSegments","droppedBlocks","droppedPoints","deletedDays","skippedDays","freedBytes"}`；`dateNumber` 为 `null` 或 `yyyyMMdd` 数值，`deletedDays` / `skippedDays` 为升序数值数组，`droppedBlocks` / `droppedPoints` 为整数 |
| `reblock` | `{"database","dryRun","dateNumber","targetPoints","scannedDays","rewrittenDays","skippedDays","scannedSegments","scannedBlocks","scannedPoints","writtenSegments","writtenBlocks","beforeBytes","afterBytes","savedBytes"}`；`dateNumber` 为 `null` 或 `yyyyMMdd` 数值，`rewrittenDays` / `skippedDays` 为升序数值数组；`beforeBytes` / `afterBytes` / `savedBytes` 为 `.seg` + `.idx` 字节数及差值 |
| `user add` / `user passwd` | `{"username","role","enabled","createdAt","updatedAt"}`（不含口令或哈希） |
| `user list` | `{"users":[ …同上… ]}` |
| `user remove` | `{"user","ok":true}` |
| `token issue` | `{"token","tokenRecord":{"tokenId","user","role","label","createdAt","expiresAt","revokedAt"}}`；**`token` 明文只出现这一次** |
| `token list` | `{"tokens":[ …tokenRecord… ]}` |
| `token revoke` | `{"tokenId","ok":true}` |

数值约定：时间戳为毫秒 epoch；字节数为整数；比率与百分比为 number；大小/时间在文本模式下才做单位换算。

## 6. 文本输出约定（不属契约的排版部分）

- 每条记录一行 `key: value`，表格先表头后数据行，最后一行是计数汇总（`N metric(s)` 等）。
- 时间戳渲染为本地时间 `yyyy-MM-dd HH:mm:ss`（毫秒非零时补 `.SSS`）；字节用 `B / KiB / MiB / GiB`；大数字加千分位。
- 空结果打印 `no metrics under database …` / `no users` / `no archives` 等提示，退出码仍为 `0`。

## 7. 错误输出

失败信息写 `stderr`，`stdout` 不输出半截报表：

| 来源 | 格式 |
| ---- | ---- |
| 客户端（HTTP） | `[<E_CODE>] HTTP <status> <message>`，有 `details` 时追加一行 `details: <json>` |
| 引擎（本地） | `[<E_CODE>] <message>`，有 `details` 时追加一行 `details: <json>` |
| 用法错误 | `<message>` + `Run "rtdbctl --help" for usage.` |

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-05 | 首版：11 个子命令的语法、全局选项、配置/凭据解析顺序、退出码（0/1/2）、传输方式与所需 scope、离线命令的锁约束、`--json` 顶层结构（含 `status` 与 HTTP 响应同构）、文本输出与错误渲染约定 | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-05 | 修正 `user passwd` 的传输方法笔误：`PATCH` → `PUT`（与 `spec/http/openapi.yaml` 及 Node/Go 两端服务端、SDK 实现一致） | GLM-5.3-Flash |
| v1.2 | 2026-12-19 | 新增离线子命令 `metadata rebuild <db> [--from/--to]`：命令表、离线锁约束、日期取值规则与 `--json` 载荷（`database/startDay/endDay/rebuiltDays/metricCount`）登记 | DeepSeek-V4.1-Flash |
| v1.3 | 2026-12-24 | `repair` 新增布尔开关 `--recover-wal`（显式离线回收坏行内嵌的完整 WAL 记录并原子重写，缺省保持严格），`--json` 载荷追加 `recoveredWalEntries` 与 `discardedCorruptWalBytes` 两个字段 | DeepSeek-V4.1-Flash |
| v1.4 | 2026-12-28 | 新增只读离线子命令 `diagnose [<db>] [--json]`：命令表、无锁语义与 `--json` 载荷（`dataDir`、`databases[].days[]`、`totals` 的段/块/点数/字节/占比/codec 与标志分布，Node/Go 字段一致） | DeepSeek-V4.1-Flash |
| v1.5 | 2026-12-28 | §5 补齐 `diagnose --json` 顶层结构与 `totals` 各字段（段/块/点数/字节/占比/标志块数/codec 与 valueType 映射），与 Node/Go 实现逐字段对齐 | DeepSeek-V4.1-Flash |
| v1.6 | 2026-12-28 | 新增离线命令 `alias <db> [<old> <new>] [--remove <old>]`：命令表、锁约束、名称/环校验、`--json` 载荷（`database` / `old` / `new` / `removed` / `aliases`），与两侧实现一致 | DeepSeek-V4.1-Flash |
| v1.7 | 2026-12-28 | 新增离线命令 `compact <db> [<yyyyMMdd>] [--expire]`：命令表、锁约束（干跑也持锁）、WAL 非空日跳过与前缀保留规则、`--json` 载荷（`database` / `expire` / `dryRun` / `dateNumber` / `scannedDays` / `rewrittenSegments` / `deletedSegments` / `droppedBlocks` / `droppedPoints` / `deletedDays` / `skippedDays` / `freedBytes`） | DeepSeek-V4.1-Flash |
| v1.8 | 2026-12-29 | 新增离线命令 `reblock <db> [<yyyyMMdd>] [--apply] [--target-points <n>] [--format-version <1|2>]`：命令表、锁约束（干跑也持锁）、WAL 非空/回填侧车日跳过、重封块语义（省略接收窗、清除回填标志、备份回滚与元数据刷新）、`--json` 载荷（Node/Go 字段一致） | DeepSeek-V4.1-Flash |
