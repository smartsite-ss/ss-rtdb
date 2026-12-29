# 库级指标元数据文件格式 v2（`{database}/metrics.json`）

> 版本 v2.0 · 2026-12-19 · `version` = 2 · 文件名 `metrics.json` · 常量见 [`constants.json`](./constants.json) 的 `files` 段
>
> 本文件定义**二级派生元数据**：库级指标清单 `{dataDir}/{database}/metrics.json`，它是
> [`day-metrics-v1.md`](./day-metrics-v1.md) 定义的全部日级清单 `{yyyyMMdd}.metrics` 的聚合结果。
> 它同样属于**派生缓存**而不是事实来源：段文件（`.seg` / `.idx`）才是唯一事实来源。缺失、损坏、
> 纹不匹配或结构非法的库级文件必须忽略并从日级清单（必要时再从段文件）重建，不得因该文件损坏
> 而拒绝查询或写入。本文件不修改 `.seg` / `.idx` / `.wal` 的任何字节布局。

---

## 1. 定位与用途

- 每个数据库目录 `{dataDir}/{database}/` 可以携带一个 `metrics.json` 文本文件，记录：
  1. 已经落盘的每个日级清单的日期与指纹（含今天与活动日，以及仅有 WAL 但已写侧车的日期）；
  2. 这些日级清单指标名的**去重并集**（按 UTF-8 字节序升序）；
  3. 每个指标的展示元数据（见 `metricInfo`，v2 新增）；
  4. 覆盖全部日条目与 `metricInfo` 的**库级指纹**。
- `GET /api/v1/databases/{db}` 的 `metricCount` 直接取本文件的 `metrics` 长度，再加上今天与
  活动日的段文件指标名、以及写缓冲中尚未刷盘的指标名（叠加时去重）；快速路径不必逐日读取日级清单。
- `GET /api/v1/metrics/{db}/metadata`（`query`）读取 `metricInfo`，`PUT /api/v1/metrics/{db}/metadata`
  （`write`）合并调用方提供的 `label` / `unit` / `tags`；`valueType` 始终由引擎从段文件 / 写缓冲探测，
  调用方不可改写。`GET /api/v1/metrics/{db}`、`listMetrics`、`hasMetric` 仍从段文件扫描，不消费本文件。
- 归档与保留策略删除的日目录不存在，其日条目与指标名随重建自然消失。

## 2. 文件路径与命名

```
{dataDir}/{database}/metrics.json
```

| 项 | 规则 |
| ---- | ---- |
| 所在目录 | 数据库目录（与 `retention.json` / `quality.json` 同级） |
| 文件名 | 固定 `metrics.json` |
| 编码 | UTF-8，**无 BOM**，**无结尾换行**，紧凑 JSON（无多余空白） |
| 上限 | **64 MiB（64 × 1024 × 1024 字节）**，超过即按无效处理并重建 |

`metrics.json` 不参与段文件、索引镜像与 WAL 的格式规则。旧实现（不识别该文件）会把未知文件当作
与数据语义无关的文件忽略，因此新增该文件不需要提升 `compat.json` 的 `formatVersion`。

## 3. JSON 结构

```json
{"version":2,"database":"db","days":[{"day":20261205,"fingerprint":"<64 lowercase hex>"}],"metrics":["a","b"],"metricInfo":[{"name":"a","valueType":1,"label":"","unit":"","tags":{}}],"fingerprint":"<64 lowercase hex>"}
```

字段顺序固定为 `version`、`database`、`days`、`metrics`、`metricInfo`、`fingerprint`；`days` 的元素字段顺序固定为
`day`、`fingerprint`；`metricInfo` 的元素字段顺序固定为 `name`、`valueType`、`label`、`unit`、`tags`；字段之间无空白。

