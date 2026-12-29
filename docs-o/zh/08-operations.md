# 08 — 运维与维护

## 1. 磁盘布局

```
{dataDir}/
├── lock                      # 数据根归属（pid）
├── rtdb-users.json           # 用户目录（scrypt 哈希）
├── rtdb-tokens.json          # API 令牌目录（仅哈希）
├── archive/                  # 冷归档：{db}/yyyyMMdd.tar.gz
└── {database}/
    ├── retention.json        # 按库保留策略覆盖值 + 可选按指标前缀规则
    ├── metrics.json          # 库级指标清单（派生缓存、可重建；聚合日级清单）
    ├── aliases.json          # 指标别名（读侧类型迁移，可选运维配置）
    ├── tag-index.json        # 标签倒排索引（派生缓存；由 metrics.json 重建）
    └── 20261017/             # 日目录 —— 保留 / 备份 / 故障隔离的单位
        ├── 20261017-000.seg  # 按容量滚动的段文件（已封存的段只读且不可变）
        ├── 20261017-000.idx  # 段内索引快照（可由 .seg 重建）
        ├── 20261017-001.seg  # 上一个段达到 storage.segment.maxBytes 后滚动生成
        ├── 20261017-001.idx
        ├── 20261017.metrics  # 日级指标清单侧车（派生缓存、可重建；新 key 时写盘）
        └── 20261017.wal      # 预写日志（仅当日；刷盘后截断）
```

两级设计：

- **日目录**（`yyyyMMdd/`）= 保留、备份与故障隔离的单位。保留策略直接删除整个目录；
  拷走该目录就等于完整备份了那一天。
- **容量段**（`yyyyMMdd-NNN.seg`）= 物理 I/O 与恢复的单位。滚动只在块边界发生，
  因此一个块永不跨段。三位零填充保证字典序等于时间序，日期前缀则保证文件离开目录后仍可辨认。
- **乱序回补** = 晚到的历史数据按数据日单独成块，写入对应日目录下的新容量段；已封口段
  不重写、不重排，查询按日目录剪枝后仍能读到全部数据（见 11 §5）。
- **日级指标清单**（`yyyyMMdd.metrics`）= 该日段文件去重后的指标名派生侧车，可重建；
  缺失、失效或损坏时忽略并重建；出现新 key 或文件缺失时活跃日也写盘，随日目录一起参与备份、
  归档与还原。`open()` 预加载并合并每个恢复出的数据库的清单，包括仅有 WAL 的日期。
  契约见 `spec/format/day-metrics-v1.md`。
- **库级指标清单**（`metrics.json`）= 全部已落盘日级清单的日期 / 指纹与指标名并集，支撑
  `GET /api/v1/databases/{db}` 的 `metricCount` 快速路径（见 04 §5.1）。`open()` 在同一启动轮次
  预加载并集；日级清单写回、清理或日目录删除时
  在同一引擎操作内级联更新（先日级、后库级），写失败只告警并标记待重建；手动增删日目录或改写侧车造成
  两级不一致时，用 `rtdbctl metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>]` 按时间段修复
  （见 03 §2.14）。v2 起库级清单还含逐指标展示元数据 `metricInfo`（名称 / 探测值类型 / 显示名 / 单位 / 标签），
  由 `GET` / `PUT /api/v1/metrics/{db}/metadata` 读写（见 04 §5.1）；契约见 `spec/format/database-metrics-v1.md`。
- **指标别名**（`aliases.json`）= 可选的运维配置映射 `旧指标名 -> 目标指标名`，用于读侧类型迁移：
  段字节不改写，全部查询原语在读取前按别名传递解析（最多 16 跳；成环时回退为请求名），结果仍使用请求名。
  由离线命令 `rtdbctl alias` 维护（见 03 §2.15）；运行中的服务按库缓存别名表，修改后需重启服务。
  整库与范围备份都会复制该文件。契约见 `spec/format/files-v1.md` §8.2。
- **标签倒排索引**（`tag-index.json`）= 由 `metrics.json` 的 `metricInfo` 标签建立的派生缓存：
  每个 `(key, value)` 映射到携带该标签的指标名升序数组，并绑定 `metrics.json` 的指纹。
  每次写入指标元数据时同步刷新，缺失或过期时按需重建，删除是安全的；仅按标签选择的
  `POST /api/v1/query/batch` 直接读取该索引。契约见 `spec/format/files-v1.md` §8.3。

