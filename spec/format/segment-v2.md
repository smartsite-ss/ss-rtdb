# 段文件格式 v2（`.seg`，无 `.idx`）

> 版本 v1.0 · 2026-12-29 · `formatVersion` = 2 · 常量表见 [`constants.json`](./constants.json)
>
> 本文件是 **格式版本 2** 段文件的字节级契约，v1 的通用规则（目录命名、块不跨日、`valCodec` 本地策略、
> CRC 算法）仍见 [`segment-v1.md`](./segment-v1.md)。参考实现：
> `rtdb-node/packages/core/src/{format.ts,segment-writer.ts,segment-reader.ts,segment-store.ts}` 与
> `rtdb-go/rtdbcore/{format,store,recovery,compaction}`。所有整数均为**小端**（LE），唯一例外是
> 8 字节 ASCII magic。CRC 为 CRC-32/ISO-HDLC（与 zlib `crc32` 相同）。
>
> v2 是服务端/发布默认写入格式（`write.formatVersion = 2` 或 `RTDB_WRITE_FORMAT_VERSION=2`，默认 `2`；
> 显式配置 `1` 可回退为仅写 v1 段，嵌入式引擎直接调用默认仍为 `1`）；
> 同一数据根内 v1 与 v2 段可以混存，读取方必须同时接受两种版本。

---

## 1. 相对 v1 的差异

| 项 | v1 | v2 |
| -- | -- | -- |
| Header `magic` | `SSRTDB01` | `SSRTDB02` |
| Header `version` | `1` | `2`（必须与 magic 匹配） |
| `.idx` 镜像 | 封口时写出与索引区逐字节相同 | **不写**；封口判定靠块扫描 + Footer 探测 |
| 索引区结构 | 每块 `u16 len + name + 36B` | 每段指标字典 + 固定 38B 条目（`u16 metricId` 在首位） |
| 质量段 | 稠密 `pointCount` 字节 | 非 Good 占比低时可用稀疏段（`flags` bit4，长度存于 `reserved`） |
| 引擎默认接收时间窗（bit3） | 写入 | 省略（显式 `receivedTime: true` 或服务端 `write.receivedTime=true` 时仍写入） |
| 块 CRC 作用域 | `ts ++ val [++ quality] [++ received]` | 相同（质量段按实际写入的稀疏/稠密字节计入） |

Header、Footer 的字段布局与长度不变（Header 32B、Footer 16B）。

## 2. Header（32 字节）

| 偏移 | 长度 | 类型 | 字段 | 说明 |
| ---- | ---- | ---- | ---- | ---- |
| 0x00 | 8 | ASCII | `magic` | 固定 `SSRTDB02` |
| 0x08 | 2 | u16 | `version` | 固定 `2`；与 magic 不匹配必须拒绝 |
| 0x0A | 2 | u16 | `flags` | 同 v1（bit0 整块 zlib、bit1 含回填块） |
| 0x0C | 4 | u32 | `date` | `yyyyMMdd` 十进制数值 |
| 0x10 | 8 | i64 | `createdAt` | 段创建时间，ms epoch |
| 0x18 | 8 | — | `reserved` | 全 0 |

`magic` 不属于 `SSRTDB01` / `SSRTDB02`，或 `version` 与 magic 推导值不一致 → `E_CORRUPT_SEGMENT`。

## 3. BlockHeader 扩展

字段偏移与长度同 [`segment-v1.md`](./segment-v1.md) §4.1，仅 `flags` 与 `reserved` 语义扩展：

| 位/字段 | 说明 |
| ------- | ---- |
| `flags` bit4 (`0x10`) `qualitySparse` | 质量段使用稀疏编码；**必须同时置 bit2**（`qualityPresent`），否则块头不合法 |
| `flags` 未定义位 | 必须为 0（合法掩码 `0x1D` = bit0 \| bit2 \| bit3 \| bit4） |
| `reserved` | 置 bit4 时 = 稀疏质量段的字节长度（u16，`9..65535`）；否则为 0 |

块头校验附加规则（不满足视为「这不是一个块头」，扫描到此停止）：

- `qualitySparse && !qualityPresent` → 非法；
- 稀疏质量段要求 `reserved >= 9`、`reserved` 范围内可读；
- 段首 `u32 nonGoodCount >= 1` 且 `4 + nonGoodCount * 5 == reserved`。

## 4. BlockData 与稀疏质量段

BlockData 顺序不变：`tsEncoded ++ valEncoded ++ qualitySection(可选) ++ [receivedMin i64][receivedMax i64](可选)`。

### 4.1 质量段形态

- **无质量段**：全部点 Good（`quality == 0x00`），bit2 与 bit4 都不置位，`reserved = 0`。
- **稠密质量段**（仅 bit2）：`pointCount` 字节，按时间戳顺序每点 1 字节，与 v1 相同。
- **稀疏质量段**（bit2 + bit4）：`reserved` 字节：

```
u32 nonGoodCount
nonGoodCount × { u32 pointIndex, u8 quality }
```

`pointIndex` 按**严格升序**排列（0 基，`< pointCount`），`quality` 非 0；解码先填充 `pointCount` 个
`0x00` 再按记录覆盖。任一记录乱序、越界或 `quality == 0` → `E_CORRUPT_BLOCK`；段长度不等于
`4 + 5 × nonGoodCount` → `E_CORRUPT_BLOCK`。

### 4.2 写入方选择规则

非 Good 点数 `n >= 1` 时：

- 格式 v2 且 `sparseLength = 4 + n * 5 <= 0xffff` 且 `sparseLength < pointCount` → 写稀疏段（bit2 + bit4，`reserved = sparseLength`）；
- 否则回退写稠密段（仅 bit2，`reserved = 0`），即小点数块（`pointCount <= 9` 或非 Good 很多）仍用稠密。