| 字段 | 类型 | 含义 |
| ---- | ---- | ---- |
| `version` | 整数 | 库级格式版本，当前固定为 `2`（v1 文件按无效处理并重建） |
| `database` | 字符串 | 所属数据库名，必须与目录名一致 |
| `days` | 数组 | 已落盘的日级清单摘要，按 `day` 数值升序，不得重复 |
| `days[].day` | 整数 | `yyyyMMdd` 数值（如 `20261205`），必须是合法本地日历日 |
| `days[].fingerprint` | 字符串 | 对应日级清单的段指纹：64 个小写十六进制字符 |
| `metrics` | 字符串数组 | 全部指标名的并集，按 **UTF-8 字节序**升序、去重（保留供 `metricCount` 快速路径使用） |
| `metricInfo` | 数组 | 逐指标元数据，与 `metrics` 同集合、同 UTF-8 字节序，不得有多余或缺失条目 |
| `metricInfo[].name` | 字符串 | 指标名，非空，与 `metrics` 逐项对应 |
| `metricInfo[].valueType` | 整数或 `null` | 首次写入锁定的值类型：`1`=f64 / `2`=i64 / `3`=bool / `4`=string；`null` 表示尚未探测（Go 内部为 `0`，写出为 `null`） |
| `metricInfo[].label` | 字符串 | 调用方提供的展示名，默认 `""`；写入点 `name` 字段在首次写入时自动填充空 `label`（首个名称生效，不覆盖已有标签或 PUT 元数据设置的展示名） |
| `metricInfo[].unit` | 字符串 | 调用方提供的单位，默认 `""` |
| `metricInfo[].tags` | 对象 | 扁平 `string → string` 标签映射，键按 UTF-8 字节序升序 |
| `fingerprint` | 字符串 | 库级指纹：64 个小写十六进制字符，算法见 §4 |

约定：

1. **排序**：`metrics` 按 UTF-8 字节序（等价于 Go `sort.Strings`），不是 JavaScript 默认的 UTF-16 码元序；
2. **字符串转义**：与 `day-metrics-v1.md` §3 第 3 条一致（Node `JSON.stringify` 字节布局）；
3. **未知字段**：读取方忽略未知字段；写入方只写上述字段，且顺序固定；`metricInfo` 的 `tags` 键按 UTF-8 字节序排序；
4. **单行**：整个文件是一行紧凑 JSON，结尾也没有换行；
5. **原子写入**：同目录 `<目标>.tmp` → `fsync` → `rename`（`files-v1.md` §10），权限 `0644`；写入失败只告警，
   不使触发它的引擎操作失败；
6. **内容相同不写**：写入前比较目标文件字节，内容一致时直接返回成功，不更新 mtime。

## 4. 库级指纹算法

库级指纹绑定**日条目集合**（日期 + 日指纹）与 **`metricInfo` 的规范 JSON**：

1. 把 `days` 按 `day` 数值升序排列（写入方必须已排好；读取方按给定顺序重算并要求一致）；
2. 初始化 SHA-256；对每个日条目依次追加：

   ```
   decimal(day) (UTF-8) ++ 0x00 ++ dayFingerprint (ASCII 小写十六进制) ++ 0x0A
   ```

3. 追加 `metricInfo` 的规范 JSON（UTF-8）：按 `name` UTF-8 字节序排列，元素字段顺序固定为
   `name`、`valueType`（`null` 或整数）、`label`、`unit`、`tags`，`tags` 键同样按 UTF-8 字节序排序，
   紧凑无空白（等价于 Node `encodeDatabaseMetricInfo` / Go `EncodeDatabaseMetricInfo`）；
4. 取摘要的小写十六进制（64 字符）。

空 `days`、空 `metricInfo`（即 `[]`）的指纹是 SHA-256 over ASCII `[]`：
`4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945`。

## 5. 读取与校验

下列任一情形视为文件无效，必须走 §6 重建：