### 1.1 段文件的生成与滚动规则

一个新 `.seg` 只在三种时刻被创建：

1. **首次写入**：数据库当天没有活动段（新库 / 新的一天 / 服务重启后的第一个块）时创建，
   序号 = 当天已存在的最大序号 + 1（重启后自动续号，不覆盖既有文件）；建段用独占创建
   （`wx+`）并写入 32 B 段头后 fsync。
2. **跨天滚动**：块的时间戳进入新的本地日时，**同步预创建**新日目录与新段（mkdir + create，
   <1 ms），旧段自动封口 —— 保证按天裁剪查询时日边界总是完整的。
   乱序回补到**历史日**走同一分支：待落盘点已按数据日拆块，历史日的块预创建该日目录的新段，
   已封口的旧段保持不可变。
3. **容量滚动**：追加块之前判断 `已写字节 + 预估块字节 > storage.segment.maxBytes`（默认 200 MiB），
   满足则封旧段、建下一序号。

三条不滚动的例外：

- **空段不滚动**：还没有写入任何块的段直接继续追加。否则"单个块本身超过 200 MiB"会触发无限滚动；
- **块不跨段**：一个块要么整个进入当前段，要么触发滚动后整体进入新段。因此 `maxBytes` 是**软上限**，
  实际文件最多超出一个块的大小（≤ `blockTargetPoints` 个点）；
- **序号到顶不滚动**：当天段数达到 `maxPerDay`（且受格式上限 999 约束）后停止滚动、继续往当前段
  追加 —— 宁可超出软限制也不丢数据。

封口（seal）= 段文件终结，之后不可再追加（拷走即备份）。触发：容量滚动、跨天、停机 `close()`。
动作：写 Footer（16 B，CRC 覆盖段头 + 索引偏移）→ 写段内索引区 → fsync → 关写句柄 → 原子重写
`.idx` 镜像（仅格式 v1）。`.idx` 丢失或损坏时由启动恢复按扫块结果重建；进程被强制终止（未封口）不影响读取，
但该段没有 `.idx` 镜像，恢复时索引在内存中重建。格式版本 2（`write.formatVersion: 2`）封口时不写 `.idx`，
封口判定改由块扫描 + Footer 探测完成（见 11 §2.5 与 `spec/format/segment-v2.md`）。

## 2. 数据根锁

一个 `dataDir` 同一时刻只能被**一个进程**打开。由此带来的约束：

- 不要让 `rtdb-server` 与嵌入式 `RtdbEngine` 同时指向同一目录 —— 后者会报 `E_DB_LOCKED`。
- **所有离线 `rtdbctl` 命令**（`size`、`repair`、`restore`、`archive`，以及不带 `days` 参数的
  `retention`）都需要独占访问。请先停服：

```bash
systemctl stop ss-rtdb
rtdbctl repair plant_a
systemctl start ss-rtdb
```

- 已死进程持有的锁会被检测（pid 存活检查）并自动接管。
- 同一数据根内的多个数据库没有问题：它们由同一进程并发写入。

## 3. 备份

```bash
# 整库
rtdbctl backup plant_a /mnt/backups/2026-10-17
# -> /mnt/backups/2026-10-17/plant_a

# 按天时间段（含首末；--from/--to 均可用 yyyyMMdd，缺省一侧取最早/最新日目录）
rtdbctl backup plant_a /mnt/backups/2026-09 --from 20260901 --to 20260930
# -> /mnt/backups/2026-09/plant_a（含 manifest.json，还原时按天合并）
```

或通过 API / SDK：

```bash
curl -X POST "http://127.0.0.1:6180/api/v1/backup/plant_a" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"targetDir":"/mnt/backups/2026-10-17"}'

curl -X POST "http://127.0.0.1:6180/api/v1/backup/plant_a" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"targetDir":"/mnt/backups/2026-09","startDay":"2026-09-01","endDay":"2026-09-30"}'
```

- **无需停服**：已封存的段不可变，因此拷贝结果是一致的。
- 由于日目录自包含，**拷走一个日目录 = 该天的完整备份**。
  `cp -a {dataDir}/{db}/20261017 /backup/` 就是一次合法的日级备份。
- **时间段备份**只复制范围内的日目录（外加库级 `retention.json`），并在备份目录写入 `manifest.json`。
  还原时按清单**合并**：同日整体替换、范围外的日目录保持不动 —— 用于"只回补某几天"而不会冲掉其余历史。
  整库备份不带清单，还原仍是整目录替换。
