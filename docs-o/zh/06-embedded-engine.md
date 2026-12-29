# 06 — 嵌入式引擎（形态 A）

形态 A 把引擎直接嵌入你的 Node 进程 —— 就像 SQLite 一样，没有服务、没有端口、没有网络跳转。
适用于单个应用、边缘盒子，以及一切“由一个进程独占数据”可被接受的场合。

之后切换到形态 B **无需迁移**：让 `rtdb-server` 指向同一个 `dataDir` 即可。

---

## 1. 安装与打开

```bash
npm install @ss/rtdb-core
```

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();

// …… 使用它 ……

await rtdb.close();   // 刷盘、封存活动段、截断 WAL、释放锁
```

关闭时务必调用 `close()`（注册 `SIGINT` / `SIGTERM` / `process.on('exit')` 处理器）。
未调用 `close()` 就崩溃也是安全的 —— 恢复时会重放 WAL。`fsyncPolicy='wal'`（默认）下**不丢点**：
持久化顺序是「块写入段文件 → fsync 段文件 → 推进 WAL 安全点」，因此任意时刻，点要么已在段文件中
（已 fsync），要么仍在 WAL 中（每次追加后成组 fsync）——WAL 被截断前，它承载的点必然已落段并落盘。
WAL 追加或 fsync 失败时，引擎先把本次批次已触及的日期文件截回追加前长度再返回错误（失败批次不进缓冲、
不锁指标类型）；若回滚本身失败，该引擎实例拒绝后续写入（`E_IO`）直到重新打开。

### 数据根锁

`open()` 会获取独占的**数据根锁**（`{dataDir}/lock`，内含持有者 pid）。第二个进程打开同一目录
会因 `E_DB_LOCKED` 失败；已死进程遗留的锁会被自动接管。同一个数据根内的*两个数据库*可以在
同一进程内并发写入；*两个进程*则不能共享一个数据根。

如果需要多进程访问，请使用形态 B。

---

## 2. 引擎选项

除 `dataDir` 外所有选项都可省略。

| 选项 | 默认值 | 含义 |
| ---- | ------ | ---- |
| `dataDir` | — | **必填。** 数据根目录。 |
| `retentionDays` | `0` | 全局默认保留天数；`0` = 永久。按库覆盖优先。 |
| `archiveBeforeDelete` | `false` | 删除过期日目录前先打包成 `tar.gz`。 |
| `archiveDir` | `{dataDir}/archive` | 归档目标目录（同一卷）。 |
| `segmentMaxBytes` | `209715200` | 段文件软上限（200 MiB）；钳制到 16 MiB…4 GiB。 |
| `segmentMaxPerDay` | `1000` | 单个日目录内最大段文件数。 |
| `blockTargetPoints` | `16384` | 块封块的主触发条件。 |
| `blockMinPoints` | `1024` | 周期性兜底封块的下限。 |
| `flushIntervalMs` | `5000` | 周期性兜底刷盘（每次 sweep 按指标切片执行：每 2 个指标让出一次事件循环，避免高写入率下单次 sweep 阻塞主线程数百毫秒）。 |
| `maxBufferBytes` | `268435456` | 缓冲点内存水位 → `E_RATE_LIMITED`。 |
| `maxPendingPoints` | `2000000` | 未落盘点数水位 → `E_RATE_LIMITED`。 |
| `cacheBlocks` | `256` | 已解码块的 LRU 条目数。 |
| `cacheFdGroups` | `32` | 打开的段文件句柄的 LRU 条目数。 |
| `walEnabled` | `true` | 仅当数据可重新生成时才关闭。 |
| `fsyncPolicy` | `wal` | `wal` = 每次 WAL 追加后成组 fsync，且块落段后先 fsync 段文件再推进 WAL 安全点；`none` = 依赖操作系统（仅限可重灌数据）。 |
| `minFreeBytes` | `0` | 磁盘低水位写保护（字节，钳制 0..1 PiB）：> 0 时数据根文件系统可用空间低于该阈值即在进入 WAL 前拒绝整批（`E_IO`）；`0` 关闭（默认）。 |
| `qualityStore` | `all` | 质量落盘阈值：`all`（好/不确定/坏全存）\| `good-uncertain`（丢 Bad）\| `good`（只存 Good）。库级 `{database}/quality.json` 优先于该全局值（与 `retention.json` 同风格，启动时读取）。 |
| `qualityOnReject` | `reject` | 低于阈值时：`reject` 整批抛 `E_QUALITY_REJECTED`（不进 WAL）；`drop` 丢弃该点并累加 `stats.write.qualityDropped`。 |

越界值会被钳制（钳制表见 [02 — 配置](./02-configuration.md) §3 配置项参考）。

---

## 3. 写入

`writeBatch` 在改变任何状态之前先执行整批校验、磁盘低水位检查（`minFreeBytes`）与背压检查：任一项不通过
即整批拒绝（不写 WAL、不锁指标类型、不计入统计）。

```ts
const { accepted } = await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
  { metricName: 'station01.valve.open',     timestamp: Date.now(), value: true },
  { metricName: 'station01.pump.state',     timestamp: Date.now(), value: 'running', quality: 0 },
  // quality 为 u8 位域（0x00 = Good；0x82 = Bad·CommFailure），是否落盘见 qualityStore
  // i64 用 bigint（或 ±2^53 范围内的 number）
  { metricName: 'station01.counter.pulses', timestamp: Date.now(), value: 9007199254740991n },
]);
```

类型映射（指标类型由**首次**写入锁定）：

| JS 值 | 存储类型 |
| ----- | -------- |
| `number` | **f64**（JS 数字即双精度） |
| `bigint` | **i64**（上限 ±2^53） |
| `boolean` | **bool** |
| `string` | **string**（≤256 字节 UTF-8） |

后续以不同类型写入会抛出 `E_TYPE_MISMATCH`。重复的 `(指标, 时间戳)` 组合计为重复点而非错误 ——
重试是幂等的。

---

## 4. 查询（四个原语）

```ts
// range —— 闭区间 [start, end]
const series = await rtdb.queryRange('plant_a', 'station01.powerMeter.kwh', {
  start: startMs, end: endMs, limit: 100_000, order: 'asc',
});
// series: { metricName, points: [{ timestamp, value, quality? }], received?: { min, max } }
// received = 服务器接收时间窗口（毫秒 epoch，块/批次粒度；全部命中块无窗口时缺省）

