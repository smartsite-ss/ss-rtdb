# 段文件格式 v1（`.seg` / `.idx`）

> 版本 v1.1 · 2026-12-05 · `formatVersion` = 1 · 常量表见 [`constants.json`](./constants.json)
>
> 本文件是段文件的**字节级契约**。参考实现：`rtdb-node/packages/core/src/{format.ts,segment-writer.ts,segment-reader.ts}`；
> 对等实现必须能逐字节写出确定性 codec、能读取任意合法 v1 段文件。所有整数均为**小端**（LE），
> 唯一的例外是 8 字节 ASCII magic。CRC 为 CRC-32/ISO-HDLC（与 zlib `crc32` 相同）。

---

## 1. 文件与目录

```
{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}-{NNN}.seg
{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}-{NNN}.idx        # 仅封口段有
{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}.bfill.seg        # 乱序回填段（预留，v0.1.0 不写）
{dataDir}/{database}/{yyyyMMdd}/{yyyyMMdd}.wal              # 见 walfile-v1.md
```

- `{yyyyMMdd}` 是**服务端本地时区**的日期号；文件名中的日期必须与所在目录一致。
- `{NNN}` 为 3 位零填充序号 `001`..`999`，字典序即时间序。
- `.idx` 是段内索引区的**完整镜像**，字节内容必须与段文件 `indexOffset..EOF` 完全一致；
  `.idx` 只在封口时写入，活跃段没有 `.idx`。
- 目录内允许存在 `lock`（数据根）、`retention.json`、`quality.json`、`compat.json` 等非段文件；
  读取方必须忽略无法识别的文件，不得因此报错。

## 2. 整体布局

```
0x00                     Header (32B)
0x20                     Block[0]      (append-only；块不跨段、不跨日)
                         Block[1]
                         …
                         Footer (16B)
                         Intra-segment index region (Entry[0..N-1])
EOF
```

活跃段（未封口）没有 Footer 与索引区，文件在最后一个完整块之后结束。

## 3. Header（32 字节）

| 偏移 | 长度 | 类型 | 字段 | 说明 |
| ---- | ---- | ---- | ---- | ---- |
| 0x00 | 8 | ASCII | `magic` | 固定 `SSRTDB01` |
| 0x08 | 2 | u16 | `version` | `1`；不等于 1 必须拒绝打开 |
| 0x0A | 2 | u16 | `flags` | bit0 = 含整块 zlib 块；bit1 = 含回填块；其余位必须为 0 |
| 0x0C | 4 | u32 | `date` | `yyyyMMdd` 十进制数值（如 `20261205`） |
| 0x10 | 8 | i64 | `createdAt` | 段创建时间，ms epoch |
| 0x18 | 8 | — | `reserved` | 全 0 |

`magic` 或 `version` 不符、`flags` 含未定义位 → `E_CORRUPT_SEGMENT`。

## 4. Block

块 = `BlockHeader` + `BlockData`，顺序写入，**不跨段**。

### 4.1 BlockHeader（固定 41 字节 + 指标名）

| 偏移（相对块起点） | 长度 | 类型 | 字段 | 说明 |
| ------------------ | ---- | ---- | ---- | ---- |
| +0 | 2 | u16 | `metricLen` | 指标名 UTF-8 字节数，`1..65535` |
| +2 | `metricLen` | UTF-8 | `metric` | 指标名，写入路径保证 ≤512 字节 |
| +2+L | 4 | u32 | `pointCount` | 点数，≥1 |
| +6+L | 1 | u8 | `valueType` | 1=f64 2=i64 3=bool 4=string |
| +7+L | 1 | u8 | `tsCodec` | 必须为 1（DoD） |
| +8+L | 1 | u8 | `valCodec` | 0/2/4/5/6/7；3 为保留值，出现即视为损坏 |
| +9+L | 4 | u32 | `tsRawLen` | 时间戳编码后字节数 |
| +13+L | 4 | u32 | `valRawLen` | 值编码后字节数 |
| +17+L | 8 | i64 | `tsMin` | 块内最小时间戳（ms） |
| +25+L | 8 | i64 | `tsMax` | 块内最大时间戳（ms），必须 ≥ `tsMin` |
| +33+L | 2 | u16 | `flags` | bit0 回填 / bit2 质量数组 / bit3 接收时间窗 |
| +35+L | 2 | u16 | `reserved` | 全 0 |
| +37+L | 4 | u32 | `crc32` | 覆盖 `BlockData`（见 §4.3） |