- 范围内没有日目录、起止倒置或日期非法 → `400 E_INVALID_RANGE`；备份目录已存在同名库目录时会被整体替换
  （同一目标重复备份是幂等的）。
- `rsync` / `cp` / 快照工具都可用；没有专有的 dump 格式。

## 4. 恢复

```bash
systemctl stop ss-rtdb

# 从备份目录恢复整库
rtdbctl restore plant_a /mnt/backups/2026-10-17

# 或恢复单个归档日
rtdbctl restore plant_a --archive 20261015

systemctl start ss-rtdb
```

恢复的语义取决于备份类型：

- **整库备份**（无 `manifest.json`）→ **替换式**：目标数据库目录被备份内容整体替换，然后重新执行该库的
  启动恢复与 WAL 重放。
- **时间段备份**（含 `manifest.json`）→ **合并式**：只写入清单里的日目录（同日整体替换），范围外的日目录
  与库级保留策略保持不变，随后同样重跑启动恢复与 WAL 重放。`rtdbctl restore` 会打印 `mode: merge` 与
  实际写入的日期；清单损坏会直接报错而不会退化为整库替换。

恢复后请校验：

```bash
rtdbctl size plant_a --by-day
rtdbctl metrics plant_a
```

## 5. 归档（冷存储）

```bash
rtdbctl archive plant_a            # 列出现有归档
rtdbctl archive plant_a 20261015   # 把该日打包到 {dataDir}/archive/plant_a/20261015.tar.gz
```

若希望过期时自动归档而不是删除，在配置文件中设置：

```json
{ "retentionDays": 90, "archiveBeforeDelete": true, "archiveDir": "/var/lib/ss-rtdb/archive" }
```

`archiveDir` 必须与 `dataDir` 位于**同一卷**（实现上是按目录打包的）。

## 6. 保留策略

- 全局默认值：配置文件中的 `retentionDays`（`0` = 永久保留）。
- 按库覆盖：`rtdbctl retention plant_a 90` 或 `PUT /api/v1/retention/plant_a`，
  持久化到 `{dataDir}/{db}/retention.json`，重启后仍然有效。
- 按指标前缀覆盖：`retention.json` 支持可选 `prefixes` 数组
  （`[{"prefix":"temp.","retentionDays":7}]`，最多 256 条，前缀 1..512 字节 UTF-8）。某指标的生效天数按
  「最长匹配前缀规则 → 库级 `retentionDays` → 全局默认」依次决定（`0` = 永久保留）。
- 清理按定时器运行，只**删除完全过期的整个日目录**。只有已封存、非当日的日目录会被删除，
  因此不会与活跃写入竞争；Node 与 Go 均按每小时后台定时器执行保留扫描。
- 用 `rtdbctl retention plant_a` 离线读取生效值（无覆盖时显示
  `(not set; the global default applies)`，即未设置、沿用全局默认）。
- 形态 A 可立即强制执行一次清理：`await rtdb.runRetention()`。

保留策略也正是日目录存在的原因：在线扫描只有在**当日全部指标均已过期**时才删除整个日目录；混合过期日由离线
`rtdbctl compact --expire` 物理清理——逐个段重写，只丢弃已过期指标的块（保留块按原字节复制，`.seg`/`.idx`
原子替换，WAL 非空的日跳过）；见 03 §2.16 与 `spec/format/files-v1.md` §8.4。

## 7. 修复

```bash
systemctl stop ss-rtdb
rtdbctl repair plant_a            # 整库
rtdbctl repair plant_a 20261017   # 仅某日
rtdbctl repair plant_a --recover-wal   # WAL 坏行含内嵌完整记录时显式回收
systemctl start ss-rtdb
```

`repair` **幂等**，可安全重复执行。它会：

1. 截断 CRC 校验失败的半写块尾；
2. 从 `.seg` 文件重建缺失 / 过期的 `.idx` 镜像；
3. 重放 WAL，并丢弃无法解析的 WAL 尾部。

默认模式对 WAL 中间坏行保持严格：直接返回 `E_CORRUPT_SEGMENT` 并提示使用 `--recover-wal`，不静默丢数据。
只有显式加 `--recover-wal` 时才会逐行扫描坏行，回收其中可完整解析的合法记录并原子重写文件
（报告 `recoveredWalEntries` / `discardedCorruptWalBytes`，语义见 `spec/format/walfile-v1.md` §4.1）。