// last —— `before` 时刻或之前的最新点（省略 = 全局最新）
const last = await rtdb.queryLast('plant_a', 'station01.powerMeter.kwh', { before: endMs });

// at —— 任意时刻批量取值（step=前值保持 / linear=线性插值；state: exact|interpolated|extrapolated|no-data）
// 结果带 quality（Good 时省略）：exact/extrapolated 继承来源点；interpolated 取较差 severity +
// source=Interpolated(0x20) + 较差点 reason
const atPoints = await rtdb.queryAt('plant_a', 'station01.powerMeter.kwh', {
  timestamps: [startMs, startMs + 60_000], mode: 'linear',
});

// count —— 默认索引估算，可请求精确值
const count = await rtdb.queryCount('plant_a', 'station01.powerMeter.kwh',
  { start: startMs, end: endMs, exact: false });

// aggregate —— 六种算子，avg 为时间加权
const windows = await rtdb.queryAggregate('plant_a', 'station01.powerMeter.kwh', {
  start: startMs, end: endMs, type: 'avg', windowMs: 60_000,
});
// [{ start, end, value, count }, ...]
```

单次 `queryAggregate` 的窗口数超过 100 000 会抛出 `E_INVALID_RANGE`。
`queryAt` 的 `linear` 模式作用于 i64 指标时按「四舍五入、半值远离零」取整（如 `-1.5` → `-2`），
结果仍为 i64；`timestamps` 为空或超过 10 000 个抛 `E_INVALID_POINT`。

---

## 5. 管理

```ts
await rtdb.listDatabases();                  // string[]
await rtdb.listMetrics('plant_a');           // MetricSummary[] — { metricName, firstTs, lastTs, valueType }
await rtdb.hasMetric('plant_a', 'm.kwh');    // boolean — 仅判存在（段级 metric 名集合缓存），比 listMetrics 便宜得多
await rtdb.metricCount('plant_a');           // number — 所有现存日目录与内存缓冲的指标名去重计数
await rtdb.rebuildMetricMetadata('plant_a', { startDay: 20261001, endDay: 20261017 }); // 修复手动造成的两级元数据不一致
await rtdb.setRetention('plant_a', 90);      // 持久化到 {dataDir}/plant_a/retention.json
await rtdb.runRetention();                   // 立即执行清理（也会按定时器运行）
await rtdb.backup('plant_a', '/mnt/backups/2026-10-17');
await rtdb.restore('/mnt/backups/2026-10-17', 'plant_a');
const stats = await rtdb.stats();            // 运行时指标（见 §7）
```

`setRetention` 写入的按库覆盖值在重启后仍然有效；未设置时沿用全局 `retentionDays`。

`metricCount(database)` 返回库内去重后的指标名数量（所有现存日目录与内存缓冲指标名的并集；Go 侧为
`Engine.MetricCount(ctx, database)`），不包含已归档与保留策略删除的日目录，空库返回 `0`。值由两级派生元数据
支撑：日级 `{yyyyMMdd}.metrics` 侧车与库级 `{database}/metrics.json`（契约分别见
`spec/format/day-metrics-v1.md`、`spec/format/database-metrics-v1.md`）；两级元数据在 `open()` 期间
即完成预加载（含 WAL 重放出的稳定指标名与仅有 WAL 的日期），之后快速路径直接读库级清单并叠加
今天/活动日与写缓冲指标名，失效时级联重建。也是 HTTP 数据库详情端点返回的 `metricCount`。

`rebuildMetricMetadata(database, { startDay?, endDay? })`（Go 侧为
`Engine.RebuildMetricMetadata(ctx, database, MetricMetadataRebuildOptions{StartDay, EndDay})`）用于修复手动增删
日目录或改写侧车造成的两级元数据不一致：范围内所有现存日强制从段文件重建（今天与活动日同样落盘），范围外的
日级清单缺失或失效则兜底重建，最后原子写库级清单并清空缓存。返回 `{ database, startDay, endDay,
rebuiltDays, metricCount }`；日期非法或 `startDay > endDay` 抛 `E_INVALID_RANGE`。契约见
`spec/format/database-metrics-v1.md` §6.3。

读侧指标别名与标签选择：

```ts
rtdb.resolveMetricAlias('plant_a', 'old.metric');            // Go: Engine.ResolveMetricAlias(database, metric)
await rtdb.listMetricNamesByTags('plant_a', [['site', 'A']]); // Go: Engine.ListMetricNamesByTags(ctx, database, [][2]string)
```

`resolveMetricAlias` 按 `{database}/aliases.json` 传递解析（最多 16 跳；未知名称、环与超长链返回请求名）。
别名对 `resolveMetricAlias` 与读原语（`queryRange`、`queryLast`、`queryLastMany`、`queryCount`、
`queryAggregate`、`queryAt`、`hasMetric`）生效；`listMetricNamesByTags` 返回同时命中全部标签对的规范指标名，
使用派生缓存 `tag-index.json`（缺失或过期时重建）。离线维护函数从包入口导出：Node 为
`compactDatabase(dataDir, database, { expire, dateNumber?, defaultRetentionDays?, nowMs? })` 及
`readMetricAliases` / `writeMetricAliases` / `validateMetricAliasesRecord` / `hasMetricAliasCycle` /
`encodeMetricAliasesFile` 与标签索引辅助函数；Go 为 `rtdbcore.CompactDatabase`、
`rtdbcore.CompactionOptions`、`rtdbcore.CompactionSummary` 及 `rtdbcore/store` 中对应的别名/标签索引函数。
格式契约见 `spec/format/files-v1.md` §4.1 与 §8.2–§8.4。

---

## 6. 错误

```ts
import { ERROR_CODE, RtdbError, isRtdbError } from '@ss/rtdb-core';