`L = metricLen`。整个头长度 = `41 + L`。

### 4.2 BlockData

按顺序拼接，无填充、无对齐：

| 段 | 长度 | 条件 |
| -- | ---- | ---- |
| `tsEncoded` | `tsRawLen` | 总是存在 |
| `valEncoded` | `valRawLen` | 总是存在 |
| `quality[pointCount]` | `pointCount` | 仅当 `flags` bit2 = 1；每点 1 字节，按时间戳顺序 |
| `receivedMin` (i64) | 8 | 仅当 `flags` bit3 = 1 |
| `receivedMax` (i64) | 8 | 仅当 `flags` bit3 = 1 |

`quality` 位域见 [`constants.json`](./constants.json) 的 `quality` 段：bit7-6 严重度、bit5-4 来源、bit3-0 原因；
`0x00` = Good，是唯一零成本值——**只有至少一个点非 Good 时才置 bit2 并写入质量数组**。

接收时间窗（bit3）由服务端在建立新块时写入：`receivedMin/receivedMax` 是该块各点服务端接收时间的极值，
要求 `0 < receivedMin ≤ receivedMax`。旧块没有该标志时读取方按「未知」处理，不得报错。

**`valCodec` 的选择是写入方本地策略**：参考实现取「编码后字节数最小者」，平局按「专用 codec → zlib(4) →
raw(0)」排序（见 `rtdb-node/packages/core/src/encoder/registry.ts`）。整块 zlib 的压缩流取决于 deflate 实现
（版本、级别、窗口），因此**同一组值在不同实现下可能选中不同合法 codec，产生的字节也不要求相同**
（`spec/README.md` §5 已声明 zlib 只要求可互解）。由此产生两条硬约束：

1. 读取方必须接受 §4.1 列出的任意合法 `valCodec` 组合，不得只认「参考实现会选的那一个」；
2. 段 Header 的 bit0 必须与**实际写入的块**一致——只有真正含 `valCodec = 4` 的块才置 1，且置 1 时至少有一个块是 4。

确定性 codec（0/2/5/6/7）的字节仍必须完全一致，这是跨运行时逐字节对拍的范围。

### 4.3 校验范围

`crc32` **只覆盖 BlockData**（时间戳 + 值 + 质量数组 + 接收时间窗），不覆盖头部。校验顺序：

1. `metricLen` / `pointCount` / 枚举值 / `tsMax ≥ tsMin` / flags 未定义位 —— 任一不合法视为「这不是一个块头」，
   扫描到此停止，该位置被当作块区结束（用于容忍未封口段的半截块）。
2. 头合法但 `BlockData` 的 CRC 不符 → `E_CORRUPT_BLOCK`（封口段）或截断（见 §7）。

## 5. Footer（16 字节）

| 偏移 | 长度 | 类型 | 字段 | 说明 |
| ---- | ---- | ---- | ---- | ---- |
| 0 | 8 | u64 | `indexOffset` | 段内索引区起点，必须等于 `Footer 起点 + 16` |
| 8 | 4 | u32 | `crc32` | CRC-32 over `Header[32B] ++ indexOffset(u64 LE)` |
| 12 | 4 | — | `reserved` | 全 0 |

`crc32` 不符或 `indexOffset` 不等于 `footerStart + 16` → `E_CORRUPT_SEGMENT`。

**如何定位 Footer**：封口段的长度关系为 `fileSize = headerSize + blockRegion + indexRegion + 16`，
且 `indexRegion` 长度等于同名 `.idx` 的长度；因此 `footerStart = fileSize - idxSize - 16`。
`.idx` 缺失时按块头扫描确定块区终点，再尝试解析 Footer（索引可由扫描重建）。

## 6. 段内索引区与 `.idx`

每个块一条记录，按块写入顺序排列（非按指标名排序）。固定部分 38 字节 + 指标名：

