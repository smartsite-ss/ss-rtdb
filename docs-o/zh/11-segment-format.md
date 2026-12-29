# 11 — 存储格式与写入路径（细化设计）

本页把磁盘格式与写入路径的设计细节一次性说清：段文件物理布局、块编码与 codec 选择、
CRC 作用域、写入十步链路、WAL 行格式与安全点、启动恢复，以及全部默认常量与钳制范围。
段文件的**生成与滚动触发规则**（何时新建 `.seg`）见 [08 — 运维与维护](./08-operations.md) §1.1，
本页只描述"文件长什么样、数据怎么流进去"。

> 适用范围：`@ss/rtdb-core`（形态 A）与 `rtdb-server`（形态 B）完全一致 —— 两种形态共享
> 同一个引擎与同一套磁盘格式，无需迁移。

---

## 1. 数据目录与文件命名

```
```text
{dataDir}/
├── lock                        # 单进程独占锁（一个 dataDir 同一时刻只允许一个进程打开）
└── {database}/                 # 一库一目录（目录级隔离）
    ├── retention.json          # 库级保留天数覆盖（可选，优先于全局 retentionDays）
    ├── quality.json            # 库级质量落盘覆盖（可选，如 {"store":"good"}，优先于全局 quality.store）
    ├── metrics.json            # 库级指标元数据（派生缓存、可重建；v2 含逐指标 metricInfo，见 §1.1）
    ├── aliases.json            # 指标别名（读侧重定向，可选运维配置，见 spec files-v1 §8.2）
    ├── tag-index.json          # 标签倒排索引（由 metrics.json 建立的派生缓存，见 spec files-v1 §8.3）
    └── {yyyyMMdd}/             # 一天一个目录：保留 / 备份 / 损坏隔离的单位
        ├── {yyyyMMdd}-NNN.seg  # 容量段：物理 IO / 恢复单位；NNN 为 3 位零填充序号
        ├── {yyyyMMdd}-NNN.idx  # 段索引镜像（.seg 内索引区的可替换副本）
        ├── {yyyyMMdd}.metrics  # 日级指标清单侧车（派生缓存、可重建；新 key 时写盘）
        └── {yyyyMMdd}.wal      # 该日写前日志（JSONL）
