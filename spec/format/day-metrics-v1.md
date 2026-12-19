# 日指标清单文件格式 v1（`{yyyyMMdd}.metrics`）

> 版本 v1.1 · 2026-12-19 · `version` = 1 · 扩展名 `.metrics` · 常量见 [`constants.json`](./constants.json) 的 `files` 段
>
> 本文件定义**日级指标清单**（day metric inventory）的落盘路径、JSON 结构、段指纹算法、版本策略与
> 重建规则。它是**派生缓存**而不是事实来源：段文件（`.seg` / `.idx`）才是唯一事实来源，清单文件可随时
> 删除或由实现重建。本文件不修改 [`segment-v1.md`](./segment-v1.md) 与 [`walfile-v1.md`](./walfile-v1.md)
> 的任何字节。

---

## 1. 定位与用途

- 每个日目录 `{dataDir}/{database}/{yyyyMMdd}/` 可以携带一个 `{yyyyMMdd}.metrics` 文本文件，记录该日目录
  内所有段文件出现过的**去重指标名（metric name）集合**。
- 库级「标签个数」（`metricCount`，见 `spec/api/api-docs.json` 的 `GET /api/v1/databases/{db}`）等于
  全部现存日目录清单的并集，再加上尚未刷盘、仍驻留在写缓冲中的指标名；归档（archived）与保留策略
  删除的日目录已经不存在，因此自然被排除。
- 清单只缓存「某日有哪些指标名」，**不缓存点数、时间范围、值类型或块索引**；查询与统计仍读取段文件。
- 读取方遇到缺失、不可读、损坏、版本不符、日期不符或指纹不符的清单时必须**忽略并从段文件重建**
  （见 §5），不得因清单损坏而拒绝读取段数据。

## 2. 文件路径与命名

```
{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}.metrics
```

| 项 | 规则 |
| ---- | ---- |
| 所在目录 | 与 `files-v1.md` §1 的日目录相同（服务端本地时区，`^[0-9]{8}$`） |
| 文件名 | `{yyyyMMdd}.metrics`，日期必须等于所在日目录名 |
| 扩展名 | `.metrics`（`files-v1.md` §2 命名表的「日指标清单」行） |
| 编码 | UTF-8，**无 BOM**，**无结尾换行**，紧凑 JSON（无多余空白） |

`.metrics` **不参与**段文件、索引镜像与 WAL 的任何格式规则；`.seg` / `.idx` / `.wal` 的读取器必须忽略
它。旧实现（不识别 `.metrics` 的版本）会把未知文件当作与数据语义无关的文件忽略，因此新增该文件不需要
提升 `compat.json` 的 `formatVersion`。

## 3. JSON 结构

```json
{"version":1,"day":20261205,"fingerprint":"<64 lowercase hex>","metrics":["a","b"]}
```

字段顺序固定为 `version`、`day`、`fingerprint`、`metrics`，字段之间无空白：

| 字段 | 类型 | 含义 |
| ---- | ---- | ---- |
| `version` | 整数 | 清单格式版本，当前固定为 `1` |
| `day` | 整数 | `yyyyMMdd` 数值（如 `20261205`），必须等于所在日目录；不得写成字符串 |
| `fingerprint` | 字符串 | 段文件指纹：64 个小写十六进制字符（SHA-256），算法见 §4 |
| `metrics` | 字符串数组 | 该日段文件内出现过的去重指标名，按 **UTF-8 字节序**升序排列 |

约定：

1. **排序**：`metrics` 按指标名字符串的 **UTF-8 字节序**升序（等价于 Go 的 `sort.Strings` / 字节比较）。
   注意 JavaScript 默认字符串比较是 UTF-16 码元序，与 UTF-8 字节序在补充平面字符（如 emoji）与
   `U+E000..U+FFFF` 之间会得出不同顺序；参考实现使用 `Buffer.compare` 或显式字节比较。
2. **去重**：同一指标名在该日出现多次（多个块、多个段）只保留一项。
3. **字符串转义**：按 JSON 规范输出，字节布局与 Node `JSON.stringify` 一致——短转义 `\"`、`\\`、`\b`、
   `\f`、`\n`、`\r`、`\t`；其余 `U+0000..U+001F` 控制字符写为小写 `\u00xx`；非 ASCII 字符直接输出
   UTF-8 原始字节（不转成 `\uXXXX`）；`/`、`<`、`>`、`&` 不转义。