校验和与 CRC 保证损坏被限制在受损块内；已封存的段不可变，因此已写入的数据永不被重写。

### 磁盘写满后的处理

1. 立即停服（`systemctl stop ss-rtdb`），避免写侧在磁盘满时继续失败或重启风暴；
2. 清理 / 扩容释放空间，确认可用空间高于预留阈值；
3. 若启动曾报 `E_CORRUPT_SEGMENT`（WAL 坏行），先执行 `rtdbctl repair <db> --recover-wal` 回收坏行内嵌的完整记录（必要时对每个受影响库执行），再启动服务；
4. 长期开启 `write.minFreeBytes`（如数 GB）作为低水位写保护，使写入在磁盘真正写满之前返回 `500 E_IO` 并由客户端重试，而不是产生写失败残片。

## 8. 崩溃恢复

每次启动时（或 `restore` 之后）：

1. 扫描每个数据库的日目录，加载 / 重建各容量段的索引（`-NNN.idx`）。
2. 重放当日 WAL，按时间戳对段尾去重。
3. 截断任何半块（CRC 失败）并打印警告。

**一致性承诺**：任意时刻，点要么已在段文件中（块落段后先 `fsync` 段文件，然后才推进 WAL 安全点），
要么仍在 WAL 中（每次追加后成组 `fsync`）。`fsyncPolicy='wal'`（默认）下进程崩溃与断电都不丢点；
`fsyncPolicy='none'` 仅适用于数据可重灌的场景。已封存的段数据永久安全。
客户端只需重试失败的批次 —— 写入按 `(指标, 时间戳)` 幂等。

WAL 追加或 `fsync` 失败时，写入方会把本批次触及的全部日期文件截回追加前长度（移除本批次行），因此
磁盘写满不会留下半行残片；若回滚本身失败，实例进入中毒状态拒绝后续写入直至重启。若仍因进程被强杀等原因
留下 WAL 坏行，默认启动恢复返回 `E_CORRUPT_SEGMENT` 并按 §7 用 `rtdbctl repair <db> --recover-wal` 显式修复。

窗口外的写入（乱序回补）不会修改已封存的段：写入侧按数据日把待落盘点拆成单日块，
历史日的点落在该日目录下的新容量段中；查询按时间戳范围剪枝日目录并归并各段，
冲突时以段内已有点为准（见 11 §5）。

## 9. 监控

| 端点 | 鉴权 | 用途 |
| ---- | ---- | ---- |
| `GET /healthz` | 无 | 存活探针 → `{"status":"ok"}` |
| `GET /metrics` | 无 | Prometheus 文本暴露格式 |
| `GET /api/v1/status` | 无 | 完整 JSON 运行时报告 |
| `GET /api/v1/databases`、`/api/v1/metrics/:db` | query | 资源清单 |

建议基于 `GET /api/v1/status` 配置的告警：

| 信号 | 原因 |
| ---- | ---- |
| `wal.pendingBytes` / `wal.pendingPoints` 持续增长 | 下游跟不上；很快会出现 `429`。若 `wal.outstandingBatches` 同时单调增长且没有 `429`，是队首批次被停更指标的少量缓冲钉住（停更指标连续 12 次兜底 sweep 后强制解卡；仍在增长但长期达不到 `blockMinPoints` 的指标最多保留 180 次 sweep，见 11 §6.2） |
| `write.pointsPerSec` 远低于写入速率 | 背压或客户端变慢 |
| `cache.blockHitRate` 下降 | 提高 `cache.blocks` |
| `query.p99Ms` 上升 | 考虑更大的块或更多的 `cache.blocks` |
| `segments.bytesToday` | 容量规划 / 保留策略容量估算 |
| `disk.usedPercent` / `disk.state` | 监控路径所在文件系统接近或超过阈值（默认 70% 预警 / 80% 紧急，由 `monitor.diskWarnPercent` / `monitor.diskCriticalPercent` 配置）；应提前清理或扩容 |
| `gc.maxMs` | GC 长停顿 → 检查堆压力 |

`/api/v1/status` 与 `/metrics` 共用引擎统计快照：指标数按指标首次出现的代缓存，新增指标或保留 /
恢复后重建；`segments.bytesToday` 最多缓存 1 秒，并在写入、定时刷盘与保留 / 恢复时失效。
因此 `segments.bytesToday` 可能有不超过 1 秒的滞后，但状态抓取不再随累计块数线性变慢。