try {
  await rtdb.writeBatch('plant_a', points);
} catch (error) {
  if (isRtdbError(error)) {
    console.error(error.code, error.message, error.details);
    if (error.code === ERROR_CODE.RateLimited) {
      await new Promise((r) => setTimeout(r, 1000));   // 背压 —— 稍后重试
    }
  }
  throw error;
}
```

错误码：`E_INVALID_POINT`、`E_INVALID_RANGE`、`E_BAD_METRIC_NAME`、`E_TYPE_MISMATCH`、`E_AUTH`、
`E_DB_NOT_FOUND`、`E_METRIC_NOT_FOUND`、`E_DB_LOCKED`、`E_BATCH_TOO_LARGE`、`E_RATE_LIMITED`、`E_IO`、
`E_CORRUPT_BLOCK`、`E_CORRUPT_SEGMENT`、`E_INTERNAL`。

---

## 7. 运行时指标（`stats()`）

```ts
const stats = await rtdb.stats();
```

| 分组 | 字段 |
| ---- | ---- |
| `uptimeMs`、`databases`、`metrics` | 实例规模 |
| `write` | `pointsPerSec`、`bufferedPoints`、`duplicatePoints`、`backfilledPoints`、`qualityDropped` |
| `wal` | `pendingBytes`、`pendingPoints`、`outstandingBatches`、`lastFsyncMs` |
| `segments` | `openFiles`、`bytesToday` |
| `cpu` | `percent`（单核百分比，可 >100）、`systemPercent`（占整机 0–100）、`userMs`、`systemMs` |
| `memory` | `rssMb`、`heapTotalMb`、`heapUsedMb`、`externalMb`、`systemTotalMb`、`systemPercent`、`heapPercent` |
| `cache` | `blocks`、`blockHitRate`、`heapUsedMb`、`externalMb` |
| `gc` | `count`、`totalMs`、`maxMs` |
| `query` | `count`、`p50Ms`、`p95Ms`、`p99Ms`、`maxMs` |

关注 `wal.pendingBytes` 与 `write.buffered` —— 持续增长说明下游跟不上；
关注 `cache.blockHitRate` 以便调整 `cacheBlocks`。

`cpu.percent` 是相邻两次 `stats()` 之间的增量占用率，采样窗口最短 1 秒（更密的调用沿用上一次结果）；
`cpu.userMs` / `cpu.systemMs` 是自 `open()` 起的累计值。`memory.rssMb` 是进程常驻内存，
`memory.systemPercent` = RSS / 主机总内存，`memory.heapPercent` = `heapUsedMb` / `heapTotalMb`。
`write.backfilledPoints` 是自 `open()` 起判定为乱序回补的接受点数（时间戳早于该指标会话高水位线，
含 WAL 重放），对应 `/metrics` 的 `rtdb_write_backfilled_total`。

---

## 8. 完整示例

```ts
import { RtdbEngine, isRtdbError } from '@ss/rtdb-core';

