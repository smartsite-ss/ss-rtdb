# 黄金样本（`spec/fixtures`）

> 版本 v1.3 · 2026-12-29 · 生成器：`rtdb-node/scripts/gen-spec-fixtures.ts`（`npm run spec:fixtures`）
>
> 这里存放**文本形式**的跨运行时样本：载荷用十六进制，期望值用 JSON。任何实现（Go / Java / Python）
> 不需要运行 Node 就能验证自己的编码器、解码器与文件读取器。所有样本由固定输入 + 固定时钟生成，
> 重复生成必须**逐字节一致**（`sha256` 可对拍）。

---

## 1. 目录

| 路径 | 内容 |
| ---- | ---- |
| `codec/*.json` | 单个编码器的输入、载荷 `payloadHex`、期望解码值 |
| `segment/basic.json` | 一个完整封口段（5 个块）+ 同内容 `.idx` 镜像 + 期望查询结果 |
| `segment/v2.json` | 一个格式 v2 封口段（3 个块：稀疏质量、字符串、回退稠密质量），`indexHex` 为空（v2 无 `.idx`） |
| `wal/basic.json` | 一个 WAL 文件（5 行）+ 期望解析结果 |
| `files/*.json` | `rtdb-users.json`、`rtdb-tokens.json`、`lock` 三个文档样本 + 日级指标清单 `day-metrics.json` + 库级指标清单 `database-metrics.json` |

## 2. `codec/*.json`

```json
{
  "formatVersion": 1,
  "name": "f64-gorilla",
  "codecId": 2,
  "valueType": 1,
  "count": 7,
  "payloadHex": "40…",
  "payloadBytes": 30,
  "expectedValues": [12.5, 12.75, 12.75, 13, 12.875, 13.25, 12.5],
  "decodeOnly": false,
  "notes": ["…"]
}
```

| 文件 | codecId | valueType | 说明 |
| ---- | ------- | --------- | ---- |
| `timestamps-dod.json` | 1 | — | 时间戳：首值 ZigZag varint + 一阶 delta + delta-of-delta |
| `f64-gorilla.json` | 2 | 1 f64 | Gorilla XOR，MSB-first 位流 |
| `f64-raw.json` | 0 | 1 f64 | 8 字节小端 IEEE754 |
| `i64-delta.json` | 5 | 2 i64 | ZigZag varint + 差值 |
| `bool-rle.json` | 6 | 3 bool | 首值字节 + 交替游程 varint |
| `string-dictionary.json` | 7 | 4 string | 模式字节 0=字典 / 1=直存 |
| `zlib-wrap.json` | 4 | 1 f64 | 内层 codecId 字节 + zlib 流 |

约定：

- i64 期望值写成**十进制字符串**（JSON number 会在 2^53 以上丢精度）；bool 写 `true`/`false`。
- `decodeOnly: true` 只要求**能解码出期望值**，不要求能压出同样的字节（zlib 实现差异，见 `spec/README.md` §5）。
- `payloadHex` 是**编码后的原始字节**，不含块头；块头布局见 `format/segment-v1.md`。

## 3. `segment/basic.json`

```json
{
  "formatVersion": 1,
  "fileName": "20261205-001.seg",
  "date": 20261205,
  "header": { "magic": "SSRTDB01", "version": 1, "flags": 1, "createdAt": 1796428800000 },
  "fileHex": "5353525444423031…",
  "indexHex": "……",
  "blocks": [ { "offset": 32, "length": 109, "metricName": "station01.powerMeter.kwh", "valueType": 1, "valueCodecId": 2, "pointCount": 6, "timestampMin": 1796428800000, "timestampMax": 1796429100000, "quality": null, "receivedWindow": {"min": 1796428801000, "max": 1796428806000} } ],
  "expectedPoints": [ { "metricName": "station01.powerMeter.kwh", "valueType": 1, "points": [ {"t": 1796428800000, "v": 12.5} ] } ]
}
```