`write.backfilled`（`/metrics` 为 `rtdb_write_backfilled_total`）统计本会话判定为乱序回补的接受点数
（接受时时间戳严格早于该指标会话高水位线，含启动时 WAL 重放的回补点）；含回补点的块与段分别置
块头 `backfill` 与段头 `hasBackfillBlock` 标志（见 11 §2.1 / §2.2）。进程资源族
`rtdb_process_cpu_*` / `rtdb_process_memory_*` 在 Node 与 Go 运行时均由各自进程采样后在 `/metrics`
与 `status.cpu` / `status.memory` 中同口径暴露。

Prometheus 抓取示例：

```yaml
scrape_configs:
  - job_name: ss-rtdb
    static_configs:
      - targets: ['127.0.0.1:6180']
    metrics_path: /metrics
```

systemd 存活配置（含启动失败次数上限，避免启动即失败时无限重启刷屏）：

```ini
[Unit]
StartLimitIntervalSec=300
StartLimitBurst=5

[Service]
ExecStart=/usr/bin/node packages/server/src/main.ts
ExecStop=/bin/kill -TERM $MAINPID
Restart=on-failure
WatchdogSec=0
```

### 9.1 磁盘告警与监控基线

磁盘告警来自 `monitor` 配置段（阈值 1..100 钳制）：

| 配置项 | 默认值 | 作用 |
| ------ | ------ | ---- |
| `monitor.diskPath` | `""` | 监控路径；留空 = `dataDir` 所在文件系统（线上 `dataDir=/home/ss-rtdb/rtdb-data` 即 `/home` 分区） |
| `monitor.diskWarnPercent` | `70` | 使用率达到即 `status.disk.state='warning'`，`/metrics` 的 `rtdb_disk_state=1` |
| `monitor.diskCriticalPercent` | `80` | 使用率达到即 `status.disk.state='critical'`，`rtdb_disk_state=2`；路径不可测为 `rtdb_disk_state=3` |
| `write.minFreeBytes` | `0` | 独立的写入硬阈值（默认关闭）：> 0 时，数据根文件系统可用空间低于该值即在进入 WAL 前拒绝写入批次（`500 E_IO`），让客户端在磁盘真正写满前收到失败并重试 |

`usedPercent` 按 `usedBytes / (usedBytes + availableBytes)` 计算（与 `df Use%` 同口径）。

建议基线（`GET /api/v1/status` 与 `/metrics` 的稳态口径）：

| 指标 | 基线 / 判定 | 处置 |
| ---- | ----------- | ---- |
| `disk.usedPercent`（`rtdb_disk_used_percent`） | 正常 < `diskWarnPercent`（默认 70%）；`warning` 70–80%；`critical` ≥ 80% | 清理归档 / 历史数据或扩容；`retentionDays` 未启用时数据无上限增长 |
| `wal.outstandingBatches`（`rtdb_wal_outstanding_batches`） | 稳态在每次刷盘周期（默认 `write.flushIntervalMs=5000`）内回落到 0；短时积压属正常。若持续 >0 且无 `429`，说明队首批次被停更指标的少量缓冲钉住（停更指标连续 12 次兜底 sweep 后强制解卡；仍在增长但长期达不到 `blockMinPoints` 的指标最多保留 180 次 sweep，见 11 §6.2），应同时观察 `wal.pendingBytes` 与日志中的安全点提示 | 持续积压时检查磁盘 / 刷盘延迟与指标活跃度 |
| `segments.bytesToday`（`rtdb_segments_bytes_today`） | 今日累计写入容量，按日重置；基线取前一日总量与近期小时均值（生产实例 2026-12-15 观测：前一日 171 MB，当日截至 13:15 约 206.8 MB ≈ 15.7 MB/h ≈ 376 MB/天） | 与可用空间对比估算剩余天数（14 GB 可用 ≈ 37 天），据此设置保留天数与磁盘告警 |
| 块尺寸（`rtdb_block_points` / `rtdb_block_avg_points`） | `histogram` 分桶 64/256/1024/4096/16384/65536/+Inf，统计引擎本次打开以来追加到段的块点数分布与均值（`_count` 为块数、`_sum` 为点数总量）；稳态 `rtdb_block_avg_points` 应接近 `write.blockTargetPoints`，长期显著偏低说明块被兜底/强制冲刷打散（压缩率下降），可结合 `rtdbctl diagnose` 块大小直方图定位 | 观测写入压缩率与成块策略；需调整成块参数时先做影子测量再改 `write.blockTargetPoints` / `blockMinPoints` |