| 偏移 | 长度 | 类型 | 字段 |
| ---- | ---- | ---- | ---- |
| 0 | 2 | u16 | `metricLen` |
| 2 | `metricLen` | UTF-8 | `metric` |
| +2+L | 8 | u64 | `offset`（块起点在**段文件内**的绝对偏移） |
| +10+L | 8 | u64 | `length`（整块字节数 = 41 + L + BlockData 长度） |
| +18+L | 4 | u32 | `pointCount` |
| +22+L | 8 | i64 | `timestampMin` |
| +30+L | 8 | i64 | `timestampMax` |

`length` 使读取方可以用一次 `ReadAt(offset, length)` 取回整块，无需重算块头长度。索引区允许存在
重复指标名的多条记录（每个块一条）。尾部出现不完整记录 → `E_CORRUPT_SEGMENT`。

## 7. 封口、滚动与容忍

| 场景 | 行为 |
| ---- | ---- |
| 建段 | 写 Header；文件可按 `maxBytes` 预分配，但逻辑长度以最后完整块为准 |
| 封口 | 写 Footer + 索引区；随后写出同内容 `.idx`（tmp + fsync + rename） |
| 滚动 | 追加下一块会超过 `storage.segment.maxBytes`、或跨日、或序号将超过 999 时先封口再建新段 |
| 块封口 | 达到 `write.blockTargetPoints`、回填块结束、跨日、`write.flushIntervalMs` 到期或关闭引擎 |
| 文件短于 32B | 视为「创建未完成」的空段：列出但跳过，不报错 |
| 活跃段尾部半截块 | 读取时忽略该块（`truncatedBytes`），`repair` 负责截断 |
| 封口段 CRC 不符 | `E_CORRUPT_BLOCK` / `E_CORRUPT_SEGMENT`，由 `repair` 重建索引或截断尾部 |

**块不跨日**：一个块内的所有点必须属于同一 `yyyyMMdd`（本地时区）。跨日数据必须在新的一天目录里建新块。
**乱序回填**：接受时时间戳严格早于该指标会话高水位线（此前已接受的最大时间戳，含启动时 WAL
重放顺序）的点记为回补点；含回补点的块 `flags` bit0 = 1，所在段 Header 的 bit1 = 1；
纯升序写入不置位，字节布局与体积不变。回填块同样受不跨日约束。

## 8. 读取算法（等价描述）

1. 列出 `{yyyyMMdd}/` 下的 `*.seg`，按文件名排序（= 天序 + 段序）。
2. 对每个段：解析 Header 校验 magic/version；定位 Footer 校验 CRC；取索引区（复用 `.idx` 或扫描块头重建）。
3. 过滤 `timestampMax < start` 或 `timestampMin > end` 的索引条目（区间不相交则跳过）。
4. 按指标名聚合条目，逐块 `ReadAt` → 校验块 CRC → 解码时间戳与值 → 归并（块按时间升序，块内乱序由回填块标记）。
5. 同一 `(metric, timestamp)` 的重复点只输出一个：保留块序（段序 → 段内块序）最靠前的一条。写入侧已按幂等丢弃
   重复，只有回填/恢复才可能产生重复；因此该规则只影响异常数据，不改变正常查询结果。

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-05 | 首版：段文件目录与命名、Header/BlockHeader/BlockData/Footer/索引区的逐字节定义与偏移、CRC 覆盖范围（块只覆盖 BlockData，Footer 覆盖 Header+indexOffset）、质量数组与接收时间窗的可选尾段、封口/滚动/容忍规则、等价的读取算法 | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-05 | §4.2 增加「`valCodec` 选择是写入方本地策略」：同序选择算法下，deflate 实现的字节差异可导致同一组值选出不同合法 codec，故只对确定性 codec（0/2/5/6/7）要求逐字节一致，zlib 块要求可互解；并明确 Header bit0 必须与实际写入块一致、读取方必须接受任意合法 codec。依据：Go 写入器对 `fixtures/segment/basic.json` 的 5 个块中 4 个非 zlib 块逐字节复现，i64 块因 deflate 输出较大改选 codec 5 | DeepSeek-V4.1-Flash |
| v1.2 | 2026-12-17 | §7「乱序回填」改为与实现一致的指标会话高水位线定义：接受时时间戳严格早于该指标此前已接受的最大时间戳（含 WAL 重放顺序）即为回补点，含回补点的块置 `flags` bit0、所在段 Header 置 bit1；纯升序写入不置位 | DeepSeek-V4.1-Flash |
