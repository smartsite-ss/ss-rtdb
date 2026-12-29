# ss-rtdb 跨运行时一致性用例（`conformance/`）

> 版本 v1.3 · 2026-12-29 · 状态：骨架 + 格式用例 + 双端运行器已交付

本目录承载**跨运行时一致性用例**（接口矩阵 SDKG-06）：同一个用例由 `rtdb-node`（参考实现）与
`rtdb-go`（对等实现）各自执行，两半都必须对同一份夹具得到相同结论。夹具本体在
[`spec/fixtures/`](../spec/fixtures/README.md)，本目录只登记「用例 → 夹具 → 验证方式」的映射，
不复制夹具数据。

## 1. 目录结构

```
conformance/
├── README.md            # 本文件
├── run.mjs              # 双端运行器：依次跑 Node 半边与 Go 半边，汇总退出码
└── format/
    └── cases.json       # 格式类用例目录（id / contract / kind / fixture / runtimes）
```

后续扩展：`http/`（状态码与响应体对账）、`config/`（默认值回显对账）、`cli/`（`--json` 载荷对账）
沿用同一结构：每目录一个 `cases.json`，两端各自的 runner 按 `kind` 分派。

## 2. 用例分派（kind）

| kind | 两端必须做到 | 夹具字段 |
| ---- | ------------ | -------- |
| `segment-decode` | 把 `fileHex`/`indexHex`（为空时不写 `.idx`，格式 v2）落成数据根后读出，逐点对齐 `expectedPoints`（时间戳 / 值 / quality） | `segment/basic.json`（v1）、`segment/v2.json`（v2） |
| `wal-decode` | 解析 `fileHex` 的 JSON Lines，逐条对齐 `expectedEntries`，行数与 `discardedTailBytes` 一致 | `wal/basic.json` |
| `users-json` | 解析 `document.users`，用 `passwordHash`（`scrypt$N$r$p$salt$hash`）验证 `password` 字段 | `files/users.json` |
| `tokens-json` | 解析 `document.tokens`，断言 `tokenHash` == `sha256(plaintextToken)` 小写十六进制 | `files/tokens.json` |
| `lock-json` | 解析 `document`，断言 `processId`/`acquiredAt` 形状（活主 → `E_DB_LOCKED`，死主可接管） | `files/lock.json` |
| `day-metrics-decode` | 把 `segments[]` 落盘并设置 `mtimeMs`，校验侧车指纹、指标集合与 UTF-8 字节序，重建结果与 `fileHex` 逐字节一致 | `files/day-metrics.json` |
| `database-metrics-decode` | 把两日的 `segments[]` + 日级侧车落盘，校验 `metrics.json` 的日期/指纹/并集与 UTF-8 字节序，分别从日级侧车和段文件重建并逐字节比对 | `files/database-metrics.json` |

## 3. 运行方式

```bash
node conformance/run.mjs                                   # 两端都跑（推荐）
cd rtdb-node && node --test __tests__/conformance.format.test.ts   # 仅 Node 半边
cd rtdb-go && go test ./conformance/                        # 仅 Go 半边
```

`run.mjs` 以 `cases.json` 的 runner 命令为准逐条执行；任一半边失败即整体非零退出。

## 4. 约定

- 用例 `id` 与接口矩阵编号对齐（FMT-…），只增不改；废弃的用例整条移除并记入修订。
- 两端 runner 都**跳过缺失的夹具会视为失败**（夹具在 `spec/` 入库，缺失即仓库损坏）。
- 新增用例时同步更新 `cases.json`、两端 runner 的 kind 分派与本 README，并在修订记录追加一行。

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-05 | 首版：目录结构、5 个格式类用例（段解码 / WAL 解码 / 用户哈希 / 令牌哈希 / 锁文档）、kind 分派表与双端运行器（`run.mjs` + `rtdb-node/__tests__/conformance.format.test.ts` + `rtdb-go/conformance/conformance_test.go`） | GLM-5.3-Flash |
| v1.1 | 2026-12-19 | 新增 `FMT-DAYMETRICS-01`（`day-metrics-decode`，夹具 `spec/fixtures/files/day-metrics.json`）与 kind 分派表行 | DeepSeek-V4.1-Flash |
| v1.2 | 2026-12-19 | 新增 `FMT-DBMETRICS-01`（`database-metrics-decode`，夹具 `spec/fixtures/files/database-metrics.json`），kind 分派表新增库级元数据行 | DeepSeek-V4.1-Flash |
| v1.3 | 2026-12-29 | 新增 `FMT-SEG-02`（`segment-decode`，夹具 `spec/fixtures/segment/v2.json`，格式 v2 无 `.idx`）；`segment-decode` kind 两端仅在 `indexHex` 非空时写出 `.idx` | DeepSeek-V4.1-Flash |