4. **空清单**：没有段文件的日目录不写清单文件（见 §5.3）；段文件存在但无法恢复任何指标名时同样不写。
5. **未知字段**：读取方按 `spec/README.md` §3 的兼容规则忽略未知字段；写入方只写上述四个字段。
6. **单行**：整个文件是一行 JSON，不包含换行（结尾也没有换行）。

示例（指标名按 UTF-8 字节序排列，含转义）：

```json
{"version":1,"day":20261205,"fingerprint":"9f2c…","metrics":["a<b&c","alpha","quote\"back\\slash","中文.指标"]}
```

## 4. 段指纹算法

`fingerprint` 把该日清单所覆盖的**段文件集合**（文件名、字节大小、修改时间）绑定到清单内容；任一段文件
增删、改名、大小变化或 mtime 变化都会使指纹失配并触发重建。

### 4.1 参与指纹的文件范围

- 主段：`{yyyyMMdd}-{NNN}.seg`（`NNN` 为 `001..999`，文件名日期必须等于日目录日期）。
- 预留回填段：`{yyyyMMdd}.bfill.seg`（v1 写入方当前不产生，仅为前向兼容纳入范围）。
- 排除：`.idx` 镜像、`.wal`、`.metrics`、`.tmp` 以及任何其它文件。
- **mtime 与大小以清单生成时读取到的值截断/取整为毫秒整数**（`mtimeMs` = 文件修改时间的毫秒 epoch，
  向下取整为整数）。

### 4.2 计算步骤

1. 把范围内文件按**文件名的 UTF-8 字节序**升序排序；
2. 初始化 SHA-256；对每个文件依次追加：

   ```
   name (UTF-8 字节) ++ 0x00 ++ decimal(size) ++ 0x00 ++ decimal(mtimeMs) ++ 0x0A
   ```

   其中 `size` 为文件字节数（十进制 ASCII），`mtimeMs` 为毫秒 epoch 整数（十进制 ASCII，可为负数但
   v1 正常文件为非负）；
3. 取 SHA-256 摘要的小写十六进制（64 字符）。

空集合（没有任何段文件）的指纹是 SHA-256 空输入：`e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`；
此时不写清单文件。

## 5. 读取、校验与重建

### 5.1 读取与校验

读取方先按 §4 计算当前日目录的指纹，再读取清单文件：

- 文件不存在、不是普通文件、大小超过 **64 MiB（64 × 1024 × 1024 字节）**、不可读或不是合法 JSON → 无效；
- 顶层不是对象，或缺少 `version` / `day` / `fingerprint` / `metrics` 任一字段 → 无效；
- `version` ≠ `1`、`day` ≠ 日目录日期、`fingerprint` ≠ 当前指纹 → 无效；
- `metrics` 不是数组，或包含非字符串元素 → 无效。

有效清单直接返回其 `metrics` 数组（不再重算指标名）；**无效清单一律忽略并重建**。

### 5.2 从段文件重建指标名

重建只收集指标名，**不探测值类型、不解码块载荷、不物化块索引条目**：

1. **封口段**（存在同名 `.idx` 且其长度与 Footer 布局一致、Footer CRC 校验通过）：优先解析 `.idx`
   镜像中的指标名（只校验索引区长度结构，按索引顺序取每个条目的指标名）。
2. **未封口段**，或 `.idx` 缺失/长度不一致/Footer 校验失败/索引区解析失败：使用**容错块头扫描**——
   从偏移 `32`（Header 之后）开始，逐块解析块头前缀并取其指标名，按 `TotalLength` 前进；遇到非法块头、
   越过块区末尾或（未封口扫描时）遇到 Footer 即停止。已成功解析的块名全部保留。
3. 同一日多个段的结果取并集并去重，按 §3 的 UTF-8 字节序排序。
4. 损坏的段（Header 非法、大小不足、无法打开）对该日贡献空集合，不导致整个读取失败；但读取日目录本身
   失败（非 `ENOENT` 的 I/O 错误）按 I/O 错误返回。
5. 截断的未封口段：扫描只保留截断点之前完整且合法的块头；若截断导致无法恢复任何指标名，该日清单为
   空数组且不写清单文件。