生产实例 2026-12-15 磁盘快照：`/home/ss-rtdb` 约 4.0 GB（其中 `discarded-wal-20261212` 归档约 3.0 GB 未删除），`/` 59 GB 已用 76%、剩余约 14 GB；6 个活跃系统库当日写入约 206.8 MB。注意 `retentionDays:0` 表示永久保留（每小时保留扫描只清理超过配置保留期的日目录），容量规划必须依赖上述基线告警。

Prometheus 告警规则示例：

```yaml
groups:
  - name: ss-rtdb-disk
    rules:
      - alert: RtdbDiskWarning
        expr: rtdb_disk_state == 1
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "ss-rtdb disk usage crossed the warning threshold"
      - alert: RtdbDiskCritical
        expr: rtdb_disk_state == 2
        for: 1m
        labels: { severity: critical }
        annotations:
          summary: "ss-rtdb disk usage crossed the critical threshold"
      - alert: RtdbDiskMetricsUnavailable
        expr: rtdb_disk_state == 3
        for: 10m
        labels: { severity: warning }
        annotations:
          summary: "ss-rtdb cannot measure the monitored disk path"
      - alert: RtdbWalSafePointStalled
        expr: min_over_time(rtdb_wal_outstanding_batches[10m]) > 0
        for: 5m
        labels: { severity: warning }
        annotations:
          summary: "ss-rtdb WAL outstanding batches never returned to 0"
```

## 10. 容量估算与调优

| 目标 | 调节项 |
| ---- | ------ |
| 更少更大的文件（压缩更好） | ↑ `write.blockTargetPoints`（4 096…65 536） |
| 稀疏指标下降低写入延迟 | ↓ `write.blockTargetPoints`，↑ `write.flushIntervalMs` |
| 限制文件大小以便备份 / rsync | ↓ `storage.segment.maxBytes`（16 MiB…4 GiB） |
| 热点查询性能 | ↑ `cache.blocks`（16…4 096） |
| 持久性与吞吐的取舍 | `write.fsyncPolicy: 'wal'`（安全）vs `'none'`（快，交给操作系统刷盘） |
| 突发时的内存上限 | `write.maxBufferBytes`、`write.maxPendingPoints`（返回 `429` 而不是 OOM） |
| 查询的内存上界 | 查询原语按**块簇**流式扫描：`count exact` / 聚合 / `queryAt` / 任意方向的 `range`，内存随命中块簇与聚合窗口数增长，与命中点数无关（2026-10-18 起生效） |
| 段索引缓存的内存上界 | 每段一份块索引（约 120 B/块），全局上限 40 万条（约几十 MB），满额按 LRU 淘汰；封口段解析一次后长期复用，活跃段只增量扫描新增块（2026-10-18 起生效） |
| 高写入率下的块数量 | ↑ `write.flushIntervalMs`（默认 5 s）：块数 ≈ 指标数 × 86400 / `flushIntervalMs`×1000，即每天每指标 17 280 块；块数直接决定索引大小与活跃段扫描成本，写率高时优先调大该值 |
| 高写入率下的事件循环阻塞 | 兜底刷盘按切片执行（每 2 个指标让出一次事件循环，整个 sweep 只做一次段 fsync）：20k 点/s 实测单次 sweep 阻塞由 ~210–275 ms 降至 ≤58 ms；残余尖峰 ≈ 单批写入自身成本（20k 点一批 ~40–65 ms），可通过调小客户端批大小或调大 `flushIntervalMs` 进一步平滑 |
| 定位存储开销来源 | `rtdbctl diagnose [<db>] --json` 输出每库/每日块数、平均点数每块、块头占比、段内索引占比、`.idx` 镜像占比、codec 与标志分布；只读且不加锁 |
| 关闭块级接收时间窗 | `write.receivedTime: false` 使新块不再写 16 B 接收时间窗（标志 bit3）；每块省 16 B，这些块查询不返回 `received` 字段 |
| 在保留长期趋势的同时控制历史占用 | 原始库设置较短 `retentionDays` 并开启 `rollup`，把完整 `windowMs` 窗口的 `avg`/`sum` 等聚合写入汇总库（`rollup.targetDatabase`，同步 label/unit/tags 元数据；`rollup.sourceDatabases` 留空 = 除目标库外全部库）。每个 tick 重算尾部 `rollup.lookbackWindows` 个完整窗口并依赖幂等重复写入，无需检查点文件；汇总点按普通 f64 v1 块存储 |
| 历史小块重封（提升压缩率） | 停止服务后运行 `rtdbctl reblock <db> [<yyyyMMdd>] [--apply]`（见 03 §2.17）：按目标块大小重写所选日的全部段（默认 `write.blockTargetPoints`，可用 `--target-points` 指定，`--format-version 2` 可升级为 v2）；WAL 非空或含回填旁路文件的日跳过；不加 `--apply` 为干跑，报告前后字节数与节省量 |