- 文件不存在、不是普通文件、大小超过 64 MiB、不可读或不是合法 JSON；
- 顶层不是对象，或缺少 `version` / `database` / `days` / `metrics` / `metricInfo` / `fingerprint` 任一字段；
- `version` ≠ `2`（含旧版 v1 文件），或 `database` ≠ 所在数据库目录名；
- `days` 不是数组；元素不是对象；`day` 不是整数或不是合法 `yyyyMMdd` 本地日历日；
  `day` 未按升序排列或有重复；`fingerprint` 不是 64 个小写十六进制字符；
- `metrics` 不是数组，或包含非字符串元素，或未严格按 UTF-8 字节序升序（含重复）；
- `metricInfo` 不是数组；元素不是对象或缺少 `name` / `valueType` / `label` / `unit` / `tags`；
  `name` 为空，或 `valueType` 既非 `null` 也非 `1`..`4`，或 `tags` 含非字符串值；
  `metricInfo` 未按 `name` UTF-8 字节序升序（含重复），或其条目数与名称集合与 `metrics` 不一致；
- `fingerprint` 不是 64 个小写十六进制字符，或按 §4 对 `days` 与 `metricInfo` 重算的结果与文档值不一致。

有效文件返回其 `metrics` 与 `metricInfo`，不再读取日级清单（快速路径，见 §7）。

## 6. 级联更新与重建

### 6.1 级联顺序

日级清单写回、重建、清理或日目录删除时，**必须在同一引擎操作内**更新 `metrics.json`，
顺序为：**先写日级清单，再写库级文件**。覆盖场景：

- 新增日：加入日条目并把该日指标名并入并集；
- 日指纹不变：幂等，不重写库级文件；
- 日指纹变化：更新该日条目，并从**全部有效日级清单**重算并集；
- 日目录删除（保留策略等）：移除日条目并重算并集；
- 整库恢复：恢复完成后立即重建，不等待下一次计数。

级联写失败时只记录告警、清空引擎内存缓存并标记待重建；**不使触发它的操作失败**。
今天与活动日同样写日级清单并进入 `days`；当天清单只在新 key 首次出现或文件缺失时更新，普通写入不改动元数据体。

### 6.2 快速路径与失效

`open()` / `restore()` 在启动恢复期间即预加载元数据：对恢复报告发现的每个数据库，把 WAL 重放条目按
本地目标日分组，仅取稳定指标名合并为当日侧车覆盖层并刷新两级元数据（不写任何值、时间戳或质量位）；
刷新成功即把该库标记为已验证。预加载失败只告警并保持未验证状态，交给后续 `metricCount` 重试。

`metricCount` 的快速路径要求同时满足：

1. `metrics.json` 通过 §5 校验；
2. 文件的 `days` 日期集合等于现存、可持久化日目录集合（含今天与活动日，以及仅有 WAL 但已写侧车的日期）；
3. 该库已被验证（`open()` 预加载、首次计数或任一次失效后都会走一次深度刷新），且写入器的指标 key
   generation 未变化（新 key 首次出现时触发一次刷新，把该 key 写入当天侧车与库级清单）。

否则执行一次深度刷新：逐日 `loadDayMetrics`（有效日级清单直接复用，缺失/失效的从段文件重建并写回），
先落盘日级清单，再按 §6.1 写 `metrics.json`。非今天写入（可能改变历史日段集合）会使快速路径失效。

### 6.3 手动不一致与范围重建

手动增删日目录、手动改写或删除日级 `.metrics`，绕过级联更新造成库级文件与磁盘不一致属于**显式场景**：
修复手段是按时间段重建（无需迁移、无需停服修改磁盘内容）：

| 运行时 | 接口 |
| ---- | ---- |
| Node | `await rtdb.rebuildMetricMetadata(database, { startDay?, endDay? })` → `{ database, startDay, endDay, rebuiltDays: number[], metricCount }` |
| Go | `Engine.RebuildMetricMetadata(ctx, database, MetricMetadataRebuildOptions{StartDay, EndDay}) (MetricMetadataRebuildResult, error)`，字段与 Node 对齐 |
| CLI（离线，两运行时同名） | `rtdbctl metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>] [--json]` |