### 5.3 写回策略与原子性

- 仅当结果是**重建得到**且 `metrics` 非空、并且调用方允许持久化时写回清单文件；
- 调用方允许持久化的条件（库级 `metricCount` 路径）：该日**不是今天**（服务端本地时区的当前日号），
  且该日**不是持有当前未封口活动段的日目录**。今天与活动日的清单不落盘，避免写放大；其指标名仍参与
  库级并集计算；
- 写回使用 `files-v1.md` §9 的原子写入约定（同目录 `<目标>.tmp` → `fsync` → `rename`），权限 `0644`；
  写入失败只记录警告并返回已计算的结果，不使读取失败；
- 日目录没有任何段文件时：不创建清单文件；若允许持久化，顺带删除残留的 `{yyyyMMdd}.metrics`（清理失败
  忽略）；
- 清单文件不进入备份/归档的特殊处理：它随日目录整体复制或删除，也是可重建的；删除后下一次读取会自动
  重建。

## 6. 库级去重计数（`metricCount`）口径

- 输入：库内全部现存日目录（`^[0-9]{8}$`）的清单并集 + 写缓冲中尚未刷盘的指标名；
- 归档与保留策略已删除的日目录不存在，故不计入；
- 空库（无日目录且无缓冲指标）为 `0`；不存在的库由 HTTP 层按 `E_DB_NOT_FOUND` 处理；
- 结果必须等于 `GET /api/v1/metrics/{db}` 返回的指标摘要条数；
- 引擎可实现库级缓存（以指标名代际 + 日目录列表作为失效键），但指纹校验仍是最终正确性保证；
  保留策略删除日目录、整库恢复、关闭/重开数据库等路径必须使缓存失效或重算；
- 二级库级清单 `{database}/metrics.json` 缓存上述并集，日级清单写回 / 重建 / 清理时按
  [`database-metrics-v1.md`](./database-metrics-v1.md) §6 级联更新；手动造成两级不一致时通过
  `rtdbctl metadata rebuild` 或引擎 `rebuildMetricMetadata` 按时间段修复。

## 7. 版本策略

- `version` 是清单格式主版本。读取方遇到 `version` ≠ `1` 必须忽略并重建，不得尽力解析；
- 新增可选字段不提升主版本（读取方忽略未知字段）；改变字段语义、排序规则、转义规则或指纹算法必须
  提升 `version`，且旧清单在读取时因版本不符自动重建（无需迁移）；
- 清单文件永远可删除：任何版本升级后最坏情况只是触发一次从段文件重建。

## 8. 参考实现位置

| 运行时 | 位置 |
| ---- | ---- |
| Node | `rtdb-node/packages/core/src/day-metrics.ts`、`format.ts`（`formatDayMetricsFileName`、`collectIndexMetricNames`）、`segment-reader.ts`（`metricNamesOfSegmentFile`）、`engine.ts`（`metricCount`） |
| Go | `rtdb-go/rtdbcore/store/daymetrics.go`、`rtdbcore/format/{constants,date,segment}.go`、`rtdbcore/daymetrics.go`（`Engine.MetricCount`） |
| 黄金样本 | `spec/fixtures/files/day-metrics.json`（固定输入 → 指纹、排序与字节一致的清单） |
| 跨运行时用例 | `conformance/format/cases.json` 的 `FMT-DAYMETRICS-01`；Go 写 → Node 读门禁 `npm run check:go-fixtures` |

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-19 | 首版：定义日指标清单 `{yyyyMMdd}/{yyyyMMdd}.metrics` 的定位（派生缓存、可删除可重建）、路径与命名、紧凑 JSON 布局与 UTF-8 字节序/转义规则、段指纹范围与算法（主段 + 预留回填段，`name\0size\0mtimeMs\n`）、校验与容错重建规则（封口段 `.idx`、未封口/损坏段块头扫描、截断容错）、写回条件与原子性、库级 `metricCount` 口径、版本策略与参考实现位置 | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-19 | §6 补充二级库级清单 `{database}/metrics.json` 的级联更新关系与手动不一致时的范围重建修复入口（链接 `database-metrics-v1.md`） | DeepSeek-V4.1-Flash |