消费方式（推荐）：

1. 把 `fileHex` 写成 `{tmp}/{database}/20261205/20261205-001.seg`，`indexHex` 写成同名 `.idx`；
2. 打开数据根，按指标读取 `1796428799999 .. 1796436000000`；
3. 逐点与 `expectedPoints` 比较（时间戳升序；i64 用十进制字符串比较；`q` 缺省视为 `0`）。

覆盖点：Header `flags` = 1（段内含一个 zlib 包装块）；5 个块分别是 f64 + 接收时间窗（块 flags bit3）、bool、
f64 + 质量数组（块 flags bit2）、i64（±(2^53-1) 边界，值编码为 codecId 4 内层 5）、string；
Footer + 段内索引区 + `.idx` 镜像三者一致。

### 3.1 `segment/v2.json`

格式版本 2（`SSRTDB02`，见 `../format/segment-v2.md`）的封口段样本：`indexHex` 为空字符串，段内索引区为
字典 + 固定 38 字节条目；块区无接收时间窗（v2 引擎默认省略）。3 个块覆盖三种形态：

- 块 0：f64，40 点、2 个非 Good 质量 → **稀疏质量段**（bit2 + bit4，`reserved` = 14）；
- 块 1：string，3 点、全 Good → 无质量段；
- 块 2：i64，3 点、3 个非 Good 质量 → 稀疏长度 19 大于点数，**回退稠密质量段**（仅 bit2）。

消费方式与 §3 相同，只是没有 `.idx` 需要写出（写到数据根后由读取方扫描块区并探测 Footer）。
本样本由 `conformance/format/cases.json` 的 `FMT-SEG-02` 双端执行。

## 4. `wal/basic.json`

一行一点的 JSONL；`fileHex` 可直接写盘后按行解析。期望 `expectedEntries`：i64 行带 `"vt":2`，非零质量行带 `"q"`。

## 5. `files/*.json`

| 文件 | 用途 |
| ---- | ---- |
| `files/users.json` | 用户库样本；`password` 是生成 `passwordHash` 的明文，实现必须能用 scrypt 校验通过 |
| `files/tokens.json` | 令牌库样本；`plaintextToken` 的 SHA-256 应等于记录里的 `tokenHash` |
| `files/lock.json` | 锁文件内容；`processId` 存活即视为数据根被占用 |

`files/users.json` 的 salt 固定为 `00112233445566778899aabbccddeeff`，因此哈希串可以逐字符对拍；
校验算法为 RFC 7914 scrypt（N=16384, r=8, p=1, keyLen=64）。

### 5.1 `files/day-metrics.json`

日级指标清单侧车 `{yyyyMMdd}/{yyyyMMdd}.metrics` 的跨运行时样本（契约见 `spec/format/day-metrics-v1.md`）。

```json
{
  "formatVersion": 1,
  "fileName": "20261205.metrics",
  "database": "fixture_db",
  "date": 20261205,
  "segments": [
    { "fileName": "20261205-001.seg", "fileBytes": 776, "mtimeMs": 1796428801000,
      "fileHex": "535352…", "indexBytes": 288, "indexHex": "…" }
  ],
  "expectedMetrics": ["a<b&c", "alpha", "quote\"back\\slash", "…"],
  "expectedFingerprint": "0bd8…",
  "fileBytes": 301,
  "fileHex": "7b227665…",
  "fileJson": "{\"version\":1,\"day\":20261205,…}"
}
```

消费方式（推荐）：

1. 建 `{tmp}/{database}/20261205/`，把 `segments[]` 各自写成 `fileName`（`fileHex`）与同名 `.idx`（`indexHex`），
   并把文件 mtime 设为对应 `mtimeMs`（只到整秒以避免文件系统精度差异）；
2. 校验侧车：`fileHex` 写入 `20261205.metrics` 后可解析、`expectedFingerprint` 与段集合对账一致、
   `expectedMetrics` 去重且按 UTF-8 字节序升序；