参考预算：空闲时内存占用远低于 100 MB RSS；1 万个混合周期指标保持在约 500 MB 以内。
查询侧内存与命中点数解耦（见上表），长区间查询不再随命中点数线性增长。
目标：持续写入 ≥5 万点/秒；16 384 点整块压缩比 ≥10 倍；
单指标 7 天区间查询冷态 ≈ ≤300 ms / 热态 ≤50 ms。

## 11. 两种形态之间迁移

两种形态的数据目录格式完全一致。

- **A → B**：停止嵌入方应用，然后用指向同一目录的 `dataDir` 启动 `rtdb-server`。无转换步骤。
- **B → A**：停止服务，然后在同一目录上打开 `RtdbEngine`。
- 切勿让两者同时指向同一目录（`E_DB_LOCKED`）。

## 12. 例行检查清单

```bash
# 每日
rtdbctl status
rtdbctl backup plant_a /mnt/backups/$(date +%F)

# 每周（维护窗口）
systemctl stop ss-rtdb
rtdbctl repair plant_a
rtdbctl size plant_a --by-day
systemctl start ss-rtdb

# 每季度
rtdbctl token list                 # 吊销过期令牌
rtdbctl user list                  # 清理无用账号
rtdbctl archive plant_a            # 复查冷归档
```

## 13. 下一步