const METRIC = 'station01.powerMeter.kwh';
const rtdb = new RtdbEngine({
  dataDir: './rtdb-data',
  retentionDays: 90,
  blockTargetPoints: 16_384,
});

async function main(): Promise<void> {
  await rtdb.open();

  // 模拟一小时的每秒采样
  const end = Date.now();
  const start = end - 3_600_000;
  const points = [];
  for (let ts = start; ts <= end; ts += 1_000) {
    points.push({ metricName: METRIC, timestamp: ts, value: 1000 + Math.random() * 50 });
  }
  console.log('accepted', (await rtdb.writeBatch('plant_a', points)).accepted);

  // 最近 10 分钟的每分钟均值
  const windows = await rtdb.queryAggregate('plant_a', METRIC, {
    start: end - 600_000, end, type: 'avg', windowMs: 60_000,
  });
  for (const w of windows) console.log(new Date(w.start).toISOString(), w.value, w.count);

  console.log(await rtdb.stats());
}

main()
  .catch((error: unknown) => {
    if (isRtdbError(error)) console.error(`[${error.code}] ${error.message}`);
    else console.error(error);
    process.exitCode = 1;
  })
  .finally(async () => {
    await rtdb.close();
  });
```

## 9. 下一步

- [07 — Web 管理控制台](./07-web-admin.md)
- [08 — 运维与维护](./08-operations.md)

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-17 | 创建中文译本 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 修正崩溃丢失口径：`fsyncPolicy='wal'` 下不丢点（块落段 → fsync 段文件 → 才推进 WAL 安全点；原「最多丢失 ≤5 秒」对应修复前的实现） | DeepSeek-V4.1-Flash |
| 2026-10-17 | `listMetrics` 返回的 `MetricSummary` 增加 `valueType` 字段 | GLM-5.3-Flash |
| 2026-10-17 | `queryRange` 返回的 `Series` 新增可选 `received`（服务器接收时间窗口，块/批次粒度） | GLM-5.3-Flash |
| 2026-10-17 | `RtdbEngine` 新增第五查询原语 `queryAt`（任意时刻批量插值取值，`step`/`linear`，`state` 来源标记；详见《插值功能详细设计》） | GLM-5.3-Flash |
| 2026-10-18 | 新增 `hasMetric(database, metricName)`（仅存在性判断，段级 metric 名集合缓存）；修复 `readBlockValueType` 探测长度不足导致 `listMetrics` 对同一 metric 逐块重探（HTTP 侧每个查询请求都会做存在性校验，实测把接口从 ~1.4 s 降到 ~0.15 s） | DeepSeek-V4.1-Flash |
| 2026-10-18 | 周期性兜底刷盘改为切片执行：每 2 个指标让出一次事件循环、整个 sweep 只做一次段 fsync（实测 20k 点/s 下单次 sweep 阻塞由 ~210–275 ms 降至 ≤58 ms，残余抖动主要来自单批写入本身） | DeepSeek-V4.1-Flash |

| 2026-10-18 | §7 `stats()` 新增 `cpu` / `memory` 分组（进程 CPU 占用率与内存占用率） | DeepSeek-V4.1-Flash |
| 2026-10-18 | 质量位接入：§2 新增 `qualityStore` / `qualityOnReject`（含库级 `quality.json` 覆盖）；§3 说明 `quality` u8 位域；§4 `queryAt` 补充质量传播规则；§7 `stats().write` 新增 `qualityDropped` | DeepSeek-V4.1-Flash |
| 2026-12-17 | §4 补充 `queryAt` 的 i64 取整口径（四舍五入、半值远离零）与 `timestamps` 上限错误码；§7 `stats().write` 新增 `backfilledPoints` 并说明语义 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §5 新增 `metricCount(database)`（Go `Engine.MetricCount`）：现存日目录与内存缓冲的指标名去重计数，由可重建的日级 `.metrics` 侧车支撑 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §5 补充 `rebuildMetricMetadata`（Go `Engine.RebuildMetricMetadata`）范围重建 API 与两级元数据说明；契约见 `spec/format/database-metrics-v1.md` | DeepSeek-V4.1-Flash |
| 2026-12-19 | §5 `metricCount` / `rebuildMetricMetadata` 改为今天与活动日也落盘；新 key 触发一次派生文件刷新，且只存稳定指标名 | Tencent Hunyuan Hy |
| 2026-12-19 | §5 说明两级指标元数据在 `open()` 期间预加载（含 WAL 重放稳定指标名与仅有 WAL 的日期），`metricCount` 快速路径随之更新 | DeepSeek-V4.1-Flash |
| 2026-12-24 | §1 / §2 / §3 补充 WAL 追加失败回滚（失败回滚全部已触及日期文件，回滚失败则实例拒绝后续写入）与 `minFreeBytes` 磁盘低水位写保护（默认 0 关闭，可用空间不足时整批 `E_IO` 且无任何状态变更） | DeepSeek-V4.1-Flash |
| 2026-12-28 | §5 补充 `resolveMetricAlias` / `listMetricNamesByTags`、离线 `compactDatabase` 与别名/标签索引辅助导出（Node/Go）及格式指针 | DeepSeek-V4.1-Flash |