读取方必须接受同一 v2 文件内稀疏与稠密块混存；v1 文件不会出现 bit4。质量段字节按实际写出形态计入块
`totalLength` 与块 CRC。

### 4.3 接收时间窗

标志位、位置（质量段之后）与约束同 v1（`0 < receivedMin <= receivedMax`）。差异仅在默认值：直接使用引擎
且未显式指定 `receivedTime` 时，v2 默认**不写** bit3（v1 默认写）；服务端配置 `write.receivedTime`
默认仍为 `true`，会显式覆盖该默认值，设为 `false` 可省略。

## 5. Footer 与封口判定

Footer 16 字节与 CRC 计算同 v1（`indexOffset` 等于 Footer 起点 + 16，`crc32` 覆盖
`Header[32B] ++ indexOffset(u64 LE)`）。v2 **不写 `.idx`**，因此不能再用 `fileSize - idxSize - 16` 定位：

1. 从 `0x20` 起按块头扫描，累加每个合法块的 `totalLength`，直到块头不再合法或越过文件末尾；
2. 在块区终点（最后一个完整块之后）尝试解析 Footer：`indexOffset == footerStart + 16` 且 CRC 匹配 → 封口段；
   否则该段为活跃段（无 Footer 与索引区）。

封口段的块区必须恰好被块填满（Footer 起点 = 最后一个块的结束偏移）。封口判定缓存按「路径 + 大小」记录：
封口结果恒定；未封口段仅在文件增大时重探。

## 6. 索引区（v2）

位置与含义同 v1（`indexOffset .. EOF`，按块写入顺序排列，允许同一指标多条记录），结构改为字典 + 定长条目：

```
u16 dictionaryCount                     (1..0x7fff；空条目列表时索引区为 0 字节)
dictionaryCount × {
  u16 nameLen                           (1..65535)
  UTF-8 metric[ nameLen ]
}
u32 entryCount
entryCount × {                          (固定 38 字节)
  u16 metricId                          (1..dictionaryCount)
  u64 offset                            (块起点在段文件内的绝对偏移)
  u64 length                            (整块字节数 = 41 + metricLen + BlockData 长度)
  u32 pointCount
  i64 timestampMin
  i64 timestampMax
}
```

- 指标名 ID 按**首次出现顺序**分配为 `1..N`（即该段的块写入顺序）；字典按 ID 升序存放。
- 校验：字典计数或 `nameLen` 越界、`metricId` 越界、`cursor + entryCount * 38 != endOffset`、索引区
  尾部不完整 → `E_CORRUPT_SEGMENT`。
- 不写 `.idx` 镜像；同名 `.idx` 若存在属于陈旧残留（例如 compaction 后），按文件语义忽略/清理，
  不得作为 v2 索引来源。

## 7. 写入、压缩、恢复与诊断

| 场景 | 行为 |
| ---- | ---- |
| 建段 | 以配置的 `formatVersion` 写 Header（magic 与 version 对应） |
| 续写活跃段 | 续写既有活跃段时若其 Header `version` 与当前配置不一致，先按**旧版本**封口该段，下一块写入新序号的新段 |
| 封口 | 写 Footer + v2 索引区；**不写** `.idx`（若存在同名陈旧 `.idx` 则移除） |
| 滚动 | 触发条件同 v1 |
| 压缩（`compact` / `CompactDatabase`） | 保留源段 Header `version`（v2 源段重写后仍为 v2 索引区且不产出 `.idx`，陈旧 `.idx` 删除） |
| 恢复（`repair` / `Recover`） | v2 段跳过 `.idx` 镜像校验与重建；块扫描与 Footer 探测恢复封口状态 |
| 列出段 / 读块索引 | v1 以 `.idx` 存在判封口；v2 用 §5 扫描探测；读取方按 Header `version` 与索引区/质量段选择解析分支 |
| `rtdbctl diagnose` | 按块扫描并逐块边界探测 Footer，正确统计 v2 封口段、`indexRegionBytes` 与 `indexMirrorBytes = 0` |
| 混存 | 同一天目录允许 v1/v2 段并存；跨段查询按各段 Header `version` 分别解析 |

## 8. 黄金样本与跨运行时门禁

- 样本：`spec/fixtures/segment/v2.json`（由 `npm run spec:fixtures` 生成，重复生成逐字节一致），
  含稀疏质量块、回退稠密质量块与字符串块，`indexHex` 为空字符串（v2 无 `.idx`）。
- 用例：`conformance/format/cases.json` 的 `FMT-SEG-02`（`kind = segment-decode`），由
  `rtdb-node/__tests__/conformance.format.test.ts` 与 `rtdb-go/conformance/conformance_test.go` 双端执行。
- 参考实现单测：`rtdb-node/__tests__/format-v2.test.ts`、`rtdb-go/rtdbcore/format/format_v2_test.go`、
  `rtdb-go/rtdbcore/format_v2_test.go`。

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-29 | 首版：定义格式版本 2 与 v1 的差异（magic `SSRTDB02`、无 `.idx`、字典索引区、稀疏质量段 bit4 与 `reserved` 长度、引擎默认省略接收时间窗）、块头校验、稀疏质量段编码/校验规则与写入选择规则、Footer 探测与封口判定、索引区逐字节布局、写入/压缩/恢复/诊断行为、黄金样本 `FMT-SEG-02` | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-29 | 服务端配置与发布包默认写入格式切换为 v2（`write.formatVersion` 默认 `2`，显式 `1` 可回退 v1；嵌入式引擎直接调用默认仍为 `1`）；仍保持 v1/v2 混存与双读 | DeepSeek-V4.1-Flash |