```

- 3 位零填充序号保证**字典序 = 时间序**；格式版本 1 限制每天最多 999 个段
  （`MAX_SEGMENT_SEQUENCE`）。
- `.idx` 是 `.seg` 内索引区的**可替换镜像**（查询预热用）：缺失或与实际块区不一致时，
  恢复流程会从段文件重建（§7）。仅格式版本 1 封口段写 `.idx`；格式版本 2 不写 `.idx`（§2.5）。
- `.metrics` 是**派生、可重建**的日级指标清单（该日去重指标名，按 UTF-8 字节序升序，由段指纹校验），
  支撑 `GET /api/v1/databases/{db}` 的 `metricCount`；只在新 key 首次出现或文件缺失时原子写回，缺失、
  失效或损坏时忽略并重建。清单体只含稳定的指标名，不含实时值与时间戳。`.seg` / `.idx` / WAL 格式不变。
  完整契约见 `spec/format/day-metrics-v1.md`。
- WAL 按**天**分文件；跨日的写批次会在两个日文件里各留一段范围（§6）。

### 1.1 库级指标元数据 `metrics.json`（v2）

`{database}/metrics.json` 是全部日级 `.metrics` 的二级派生缓存，同样可删除、可重建，`.seg` / `.idx` / WAL 布局不受影响。v2 文件在一行紧凑 JSON 中固定字段顺序 `version` / `database` / `days` / `metrics` / `metricInfo` / `fingerprint`：

```json
{"version":2,"database":"db","days":[{"day":20261205,"fingerprint":"<day fp>"}],"metrics":["a"],"metricInfo":[{"name":"a","valueType":1,"label":"","unit":"","tags":{}}],"fingerprint":"<64hex>"}
```

- `metrics` 是 UTF-8 字节序升序去重的指标名并集，供 `metricCount` 快速路径；`metricInfo` 与它同集合、同顺序，保存逐指标展示数据：`name`、`valueType`（首次写入锁定，`1`=f64 / `2`=i64 / `3`=bool / `4`=string，未探测为 `null`）、`label` / `unit`（调用方设置，默认 `""`）与扁平 `tags`（键按 UTF-8 字节序）。写缓冲中尚未落段的指标也进入 `metricInfo`，其 `valueType` 由块头 / 写缓冲探测。
- 库级指纹在日条目基础上再哈希 `metricInfo` 的规范 JSON（字段顺序与 `tags` 排序固定），因此展示数据变化也可被检出；`version` ≠ `2`、`metricInfo` 与 `metrics` 集合不符、`valueType` 非法或指纹重算不等都按无效处理并重建。Go 侧用 `json.RawMessage` 承载 `valueType` 以正确区分 `null` 与缺字段。
- 读写端点 `GET` / `PUT /api/v1/metrics/{db}/metadata`（`query` / `write` 权限）分别读取与合并 `label` / `unit` / `tags`；`valueType` 由引擎探测、不可写。Web 指标清单的 Label / Unit / Tags 列与编辑弹窗消费该端点。
- 完整契约（字段表、指纹算法、校验与双端黄金样本）见 `spec/format/database-metrics-v1.md`（v2.0）。

---

## 2. 段文件物理布局（格式版本 1）

除 magic 为 ASCII 外，**所有整数一律小端（LE）**。自上而下：

```
┌────────────────────────────┐ 0x00
│ Header (32B)               │
├────────────────────────────┤
│ Block[0]                   │
│ Block[1]                   │   追加式，块永不跨段
│ ...                        │
├────────────────────────────┤ ← Footer 起点（块区结束处）
│ Footer (16B)               │
├────────────────────────────┤ ← indexOffset = Footer 起点 + 16
│ 段内索引区（变长）          │
└────────────────────────────┘ EOF
```

### 2.1 段头 Header（固定 32B，偏移 0x00–0x1F）

| 偏移 | 大小 | 字段 | 说明 |
| ---- | ---- | ---- | ---- |
| 0x00 | 8B | magic | ASCII `"SSRTDB01"`（版本 1）/ `"SSRTDB02"`（版本 2） |
| 0x08 | u16 | version | 格式版本，当前支持 `1`（默认）与 `2`；必须与 magic 匹配，否则抛 `E_CORRUPT_SEGMENT` |
| 0x0A | u16 | flags | bit0 `zlibBlock`＝段内含整块 zlib 包装的块；bit1 `hasBackfillBlock`＝段内含至少一个回填块（写路径在追加回填块时置位） |
| 0x0C | u32 | date | `yyyyMMdd` |
| 0x10 | i64 | createdAt | 毫秒 epoch |
| 0x18 | 8B | reserved | 0 |

flags 的时序约束：段头在**建段时**一次性写入（flags=0）；写入侧在追加了 zlib 包装块或回填块
之后，调用 `setSegmentHeaderFlag` 以"内存 headerBytes 与磁盘 0x0A 处 u16 **同步按位或**"的
方式补写对应标志位（`zlibBlock` / `hasBackfillBlock`）——必须同步，因为封口时 Footer CRC
覆盖的是**内存中的 headerBytes**，若与磁盘头不一致，读侧校验会失败。

### 2.2 块 BlockHeader（固定 41B + metric 字节）

| 字段 | 大小 | 说明 |
| ---- | ---- | ---- |
| metricLen | u16 | metric 名 UTF-8 字节数（1–65535） |
| metric | metricLen B | metric 名 |
| pointCount | u32 | 块内点数 |
| valueType | u8 | 1=`f64` 2=`i64` 3=`bool` 4=`string` |
| tsCodec | u8 | 时间戳 codecId（当前恒为 1） |
| valCodec | u8 | 值 codecId（§3） |
| tsRawLen | u32 | **落盘**时间戳负载字节数（见下） |
| valRawLen | u32 | **落盘**值负载字节数（见下） |
| tsMin / tsMax | i64×2 | 块内毫秒时间戳范围 |
| flags | u16 | bit0 `backfill`＝块内含至少一个回补点（接受时时间戳严格早于该指标会话高水位线）；bit2 `qualityPresent`＝块尾附带每点 1B 质量数组；bit3 `receivedTime`＝块尾附带 16B 服务器接收时间窗口；bit4 `qualitySparse`＝格式 v2 质量段使用稀疏编码（必须同时置 bit2） |
| reserved | u16 | 0；格式 v2 稀疏质量块时存质量段字节长度（§2.5） |
| crc32 | u32 | 覆盖整个 BlockData（含质量数组与接收时间窗口尾，见 §4） |

块数据 `BlockData = tsEncoded(tsRawLen B) ++ valEncoded(valRawLen B) ++ quality(pointCount B, 可选)`；
flags bit3 置位时其后跟 `receivedWindow(16B) = [receivedMin i64][receivedMax i64]`（毫秒 epoch，
`totalLength` 与块 CRC 覆盖范围相应增加）。旧格式块（无该标志）读侧解析为
`receivedMin/receivedMax = null`，行为不变——接收时间窗口是**块/批次粒度**的到达追溯
（补传识别、链路时延观测），不逐点存储。

**质量数组（flags bit2）**：每点一个 u8 位域，顺序与 `tsEncoded` 一致；
`bit7-6 severity`（00 Good / 01 Uncertain / 10 Bad / 11 Reserved，读作 Bad）、
`bit5-4 source`（00 Process / 01 Substituted / 10 Interpolated）、
`bit3-0 reason`（0 None、1 SensorFailure、2 CommFailure、3 OutOfRange、4 Overflow、5 Stale、
6 BadReference、7 ConfigurationError、8 Maintenance、9 Test、10 Blocked、11 CalculationError、
12 Inconsistent、13 Inaccurate、14 Oscillatory）。块内**全部点为 `0x00`** 时不置位、不追加，
现有全 Good 数据的字节布局与体积完全不变；只要有一个非 0 质量，整块追加 `pointCount` 字节
（格式 v2 在非 Good 稀疏时改用稀疏质量段，见 §2.5；可被 `valCodec=4` 的整块 zlib 一并压缩）。
`.idx` 不含质量，质量仅随块解码。

写路径默认置位 bit3；配置 `write.receivedTime: false`（引擎选项 `receivedTime` / Go 的
`ReceivedTimeDisabled`）时新块不写该窗口，读侧同时兼容两种形式。格式 v2 的引擎默认省略 bit3，
服务端配置 `write.receivedTime` 默认仍为 `true` 并显式覆盖该默认值。

**关键口径**：`tsRawLen` / `valRawLen` 填的是**落盘（编码后）负载字节数**，不是解压后字节数
——读侧靠这两个数切分 BlockData。块内时间戳按**稳定升序**排序（相同时间戳保持写入顺序），
编码前完成。

### 2.3 尾部 Footer（固定 16B，紧跟最后一个块）

| 字段 | 大小 | 说明 |
| ---- | ---- | ---- |
| indexOffset | u64 | 索引区起点（= Footer 起点 + 16） |
| crc32 | u32 | 覆盖 Header 32B ++ indexOffset 8B（§4） |
| reserved | u32 | 0 |

### 2.4 段内索引区（indexOffset .. EOF，每项 38B + metric）

```
[metricLen u16][metric][offset u64][len u64][pointCount u32][tsMin i64][tsMax i64]*
```

- `offset`＝块起点在**段文件内**的绝对字节偏移；`len`＝**整块字节数**（块头 + 数据）——
  查询一次 seek 即可读入整块，无需重算块头长度。
- 索引区与块区一样按 metric 名内聚：同一 metric 的块相邻排列，`tsMin/tsMax` 供
  区间剪枝。

### 2.5 格式版本 2（`SSRTDB02`）

格式版本 2 是服务端配置与发布包的默认写入格式（`write.formatVersion` 默认 `2`，或环境变量
`RTDB_WRITE_FORMAT_VERSION=2`；显式配置 `1` 可回退为仅写 v1 段，嵌入式引擎直接调用默认仍为 `1`）；
同一数据根内 v1 与 v2 段可以混存，读取方按段头 `version` 分别解析。字节级契约见 `spec/format/segment-v2.md`。

- **Header**：magic `SSRTDB02`、`version = 2`（与 magic 必须匹配）；其余字段与 Footer 布局同 v1。
- **不写 `.idx`**：v2 封口段只有段内索引区。封口判定改为按块头扫描累计块长度，在块区终点探测 Footer
  （`indexOffset == Footer 起点 + 16` 且 Footer CRC 匹配）；列段与 `diagnose` 同此逻辑。
- **字典索引区**：`u16 dictionaryCount` + 字典 `{u16 nameLen, UTF-8 metric}` + `u32 entryCount` +
  每条 38B `{u16 metricId, u64 offset, u64 length, u32 pointCount, i64 tsMin, i64 tsMax}`；指标 ID 按首次
  出现顺序分配为 `1..N`。
- **稀疏质量段**：flags bit2 + bit4 且 `reserved` = 段长度时，质量段为 `u32 nonGoodCount` +
  `nonGoodCount × {u32 pointIndex, u8 quality}`（索引严格升序）；非 Good 点数 `n` 满足
  `4 + 5n <= 0xffff` 且 `4 + 5n < pointCount` 才写稀疏段，否则回退稠密 `pointCount` 字节。
- **接收时间窗**：引擎默认省略 bit3（显式配置 `write.receivedTime` 时以配置为准）。
- **续写与压缩**：续写活跃段时若其版本与当前配置不一致，先按旧版本封口再建新段；`compact` 保留源段
  版本并不为 v2 产出 `.idx`；启动恢复对 v2 段跳过 `.idx` 镜像校验与重建。

---

## 3. 编码与 codec 选择

codecId 已固定进格式，**不得复用或重排**：

| codecId | 含义 |
| ------- | ---- |
| 0 | raw（后备，按 valueType 直接二进制排布） |
| 1 | delta-of-delta + varint（时间戳专用） |
| 2 | Gorilla XOR（f64 专用） |
| 3 | 通用 RLE（预留，未使用） |
| 4 | zlib 整块包装：`[innerCodecId u8][deflate 流]` |
| 5 | i64 delta + varint |
| 6 | bool RLE 位打包 |
| 7 | string 字典编码 |

- **时间戳**恒用 codec 1（`tsCodec=1`，块内共享一份时间戳序列）。
- **值**由 `encodeValues` 自动选择：依次生成"专用编码"、"专用编码 + zlib 包装"、"raw"、
  "raw + zlib 包装"（zlib 包装仅在比原负载更短时保留），取**字节数最小**者；字节数并列时
  按优先级 专用(0) < zlib(1) < raw(2) 取前者。选中的 codecId 写入块头 `valCodec`。
- zlib 包装解一层即可还原：读 `innerCodecId` 后按普通 codec 解码。
- 合法值 codecId 集合为 `{0, 2, 4, 5, 6, 7}`，块头解析遇到集合外值按损坏块处理。

---

## 4. CRC 与完整性

| 校验点 | 作用域 | 算法 | 失败表现 |
| ------ | ------ | ---- | -------- |
| 块 CRC | 整个 BlockData | 链式 `crc32(val, crc32(ts))`（node:zlib）；flags bit2 置位时链入质量数组（`crc32(quality, …)`），bit3 置位时再链入 16B 接收时间窗口（`crc32(received, …)`） | 读侧抛 `E_CORRUPT_BLOCK` |
| Footer CRC | Header 32B ++ indexOffset 8B | crc32 | 读侧按 `E_CORRUPT_SEGMENT` 处理 |

- 段头本身无 CRC，靠 magic + version + 字段范围校验（`parseSegmentHeader`）。
- 块头解析（`tryParseBlockHeader`）是"防御式"的：字段越界 / `tsMax < tsMin` / 非法
  valueType 或 codecId / 未知 flags 位 → 返回 null，扫描据此判定**块区结束**（即 Footer
  起点），而不是抛错——这是掉电截断后段文件仍可读的原因。
- `.idx` 镜像与段内索引区内容一致，二者互为冗余；镜像仅是缓存，任何时刻可重建（仅格式 v1 封口段有）。

---

## 5. 写入路径：从点到达引擎到落盘

一次 `append`（一调用＝一批次）的完整链路：

1. **校验**：库名、metric 名（≤512 字节 UTF-8）、值边界（i64 ∈ ±2^53、string ≤256 字节、
   时间戳为毫秒 epoch）、质量为 u8（`0..255`）。
2. **质量落盘策略**：按库级 `quality.json` → 全局 `quality.store` 的优先级判定；低于阈值时
   `quality.onReject='reject'` 整批抛 `E_QUALITY_REJECTED`（不进 WAL），`'drop'` 丢弃该点并计入
   `write.qualityDropped`。
3. **类型锁定**：metric 首次写入锁定值类型；此后类型不符抛 `E_TYPE_MISMATCH`。
4. **幂等去重**：`(metric, timestamp)` 重复点计入 `duplicates`，不重复落盘（客户端可安全重试）。
5. **WAL 追加**：整批写为一组 JSONL 行（§6），`fsyncPolicy='wal'` 时组内一次 fsync；
   返回 `batchId` + 各日文件的字节范围，批次进入 FIFO 账本。**此刻起该批已可掉电恢复**。
6. **写缓冲**：点进入按 metric 分桶的内存缓冲（受 `maxBufferBytes` / `maxPendingPoints`
   双水位约束，越界触发同步 flush 或背压拒绝）。
7. **成块触发**（任一）：某 metric 缓冲点数 ≥ `blockTargetPoints`；flush 定时器（默认 5s）
   到期且 ≥ `blockMinPoints`；显式 `flush()`；缓冲字节水位触顶。
8. **滚动判定**：追加前测试"当前段字节 + 估计块大小 > `segmentMaxBytes`"——三种触发与三种
   不滚动的例外见 08 §1.1（块永不跨段；空段不滚；序号达 999 继续追加）。
9. **按数据日拆块 + 排序 + 编码**：待落盘点先按数据时间戳所属的自然日分组，每天单独成块；
   块内时间戳稳定升序，时间戳/值分别编码（§3），质量数组按位追加，填块头与 CRC。
   **一个块永不跨两个日目录**：读侧按日目录剪枝，若跨日块按其最早时间戳归入旧日目录，
   新日目录的范围查询就看不到块里较新的点。乱序回补（今天写入 → 昨天补发 → 再写今天）
   因此分别落到两个日目录；历史日的补发数据写成该日目录下的新容量段，已封口的段始终不重写、不重排。
   接受时时间戳严格早于该指标会话高水位线（此前已接受的最大时间戳，含启动 WAL 重放顺序）的点记为
   回补点：含回补点的块置块头 `backfill` 位，所在段头置 `hasBackfillBlock` 位；纯升序写入不置位，
   字节布局与体积不变。
10. **落段**：一次 flush 产出的块**先全部编码、再按数据日升序**依次 `appendBlock`（整块字节 +
    段内索引项）。跨零点时同一次 flush 里既有旧日块又有新日块，若按指标顺序逐块追加，每个块的
    "块日 ≠ 当前段日"都会触发一次切日封口，于是每个指标在两天目录各留一个几 KB 的单块段（实测
    每天每库 130~360 个、合计不到 1 MB，但文件数天天累积）；按日排序后一轮 flush 只在日边界滚动
    一次。
11. **fsync 段文件 → 推进 WAL 安全点**（顺序不可颠倒）：`fsyncPolicy='wal'` 时每次有块
    落段就 fsync 活动段文件，**然后**才允许完成批次、推进安全点（§6）——保证"WAL 释放的
    数据必然已在段文件稳定存储"。最后 FIFO 逐个判定批次完成（每 metric 的"已落段累计数 −
    缓冲中点数 ≥ 批次累计数"），全部完成即截断 WAL。

---

## 6. WAL：行格式、批次账本与安全点

### 6.1 行格式（JSONL，一行一点，`\n` 结尾）

```jsonc
{"m":"station01.powerMeter.kwh","t":1699999999999,"v":1.5}
{"m":"station01.breaker","t":1699999999999,"v":"12345678901","vt":2}
```

- i64 用十进制文本 + `"vt":2` 标记（JSON 无 BigInt）。
- 非零 quality 追加 `"q":n`（u8 位域，缺省即 `0x00 = Good`）；回放时质量位随点回到写路径。
- metric 名禁止换行与 NUL，JSONL 天然安全。

### 6.2 批次账本与安全点

- `append`（一调用＝一批次）返回 `batchId` 与各日文件字节范围
  （`{dateNumber, startOffset, endOffset}`；跨日批次占两个范围）。
- 全部点落段后调用 `completeBatch(batchId)`，再 `commitSafePoint()`。
- **安全点 = 最早未完成批次的起始偏移**；无未完成批次 → 整个文件清零。
- 截断两种方式：无未完成批次时 `truncateSync` 直接清零；有保留区时**原子重写**
  （tmp 文件 + fsync + rename，随后重开追加句柄）——掉电发生在截断中也不会损坏保留区。
  （Windows 上打开中的追加句柄不允许 `ftruncate`，故保留路径必须走原子重写。）
- **已收养批次**（`WAL_ADOPTED_BATCH_ID = 0`）：打开时若当日 WAL 已有内容（上次崩溃遗留），
  整体注册为一个未完成批次，接管实例继续推进安全点，否则遗留行永远不会被释放。
- **安全点解卡**：安全点只能越过"该批每个指标都已落段"的批次，而兜底 flush 只处理缓冲 ≥
  `blockMinPoints` 的指标；某指标停更后残留的少量点永不落块，队首批次因此永久未完成，它之后的
  **全部 WAL 字节**（含早已落段的批次）都被一起钉住——公网演示实例一天内积压到 1 GB 就是这个原因。
  引擎按指标分别判断，只强制冲刷真正阻塞队首的指标：
  - 停更指标：连续 12 次兜底 sweep（默认 5s，约 1 分钟）缓冲点数不变即强制落块（允许低于
    `blockMinPoints`），队列随即走完、安全点恢复截断。
  - 仍在增长的指标：只要每次 sweep 缓冲点数继续增加就不强制冲刷，使其自然积累到
    `blockMinPoints` / `blockTargetPoints` 后形成正常大小的块；若长期低增长、始终达不到下限，
    最多保留 180 次 sweep（约 15 分钟）后同样强制落块，避免 WAL 无限增长。
  这样持续写入的健康指标不会每 60 秒被拆成一批小块，段文件的压缩率也不会因此下降。

### 6.3 为什么 WAL 会"涨满后清零"（锯齿是正常的）

默认 `flushIntervalMs = 5000`：安全点每 5 秒推进一次。以 20 000 点/秒为例，单个周期约
100 000 点 → WAL 峰值 ≈5.6 MB，成块落段 + fsync 后安全点到达文件头 → `truncate(0)` 清零。
同一周期落盘的段数据只有约 140 KB（6 MB JSONL ↔ 140 KB 段字节，压缩比数十倍），所以
**"WAL 清零且段文件只小幅增长"是数据守恒的表现，不是丢数据**。已封存数据量以 `count` /
`/api/v1/status` 为准。
锯齿的前提是"队首批次能完成"；一旦有指标停更（见 §6.2 的安全点解卡），WAL 不再锯齿而是单调上涨，
`wal.pendingBytes` 与 `wal.outstandingBatches` 同时增长即是该症状。

---

## 7. 启动恢复

进程打开 dataRoot（`recoverDataRoot`）时：

1. 逐库逐日扫描：读段头（magic / version 校验），从块区顺序解析块（防御式，见 §4），
   遇到 Footer / 损坏即停——掉电截断的段文件仍能读出全部完整块。
2. 段内索引区缺失或与实际块区不一致 → 从实际块区重建，并原子重写 `.idx` 镜像（格式 v2 段跳过该项）。
3. 读 WAL（当日 JSONL），解析出**尚未落段**的点（按批次完成状态判断），按写入顺序重放
   进引擎（走正常写入路径，含去重与类型锁定）；遗留 WAL 注册为收养批次（§6.2）。两个运行时
   都按 64K 点分批重放，最后刷完剩余缓冲并完成收养批次后才开始监听；这样峰值启动内存有界，
   不会为一大段崩溃窗口再分配一份完整的 WAL 副本。
4. 全程持 `{dataDir}/lock` 独占锁；离线命令（`size` / `repair` / `restore` / `archive` /
   不带 `days` 的 `retention`）在服务运行时执行会返回 `E_DB_LOCKED`。

---

## 8. 常量与钳制表

引擎默认值（`ENGINE_DEFAULTS`）与钳制范围（`ENGINE_CLAMPS`）：

| 选项 | 默认值 | 钳制范围 | 说明 |
| ---- | ------ | -------- | ---- |
| retentionDays | 0 | 0–3650 | 0 = 不按天过期 |
| segmentMaxBytes | 209715200 (200MB) | 16MiB–4GiB | 段软上限（仅计 `.seg`） |
| segmentMaxPerDay | 1000 | 1–1000 | 受格式上限 999 约束 |
| blockTargetPoints | 16384 | 4096–65536 | 成块目标点数 |
| blockMinPoints | 1024 | 64–65536 | 定时 flush 的成块下限 |
| flushIntervalMs | 5000 | 200–60000 | flush 定时器周期 |
| maxBufferBytes | 268435456 (256MB) | 16MiB–2GiB | 写缓冲字节上限 |
| maxPendingPoints | 2000000 | 100k–10M | 写缓冲点数上限 |
| cacheBlocks | 256 | 16–4096 | 块缓存容量 |
| cacheFdGroups | 32 | 4–256 | 段文件句柄按天分组缓存数 |
| walEnabled | true | — | 关闭后写不可掉电恢复（仅限可重灌场景） |
| fsyncPolicy | `'wal'` | `'wal' \| 'none'` | `'none'` 跳过组提交 fsync 与段 fsync |
| formatVersion | 1 | `1 \| 2` | 引擎嵌入默认 `1`；服务端配置与发布包默认 `2`，均可在新段写 v1/v2（v2 见 §2.5） |
| qualityStore | `'all'` | `'all' \| 'good-uncertain' \| 'good'` | 质量落盘阈值；库级 `quality.json` 优先 |
| qualityOnReject | `'reject'` | `'reject' \| 'drop'` | 低于阈值：整批拒绝或丢弃并计入 `write.qualityDropped` |

写入边界（`WRITE_LIMITS`）：metric 名 ≤512 字节 UTF-8；string 值 ≤256 字节 UTF-8；
i64 ∈ ±2^53；时间戳毫秒 epoch；质量位为整数 `0..255`（越界抛 `E_INVALID_POINT`）。

---

## 9. 实现索引

| 内容 | 源码 |
| ---- | ---- |
| 段头 / 块头 / Footer / 索引布局、CRC、常量 | `rtdb-node/packages/core/src/format.ts` |
| 段生命周期：建段 / 滚动 / 封口 / `.idx` / fsync | `rtdb-node/packages/core/src/segment-store.ts` |
| 写缓冲、成块触发、块编码 | `rtdb-node/packages/core/src/segment-writer.ts` |
| codec 注册与自动选择 | `rtdb-node/packages/core/src/encoder/registry.ts`（及 `encoder/*-codec.ts`） |
| WAL：行格式 / 批次 / 安全点 / 截断 | `rtdb-node/packages/core/src/wal.ts` |
| 写入编排、批次账本、恢复重放（64K 点分批） | `rtdb-node/packages/core/src/engine.ts`；`rtdb-go/rtdbcore/engine.go` |
| 库级指标元数据 v2（`metricInfo` / 指纹 / 校验） | `rtdb-node/packages/core/src/{database-metrics,engine}.ts`；`rtdb-go/rtdbcore/store/dbmetrics.go`、`rtdbcore/daymetrics.go`；契约 `spec/format/database-metrics-v1.md` |

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-17 | 创建本页：段文件物理布局、编码与 CRC、写入十步链路、WAL 行格式与安全点（含"WAL 涨满清零"的解释）、启动恢复、常量与钳制表 | GLM-5.3-Flash |
| 2026-10-17 | §2.2 块 flags 新增 bit3 `receivedTime`：块尾 16B `[receivedMin][receivedMax]` 服务器接收时间窗口（计入 `totalLength` 与 CRC 链）；§4 CRC 链同步 | GLM-5.3-Flash |
| 2026-10-18 | 质量位落地：§1 目录树补 `retention.json` / `quality.json`；§2.2 flags bit2 `qualityPresent` 由预留改为实装（块尾 `pointCount` B 质量数组，全 Good 零开销）；§4 CRC 链纳入质量数组；§5 写入链路新增质量落盘策略步骤（reject / drop）；§6 WAL `q` 语义更新；§8 常量表补 `qualityStore` / `qualityOnReject` 与质量值域 | DeepSeek-V4.1-Flash |
| 2026-11-07 | §2.1 / §2.2 flags 的 backfill 位标注为格式预留；§5 第 9 步补「按数据日拆块」：跨日块会使日目录剪枝漏点，回补数据改落历史日目录的新容量段 | Tencent Hunyuan Hy |
| 2026-12-05 | 仓库结构升级为双运行时布局：Node 工作区由 `src/` 迁至 `rtdb-node/`，Web 控制台由 `packages/admin` 独立为 `rtdb-web/` 工程（自带 `package.json`、锁文件与构建）；相关命令与路径同步更新 | DeepSeek-V4.1-Flash |
| 2026-12-12 | §7 启动恢复补充 Go / Node 按 64K 点分批重放 WAL、最后刷完缓冲并完成收养批次后才监听；§9 实现索引列出两侧引擎文件 | DeepSeek-V4.1-Flash |
| 2026-12-15 | §5 第 10 步改为「一次 flush 的块先全部编码、再按数据日升序追加」：跨零点不再每指标各留一个单块小段；§6.2 新增「安全点解卡」（连续 12 次兜底 sweep 未推进即强制冲刷阻塞指标），§6.3 补充单调上涨的判别症状 | DeepSeek-V4.1-Flash |
| 2026-12-16 | §6.2 细化安全点解卡：只强制冲刷真正停更（连续 12 次 sweep 缓冲点数不变）或长期低增长（180 次 sweep 仍达不到 `blockMinPoints`）的阻塞指标；仍在增长的指标继续积累成正常块，避免健康指标每 60 秒被打散成小块 | Tencent Hunyuan Hy |
| 2026-12-17 | §2.1 / §2.2 的 `hasBackfillBlock` 与 `backfill` 位由「格式预留」改为实装：写路径按指标会话高水位线判定回补点并在块头 / 段头置位；§5 第 9 步补回补点定义；纯升序写入布局不变 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 文件命名新增 `{yyyyMMdd}.metrics`（派生日级指标清单侧车，仅非活跃日落盘、可重建），并注明 `.seg` / `.idx` / WAL 布局不变；契约见 `spec/format/day-metrics-v1.md` | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 更新侧车规则：新 key / 文件缺失时写盘（含当天与活跃日），清单体只含稳定指标名；`.seg` / `.idx` / WAL 布局不变 | Tencent Hunyuan Hy |
| 2026-12-19 | §1 目录树新增库级 `metrics.json`；新增 §1.1 定义 v2 格式（`metricInfo` 逐指标展示数据、指纹与校验、`GET`/`PUT` 端点），§9 补实现索引与契约指针 | Tencent Hunyuan Hy |
| 2026-12-28 | §2.2 补充块标志位 bit3 可配置：`write.receivedTime: false` 时新块省略 16 B 接收时间窗，读侧兼容两种形式 | DeepSeek-V4.1-Flash |
| 2026-12-28 | §1 目录树新增 `aliases.json`（读侧指标别名）与 `tag-index.json`（标签倒排索引派生缓存）；段与 WAL 布局不变 | DeepSeek-V4.1-Flash |
| 2026-12-29 | §2.1 / §2.2 / §2.5 新增格式版本 2（`SSRTDB02`、无 `.idx`、字典索引区、稀疏质量段 bit4 与 `reserved` 长度、引擎默认省略接收时间窗），§1 / §4 / §7 注明 `.idx` 仅 v1 封口段写出，§8 常量表补 `formatVersion`；字节级契约见 `spec/format/segment-v2.md` | DeepSeek-V4.1-Flash |
| 2026-12-29 | §2.5 与 §8 常量表更新默认写入格式：服务端配置与发布包默认 `write.formatVersion = 2`（`1` 可显式回退），嵌入式引擎默认仍为 `1` | DeepSeek-V4.1-Flash |