- [09 — 开发者指南](./09-developer-guide.md)

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-17 | 创建中文译本；§13 下一步补 09 开发者指南链接 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 重写一致性承诺：点要么在段文件（落段后先 fsync 段文件再推进 WAL 安全点）要么在 WAL（追加即成组 fsync）；`fsyncPolicy='wal'` 下崩溃与断电均不丢点 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增 §1.1 段文件的生成与滚动规则：三种创建触发（首次写入续号 / 跨天预创建 / 容量滚动）、三条不滚动例外（空段、块不跨段即软上限、序号到顶继续追加）、封口动作与 `.idx` 重建口径 | DeepSeek-V4.1-Flash |
| 2026-10-18 | §10 容量估算补「查询的内存上界」行：查询原语按块簇流式扫描，内存与命中点数解耦（`count exact` / 聚合 / `queryAt` / 降序 `range` 不再物化全部命中点） | GLM-5.3-Flash |
| 2026-10-18 | §10 容量估算补「段索引缓存的内存上界」与「高写入率下的块数量」两行：段索引按段缓存（封口段复用 `.idx` 解析、活跃段增量扫描，全局上限 40 万条），并给出块数 ≈ 指标数 × 86400/`flushIntervalMs`×1000 的调参关系 | DeepSeek-V4.1-Flash |
| 2026-10-18 | §10 补「高写入率下的事件循环阻塞」行：兜底刷盘切片化（每 2 个指标让出事件循环、每 sweep 一次 fsync），20k 点/s 实测单次 sweep 阻塞 ~210–275 ms → ≤58 ms | DeepSeek-V4.1-Flash |
| 2026-11-07 | §1 目录树移除未实装的 `.bfill` 旁路文件、补「乱序回补」口径；§8 恢复与回补说明改为按数据日拆块 + 历史日新容量段（已封口段不重写） | Tencent Hunyuan Hy |
| 2026-10-18 | §3 备份新增按天时间段（`rtdbctl backup --from/--to`、API `startDay`/`endDay`、`manifest.json`）；§4 恢复区分替换式（整库）与合并式（时间段，范围外数据不删） | DeepSeek-V4.1-Flash |
| 2026-12-12 | §9 补充状态端点统计快照口径：指标数按首次写入代缓存、新增指标/保留/恢复后重建，`segments.bytesToday` 缓存不超过 1 秒并在写入/刷盘/保留/恢复时失效 | Tencent Hunyuan Hy |
| 2026-12-15 | §9 告警表补充 `wal.outstandingBatches` 单调增长这一判别：队首批次可能被停更指标的少量缓冲钉住（引擎自动解卡，见 11 §6.2） | DeepSeek-V4.1-Flash |
| 2026-12-15 | §9 告警表新增 `disk.usedPercent` / `disk.state`；新增 §9.1「磁盘告警与监控基线」：`monitor` 阈值（默认 70% / 80%）、`wal.outstandingBatches` 回落基线、`segments.bytesToday` 写入量基线与线上 2026-12-15 快照、Prometheus 告警规则示例 | DeepSeek-V4.1-Flash |
| 2026-12-16 | §9 / §10 更新 WAL 积压判定：停更指标连续 12 次兜底 sweep 后强制解卡，仍在增长但长期达不到 `blockMinPoints` 的指标最多保留 180 次 sweep；两条告警说明与 11 §6.2 同步 | Tencent Hunyuan Hy |
| 2026-12-17 | §9 说明 `write.backfilled` / `rtdb_write_backfilled_total` 的回补统计口径与块 / 段标志；明确进程资源指标族在 Node / Go 两侧同口径暴露 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 目录树新增 `{yyyyMMdd}.metrics`（日级指标清单侧车），说明其派生 / 可重建性质、仅非活跃日落盘及在 `metricCount` 中的作用 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 补充库级 `metrics.json` 清单：`metricCount` 快速路径、日级侧车的同操作级联、写失败只告警及 `rtdbctl metadata rebuild` 修复方式（见 03 §2.14） | Tencent Hunyuan Hy |
| 2026-12-19 | §1 更新侧车落盘规则：当天/活跃日在新 key 出现或文件缺失时写盘；元数据体只含稳定指标名，已知 key 的写入不会重写 | Tencent Hunyuan Hy |
| 2026-12-19 | §1 两级指标元数据改为 `open()` 启动严格预加载：WAL 重放条目按本地目标日分组、仅取稳定指标名合并为覆盖层刷新两级元数据（含仅有 WAL 的日期），失败降级为告警并由 `metricCount` 重试 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §1 补充 v2 库级清单的逐指标 `metricInfo`（名称 / 探测值类型 / 显示名 / 单位 / 标签）与 `GET`/`PUT /api/v1/metrics/{db}/metadata` 读写端点（见 04 §5.1）；契约指针指向 `spec/format/database-metrics-v1.md` v2.0 | Tencent Hunyuan Hy |
| 2026-12-24 | §7 / §8 / §9.1 补充磁盘满治理：WAL 追加失败回滚与中毒语义、`repair --recover-wal` 显式回收与「磁盘写满后的处理」步骤、`write.minFreeBytes` 低水位写保护、systemd 单元补 `StartLimitIntervalSec=300` / `StartLimitBurst=5` | DeepSeek-V4.1-Flash |
| 2026-12-28 | §10 调优表新增只读块级诊断命令 `rtdbctl diagnose` 与 `write.receivedTime: false`（省略块级 16 B 接收时间窗） | DeepSeek-V4.1-Flash |
| 2026-12-28 | §10 调优表新增 `rollup` 定时汇总行（原始库短保留 + 汇总库；尾部窗口幂等重算、元数据复制、f64 v1 块存储） | DeepSeek-V4.1-Flash |
| 2026-12-28 | §1 磁盘布局新增 `aliases.json`（读侧指标别名）与 `tag-index.json`（标签倒排索引派生缓存）；§6 补充 `retention.json` 前缀规则与混合过期日的离线 `compact --expire`；修正磁盘快照说明（Node/Go 均已启用每小时保留扫描） | DeepSeek-V4.1-Flash |
| 2026-12-29 | §1 封口说明补充 `.idx` 镜像仅格式 v1 写出，格式版本 2（`write.formatVersion: 2`）不写 `.idx`，封口判定改块扫描 + Footer 探测 | DeepSeek-V4.1-Flash |
| 2026-12-29 | §9.1 监控基线新增块尺寸直方图与块均点数（`rtdb_block_points` / `rtdb_block_avg_points`，Node / Go 同步） | DeepSeek-V4.1-Flash |
| 2026-12-29 | §10 调优表新增「历史小块重封（提升压缩率）」行，指向离线命令 `rtdbctl reblock`（干跑默认 / `--apply` 重写 / 跳过 WAL 非空与回填日） | DeepSeek-V4.1-Flash |