3. 用同一段集合重建侧车，重建结果必须与 `fileHex` 逐字节一致（紧凑 JSON、无尾随换行）。

覆盖点：多个主段（`-001` / `-002`）+ 保留回填段 `20261205.bfill.seg`；排序按 UTF-8 字节序而非 UTF-16
（中文、U+FFFD、emoji 与 ASCII 混排）；指标名含 `<`、`&`、引号与反斜杠，验证 JSON 转义。

### 5.2 `files/database-metrics.json`

库级指标清单 `{database}/metrics.json` 的跨运行时样本（契约见 `spec/format/database-metrics-v1.md`）。

```json
{
  "formatVersion": 1,
  "fileName": "metrics.json",
  "database": "fixture_db",
  "days": [
    { "dateNumber": 20261204, "sidecarFileName": "20261204.metrics", "sidecarJson": "...", "sidecarHex": "...",
      "fingerprint": "…", "metrics": ["alpha", "station01.backfill"],
      "segments": [ { "fileName": "20261204-001.seg", "fileBytes": 288, "mtimeMs": 1796427939000,
                      "fileHex": "…", "indexHex": "…" } ] }
  ],
  "expectedDays": [{"day": 20261204, "fingerprint": "…"}],
  "expectedMetrics": ["alpha", "a<b&c", "…"],
  "expectedFingerprint": "…",
  "fileBytes": 419,
  "fileHex": "…",
  "fileJson": "{\"version\":1,\"database\":\"fixture_db\",…}"
}
```

消费方式（推荐）：

1. 每个 `days[]` 建 `{tmp}/{database}/{yyyyMMdd}/`，把 `segments[]` 各自写成 `fileName`（`fileHex`）与同名 `.idx`
   （`indexHex`），设置 mtime，并把 `sidecarJson` 写成 `sidecarFileName`；
2. 把 `fileHex` 写成 `{database}/metrics.json`，验证字段顺序、`expectedDays` / `expectedMetrics` /
   `expectedFingerprint`（SHA-256(`decimal(day)\0dayFingerprint\n`)）与 `fileJson` 重编码一致；
3. 删除 `metrics.json` 后从日级侧车重建，再删除全部侧车从段文件重建，两次都必须与 `fileHex` 逐字节一致。

覆盖点：两日的共享指标（并集去重）、UTF-8 字节序与 JSON 转义、库级指纹、级联重建的两条路径。

## 6. 重新生成

```bash
cd rtdb-node
npm run spec:fixtures
```

生成器在写出前会自检：每个载荷重新解码、段文件用 `SegmentReader.iterateMetricPoints` 真读、WAL 用
`readWalFileEntries` 真解析。任一步不一致即失败且不落盘。**修改生成器后必须重跑并检查 diff**：
只有期望的样本才允许变化。

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-05 | 首版：7 个编码器样本、1 个封口段（5 块，含质量数组与接收时间窗）、1 个 WAL、3 个认证/锁文件样本；给出各家族的字段说明、消费方式、zlib 仅解码约定与重生成自检要求 | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-19 | 新增 `files/day-metrics.json`（日级指标清单侧车样本：主段 + 回填段、指纹、UTF-8 字节序与 JSON 转义覆盖）与 §5.1 消费方式；目录表同步 | DeepSeek-V4.1-Flash |
| v1.2 | 2026-12-19 | 新增 `files/database-metrics.json`（库级指标清单样本：两日并集去重、库级指纹、日级侧车与段文件两条重建路径）与 §5.2 消费方式；目录表同步 | DeepSeek-V4.1-Flash |
| v1.3 | 2026-12-29 | 新增 `segment/v2.json`（格式 v2 封口段：无 `.idx`、稀疏质量块与回退稠密块、字符串与 i64 块、省略接收时间窗）与 §3.1 消费说明；目录表同步 | DeepSeek-V4.1-Flash |