规则：

- `startDay` / `endDay` 为含两端的 `yyyyMMdd` 数值，省略一端表示无界；非法日期或 `startDay > endDay`
  返回 `E_INVALID_RANGE`（CLI 用法错误退出码 `2`）；
- 范围内所有现存日**强制忽略旧日级清单**，从段文件重建并写回；今天与活动日也强制重建并落盘，并计入
  `rebuiltDays` 与返回的 `metricCount`；
- 范围外复用有效日级清单；缺失或无效时兜底重建并计入 `rebuiltDays`；
- 最后原子写 `metrics.json`，并清空引擎内存缓存；重复执行结果幂等、文件字节不变。

## 7. 参考实现位置

| 运行时 | 位置 |
| ---- | ---- |
| Node | `rtdb-node/packages/core/src/database-metrics.ts`、`day-metrics.ts`、`engine.ts`（`metricCount` / `rebuildMetricMetadata`）、`packages/cli/src/{commands,local}.ts` |
| Go | `rtdb-go/rtdbcore/store/dbmetrics.go`、`rtdbcore/daymetrics.go`（`MetricCount` / `RebuildMetricMetadata`）、`internal/cli/{commands,local}.go` |
| 指标元数据 API | Node `rtdb-node/packages/core/src/engine.ts`（`listMetricMetadata` / `updateMetricMetadata`）、`packages/server/src/server.ts`（`GET` / `PUT /api/v1/metrics/{db}/metadata`）；Go `rtdb-go/rtdbcore/daymetrics.go`、`rtdbserver/server/{handlers,server}.go` |
| 黄金样本 | `spec/fixtures/files/database-metrics.json`（Node 写 → Go 读）、`rtdb-go/rtdbcore/store/testdata/go-written-database-metrics.json`（Go 写 → `npm run check:go-fixtures` 由 Node 读） |
| 跨运行时用例 | `conformance/format/cases.json` 的 `FMT-DBMETRICS-01` |

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-19 | 首版：定义库级指标清单 `{database}/metrics.json` 的定位、路径与命名、紧凑 JSON 布局与字段顺序、库级指纹（日号 + 日指纹 SHA-256）、校验规则、日级→库级级联更新顺序与失败降级、`metricCount` 快速路径、手动不一致时的范围重建 API / CLI（Node / Go 对齐）与双端黄金样本 | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-19 | §6 改为当天与活跃日也进入 `days` 与并集；新 key 首次出现时随当天侧车级联写回库级清单，普通写入不改动元数据体；快速路径增加 generation 判定 | Tencent Hunyuan Hy |
| v1.2 | 2026-12-19 | §6.2 改为 `open()` / `restore()` 启动时严格预加载两级元数据（WAL 重放稳定指标名按目标日合并为覆盖层，含仅有 WAL 的日期；失败降级为告警并交由 `metricCount` 重试）；§1 `days` 范围描述同步；快速路径第 2 条改用可持久化日目录集合 | DeepSeek-V4.1-Flash |
| v2.0 | 2026-12-19 | `version` 从 `1` 升为 `2`：新增 `metricInfo` 数组（`name` / `valueType` / `label` / `unit` / `tags`，逐指标展示元数据）；库级指纹纳入 `metricInfo` 规范 JSON；读取方拒绝 v1 文件并重建。新增 `GET` / `PUT /api/v1/metrics/{db}/metadata` 端点用于读取与合并展示元数据（`valueType` 仍由引擎探测、不可写）；Node / Go 双端字节对齐 | Tencent Hunyuan Hy |
| v2.1 | 2026-12-29 | 文件格式字节不变；写入点可选 `name` 字段（如 `deviceName.tagName`）在首次写入时自动填充空的 `metricInfo[].label`（首个名称生效、不覆盖既有标签或 PUT 元数据）；Node / Go 双端与三端 SDK 同步 | Tencent Hunyuan Hy |
