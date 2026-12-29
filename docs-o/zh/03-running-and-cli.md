# 03 — 运行服务与 `rtdbctl` CLI

## 1. 启动服务

```bash
# 在工作区根目录（rtdb-node/）下
npm start --workspace @ss/rtdb-server

# 或直接运行
node packages/server/src/main.ts
node packages/server/src/main.ts   # 通过 RTDB_CONFIG 附加 --config
```

> **运行期配置文件。** 服务会从**工作目录**下的 `conf/rtdb-server.json` 加载配置（存在时，见
> [02 — 配置](./02-configuration.md) §2）。`bin\start-server.bat` 以仓库 / 发布包根目录作为工作目录启动，
> 因此该文件会自动生效；`npm start --workspace @ss/rtdb-server` 的工作目录是 `rtdb-node/packages/server`，
> 那里没有 `conf/`，请显式设置 `RTDB_CONFIG`，或在根目录用 `node rtdb-node/packages/server/src/main.ts` 启动。

启动日志：

```
rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

启动顺序：获取数据根锁 → 扫描日目录 → 重建缺失的 `.idx` → 重放当日 WAL →
启动刷盘定时器与保留策略定时器 → 绑定 HTTP 监听。

**停止。** 发送 `SIGINT`（Ctrl+C）或 `SIGTERM`；服务会先刷缓冲区、封存活动段、截断 WAL、
释放数据根锁再退出。不要对健康的服务使用 `SIGKILL` —— 那样最多丢失最后 ≤5 秒的 WAL，
同时还会留下一个待回收的锁。

### 交互式控制台按键

当 stdin 是终端时（`rtdb-server.exe` 窗口、`bin\start-server.bat`、或在 shell 里 `npm start`），服务会监听单键：

| 按键 | 动作 |
| ---- | ---- |
| `q`（或 `Ctrl+C`） | 安全退出 —— 与 `SIGINT` 同一条路径：停止接收请求、等待在途请求结束、刷盘并关闭引擎、释放数据根锁、以 `0` 退出 |
| `r` | 安全重启 / 重载 —— 停止监听与引擎，重新读取配置文件（`conf/rtdb-server.json` 或 `RTDB_CONFIG` 指定的文件），然后**在同一进程内**重新启动 |

- 想在不关窗口的情况下应用配置变更（端口、默认保留天数、日志级别等），按 `r` 即可。
- 重载失败（JSON 非法、端口已被占用）会打印错误并**保持进程存活**：改好文件再按 `r`，或按 `q` 退出。
- 仅在 stdin 为 TTY 时挂载按键；systemd / 重定向 stdin 场景不接管输入，仍由信号控制。
- `q` / `r` 不区分大小写；其它按键一律忽略（Ctrl+字母组合键有意忽略）。

### 首次运行令牌

当 `auth.enabled = true`（需显式开启；默认为 `false`，控制台免登录）且 `auth.token` 为空时，服务会读取 `auth.tokenFile`
（默认 `./rtdb.token`）；若不存在则生成一个 64 位十六进制令牌，以 `0600` 权限写入该文件，
并打印 `WARN` 日志指明文件路径。请立即妥善保存 —— 所有写入和查询都需要它。

```bash
cat ./rtdb.token
```

轮换令牌：删除该文件（或显式设置 `auth.token`）后重启。

### 以服务方式运行

**systemd**（`/etc/systemd/system/ss-rtdb.service`）：

```ini
[Unit]
Description=ss-rtdb server
After=network.target

[Service]
Type=simple
User=ssrtdb
WorkingDirectory=/opt/ss-rtdb/rtdb-node
Environment=RTDB_CONFIG=/etc/rtdb/rtdb.config.json
ExecStart=/usr/bin/node packages/server/src/main.ts
ExecStop=/bin/kill -TERM $MAINPID
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now ss-rtdb
journalctl -u ss-rtdb -f
```

**Windows**：可用服务包装器（NSSM 之类）运行 `node packages/server/src/main.ts`，
同样遵守 `SIGINT` / `SIGTERM` 约定。也可以使用 `rtdbctl serve`，它会自行安装 `SIGINT`
处理器并干净关闭。

---

## 2. `rtdbctl` — 命令行工具

`rtdbctl` 既能驱动一个正在运行的服务（**在线**命令，走 HTTP），也能直接操作数据目录
（**离线**命令）。离线命令需要对数据根的独占所有权，因此**请先停止服务**再运行，
否则会得到 `E_DB_LOCKED`。

### 2.1 用法

```
rtdbctl <命令> [参数] [选项]
```

| 选项 | 含义 |
| ---- | ---- |
| `--config <path>` | 配置文件路径（也可用 `RTDB_CONFIG`） |
| `--data-dir <path>` | 离线命令使用的本地数据根（也可用 `RTDB_DATA_DIR`） |
| `--url <baseUrl>` | 在线命令使用的服务基址（也可用 `RTDB_URL`） |
| `--token <token>` | 访问令牌（也可用 `RTDB_TOKEN`） |
| `--timeout <ms>` | 在线命令的单请求超时 |
| `--role <role>` | `admin` \| `write` \| `readonly` |
| `--password <pw>` | 用户口令（`user add` / `user passwd`） |
| `--label <text>` | 令牌备注（`token issue`） |
| `--ttl <ms>` | 令牌有效期（毫秒，`token issue`；省略 = 永不过期） |
| `--disabled` | 创建为禁用状态（`user add`） |
| `--json` | 输出机器可读的 JSON |
| `--by-day` | 包含按日明细（`size`） |
| `-h`，`--help` | 帮助 |
| `-v`，`--version` | 版本 |

**退出码**：`0` 成功 · `1` 运行期失败 · `2` 用法错误（参数缺失或非法）。

### 2.2 命令一览

| 命令 | 传输方式 | 说明 |
| ---- | -------- | ---- |
| `serve [--config <path>]` | 进程内 | 前台启动服务 |
| `status [--json]` | HTTP `GET /api/v1/status` | 打印运行时状态报告 |
| `metrics <db> [--prefix <p>]` | HTTP `GET /api/v1/metrics/:db` | 列出指标及其首/末时间戳 |
| `backup <db> <dir> [--from <day>] [--to <day>]` | HTTP `POST /api/v1/backup/:db` | 把某库备份到 `<dir>/<db>`；`--from`/`--to` 限定日期范围（`yyyyMMdd`，含首末） |
| `retention <db> [days]` | HTTP `PUT` / 本地读取 | 打印（不传 `days`）或设置保留策略 |
| `size <db> [--by-day]` | 离线 | 某库的磁盘占用 |
| `diagnose [<db>] [--json]` | 离线，只读 | 块级存储诊断（段 / 块 / 平均点数每块 / 块头 / 索引 / codec 与标志分布）；只读 `.seg`/`.idx`，不加锁，可在服务运行时执行 |
| `repair <db> [<yyyyMMdd>] [--recover-wal]` | 离线 | 重建索引、截断损坏的块尾；`--recover-wal` 回收坏行内嵌的 WAL 记录 |
| `metadata rebuild <db> [--from <yyyyMMdd>] [--to <yyyyMMdd>]` | 离线 | 重建日级与库级指标清单（派生缓存） |
| `alias <db> [<old> <new>] [--remove <old>]` | 离线 | 列出 / 设置 / 删除 `aliases.json` 中的指标别名（读侧类型迁移）；设置与删除须停服 |
| `compact <db> [<yyyyMMdd>] [--expire]` | 离线 | 规划（默认干跑）或执行按前缀保留的细粒度段压缩；须停服 |
| `reblock <db> [<yyyyMMdd>] [--apply] [--target-points <n>] [--format-version <1\|2>]` | 离线 | 规划（默认干跑）或执行按日重封块（按目标块大小重新切块/编码并替换段）；须停服 |
| `restore <db> <dir>` | 离线 | 从 `<dir>/<db>` 恢复某库 |
| `restore <db> --archive <yyyyMMdd>` | 离线 | 恢复某个已归档日 |
| `archive <db> [<yyyyMMdd>]` | 离线 | 归档某日（不传日期 = 列出归档） |
| `user add\|list\|remove\|passwd` | HTTP `/api/v1/admin/users` | 用户管理（需 `admin` 权限域） |
| `token issue\|list\|revoke` | HTTP `/api/v1/admin/tokens` | API 令牌管理（需 `admin` 权限域） |

### 2.3 `serve`

```bash
rtdbctl serve --config ./rtdb.config.json
# rtdbctl serve: listening on http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

使用与其他子命令完全一致的配置解析，在 **CLI 进程内部**启动 `RtdbServer`，
然后等待 `SIGINT` / `SIGTERM` 以优雅关闭。

### 2.4 `status`

```bash
rtdbctl status
rtdbctl status --json
```

```
uptimeMs: 12,345
databases: 2
metrics: 1,204
cpu.percent: 12.50 %
cpu.systemPercent: 1.56 %
memory.rssMb: 96.40 MiB
memory.systemPercent: 1.18 %
memory.heapPercent: 45.39 %
write.pointsPerSec: 51,230
write.buffered: 0
write.duplicates: 13
write.backfilled: 0
write.qualityDropped: 0
write.tagsIgnored: 0
wal.pendingBytes: 0 B
wal.outstandingBatches: 0
segments.openFiles: 3
cache.blocks: 256
disk.path: /home/ss-rtdb/rtdb-data
disk.usedPercent: 78.8 %
disk.state: warning
```

`cpu.percent` 是**单核**百分比（多核满载可超过 100），`cpu.systemPercent` 是占整机 CPU 的比例；
`memory.rssMb` 为常驻内存，`memory.systemPercent` = RSS / 主机总内存，`memory.heapPercent` = 堆已用 / 堆总量。
`write.backfilled` 是本会话判定为乱序回补的接受点数（时间戳早于该指标会话高水位线，定义见
[04 — HTTP API](./04-http-api.md) §8）。`disk.*` 是监控路径的容量状态，路径不可测时统一显示 `-`。
Node 与 Go 两套 `rtdbctl` 的文本输出字段与顺序一致。

`--json` 形式输出完整报告，还包括 `wal.pendingPoints`、`wal.lastFsyncMs`、
`segments.bytesToday`、`cpu.userMs`/`cpu.systemMs`、`memory.heapTotalMb`/`systemTotalMb`、
`cache.blockHitRate`、`cache.heapUsedMb`、`gc.*` 以及 `query.p50/p95/p99/maxMs`。

### 2.5 `metrics`

```bash
rtdbctl metrics plant_a
rtdbctl metrics plant_a --prefix station01 --json
```

```
Metric                        First                 Last
----------------------------  --------------------  --------------------
station01.powerMeter.kwh      2026-10-17 09:00:00   2026-10-17 09:05:00
station01.powerMeter.voltage  2026-10-17 09:00:00   2026-10-17 09:05:00
2 metric(s)
```

### 2.6 `backup`

```bash
# 整库
rtdbctl backup plant_a /mnt/backups

# 只备份 2026-09 全月（含首末两天）
rtdbctl backup plant_a /mnt/backups/2026-09 --from 20260901 --to 20260930
```

把整个数据库目录复制到 `/mnt/backups/plant_a`，并报告 `mode` / `files` / `totalBytes`。
该操作复制的是**已封存**数据加上当日活动段；由于已封存的段不可变，
因此无需停服即可得到一致的副本。

带 `--from` / `--to` 时只复制范围内的日目录（外加库级 `retention.json`），并在备份目录写入
`manifest.json`；输出中的 `mode` 为 `range`，`days` 给出实际范围。此类备份在 `restore` 时**按天合并**，
范围外的日目录不会被删除（详见 [08 — 运维](./08-operations.md) §3、§4）。

### 2.7 `restore`

```bash
# 整库恢复（必须停服）
rtdbctl restore plant_a /mnt/backups

# 恢复单个归档日
rtdbctl restore plant_a --archive 20261015
```

恢复是**替换式拷贝**：目标数据库目录会被备份内容替换，然后重新执行该库的启动恢复与 WAL 重放。

### 2.8 `archive`

```bash
rtdbctl archive plant_a            # 列出现有归档
rtdbctl archive plant_a 20261015   # 把该日打包为 {dataDir}/archive/plant_a/20261015.tar.gz
```

### 2.9 `retention`

```bash
rtdbctl retention plant_a          # 读取生效的保留天数
rtdbctl retention plant_a 90       # 设为 90 天（通过服务在线设置）
rtdbctl retention plant_a 0        # 永久保留
```

读取是离线操作（读 `{dataDir}/{db}/retention.json`）；**设置**是在线调用，需要服务处于运行状态。
未设置时输出：`retentionDays: (not set; the global default applies)`（未设置，沿用全局默认）。

### 2.10 `size`

```bash
rtdbctl size plant_a --by-day
rtdbctl size plant_a --json
```

```
database: plant_a
directory: /var/lib/ss-rtdb/plant_a
files: 42
size: 1.8 GiB (1932735283 bytes)
retentionDays: 90

Day         Files  Size
----------  -----  -------
20261015       12  512 MiB
20261016       14  540 MiB
20261017       16  610 MiB
```

`--json --by-day` 时，每个 `days[]` 条目还包含 `files` 数组，元素为
`{"name","bytes"}`：`name` 是相对日目录的路径（嵌套文件用 `/` 分隔），数组按名称排序；
上面的文本表格仍只显示按天汇总。

### 2.11 `repair`

```bash
rtdbctl repair plant_a             # 整库
rtdbctl repair plant_a 20261017    # 仅某日
rtdbctl repair plant_a --recover-wal   # 额外回收坏行内嵌的完整 WAL 记录
```

幂等的离线维护：截断半写的块尾（CRC 校验失败）、从 `.seg` 文件重建 `.idx` 镜像、
重放或丢弃 WAL 尾部。可安全重复执行。报告项包括 `truncatedSegments`、`rebuiltIndexes`、
`replayedWalEntries`、`discardedWalTailBytes`。

默认严格模式遇到 WAL 中间坏行会返回 `E_CORRUPT_SEGMENT`（错误信息提示使用 `--recover-wal`），
不会静默丢数据。显式加 `--recover-wal` 时逐行扫描坏行，把其中能完整解析的合法记录
（包括多条记录粘连、或前后带残片）重新编码保留，无法归属的字节丢弃，并在报告
`recoveredWalEntries` / `discardedCorruptWalBytes` 中给出数量；文件以原子重写方式落盘，
重复执行幂等（契约见 `spec/format/walfile-v1.md` §4.1）。

### 2.12 `user`

```bash
rtdbctl user add alice --password 'S3cret!' --role write
rtdbctl user add bob   --password 'S3cret!' --role readonly --disabled
rtdbctl user list
rtdbctl user passwd alice --password 'N3wSecret!'
rtdbctl user remove bob
```

`user add` 的默认角色是 `write`。口令只以 scrypt 哈希保存；API 永不返回口令相关内容。
所有 `user` 子命令都需要 **admin** 凭据。

### 2.13 `token`

```bash
rtdbctl token issue alice --label 'collector-01' --ttl 2592000000
rtdbctl token list
rtdbctl token revoke 7f3c9a1e...
```

明文令牌**只在签发时显示一次**（`token: …`），服务端只保存其哈希。`token issue` 的角色默认取
所属用户的角色（用户不存在时为 `write`），省略 `--ttl` 表示永不过期。`token list` 会显示状态列：
`active` / `revoked` / `expired`。

### 2.14 `metadata rebuild`

```bash
rtdbctl metadata rebuild plant_a
rtdbctl metadata rebuild plant_a --from 20261201 --to 20261219
```

离线重建派生指标清单：日级 `{yyyyMMdd}/{yyyyMMdd}.metrics` 侧车与库级 `{database}/metrics.json` 并集。
`--from` / `--to`（`yyyyMMdd`，含首末）范围内的日强制从段文件重建，范围外的日仅在侧车失效时重建；
当天与活跃段所在日同样落盘，并合并缓冲中的新 key。与 `repair` 一样必须在服务停止后执行。`--json` 输出
`database`、`startDay` / `endDay`（数值或 `null`）、`rebuiltDays`（升序）与 `metricCount`。格式契约见
`spec/format/day-metrics-v1.md` 与 `spec/format/database-metrics-v1.md`，运维背景见 08 §1。

### 2.15 `alias`

```bash
rtdbctl alias plant_a                              # 列出别名（只读，不加锁）
rtdbctl alias plant_a old.metric new.metric        # 设置 old.metric -> new.metric
rtdbctl alias plant_a --remove old.metric          # 删除一条映射
rtdbctl alias plant_a --json                       # 机器可读载荷
```

指标别名用于读侧类型迁移：新类型写入新指标名，旧名通过别名在读时重定向到目标指标，段文件不改写。
设置与删除会获取数据根锁（须停服，否则返回 `E_DB_LOCKED`），并拒绝环与自映射（`E_INVALID_POINT`）；
映射文件位于 `{dataDir}/{db}/aliases.json`（格式见 `spec/format/files-v1.md` §8.2）。列表只读取该文件、不加锁。
运行中的服务按库缓存别名表，离线修改后需重启服务生效。`--json` 输出：列表为 `{"database",
"aliases"}`，设置为 `{"database", "old", "new", "aliases"}`，`--remove` 为 `{"database",
"old", "removed", "aliases"}`。

### 2.16 `compact`

```bash
rtdbctl compact plant_a                 # 干跑：只统计计划丢弃量，不改文件
rtdbctl compact plant_a 20261220        # 仅针对单个 yyyyMMdd 日的干跑
rtdbctl compact plant_a --expire        # 真正重写段 / 删除整日
```

离线细粒度保留压缩。在线保留扫描只有在**当日全部指标均已过期**时才能整日删除目录；`compact` 处理混合日：
逐个段重写，只丢弃生效保留天数（最长匹配的 `retention.json` `prefixes` 规则，否则库级 `retentionDays`，
否则全局默认）在该日已过期的指标块。保留块按原字节复制，重算段头标志、Footer CRC 与索引区并原子替换
`.seg` / `.idx`；段内无剩余块则删除该段，日目录无剩余段则整日删除并列入 `deletedDays`。WAL 非空的日
直接跳过（`skippedDays`），避免丢失尚未刷盘的已接收点。干跑与落盘都会获取数据根锁。`--json` 输出
`{"database", "expire", "dryRun", "dateNumber", "scannedDays", "rewrittenSegments",
"deletedSegments", "droppedBlocks", "droppedPoints", "deletedDays", "skippedDays", "freedBytes"}`
（未限定日期时 `dateNumber` 为 `null`，日列表升序）。

### 2.17 `reblock`

```bash
rtdbctl reblock plant_a                           # 干跑：统计重封块后的输出字节，不改文件
rtdbctl reblock plant_a 20261220                  # 仅针对单个 yyyyMMdd 日的干跑
rtdbctl reblock plant_a --apply                   # 真正重写日段（目标块大小取默认 16 384）
rtdbctl reblock plant_a --apply --target-points 4096 --format-version 2
```

离线按日重封块。读出所选日目录下全部段的点（逐块校验 CRC、合并并按时间戳排序去重，与查询读路径一致），
按 `--target-points`（缺省为 `write.blockTargetPoints`，钳制 4096..65536）切块后经正常写入编码路径
重新编码（`--format-version` 缺省保留该日源段版本，多版本取较高者），写入库目录下的隐藏临时目录并在
同一卷内替换该日段：旧 `.seg` / `.idx` 先改名为 `.reblock-old` 备份，新段换入失败时回滚，成功后删除备份
并刷新派生指标元数据。重封块省略 16 B 接收时间窗并清除块回填标志（点按时间戳重新排序）。WAL 非空的日
以及含保留回填侧车 `yyyyMMdd.bfill.seg` 的日直接跳过（`skippedDays`）。干跑同样执行编码以得到精确的
输出字节统计，但只写临时目录并在结束时删除，不改数据根任何文件；干跑与落盘都会获取数据根锁。
`--json` 输出 `{"database", "dryRun", "dateNumber", "targetPoints", "scannedDays", "rewrittenDays",
"skippedDays", "scannedSegments", "scannedBlocks", "scannedPoints", "writtenSegments", "writtenBlocks",
"beforeBytes", "afterBytes", "savedBytes"}`（未限定日期时 `dateNumber` 为 `null`，日列表升序）。

### 使用私有部署配置上传发布包

`bin\upload-rtdb.bat` 构建发布包并通过 SCP 上传 zip 与 `.sha256`。除命令行参数与 `RTDB_DEPLOY_*`
环境变量外，脚本还会读取 `release/private/deploy.conf.json`（已被 git 忽略，结构与 ss-v7 部署配置一致）
中的 `server.host|port|username|password`、`deploy.remoteRoot` 与 `release.tag|backend|targetOs|arch`；
显式参数优先于配置文件。未提供 `--key` 时，`server.password` 由 `bin\lib\ssh-askpass.bat` 交给
OpenSSH，不会打印，也不会写入私有配置以外的位置。该目录必须保持不入库。生成的 `.sha256`
使用 LF 行尾，便于在 Linux 上执行 `sha256sum -c`；zip 由 Windows `tar.exe`（bsdtar）生成，条目使用
`/` 相对路径分隔符，可在 Linux 直接解压。

加 `--restart` 时脚本会把服务真正更新掉，分两种模式：

- **内置安装器（默认）**：把 `bin\lib\remote-install.sh` 传到 `--dest` 目录，再通过 SSH 执行
  `sh remote-install.sh <zip> <install-root>`。安装器依次：停服务（systemd 单元，缺省 `ss-rtdb`，
  无该单元时退回 `pkill`）→ 解包到 `<install-root>/releases/<version>`（`<version>` 取自包内
  `VERSION.json`）→ 备份并同步 `<install-root>/admin/dist` → 切换 `<install-root>/current` 软链 →
  启动 → 轮询 `/api/v1/status`，直到 `build.version` 等于新版本（默认最长等 180 秒，可用环境变量
  `RTDB_WAIT` 调整；大库启动需恢复段与重放 WAL，常见 30–60 秒）。**同名 tag 重发即覆盖安装**：
  替换 release 目录前先停服务，因此不会触发 `ETXTBSY`（运行中的二进制被覆写）；版本校验失败会
  先停掉仍在启动的新实例，再自动回滚到切换前的 release 并重新启动（避免旧软链下残留新进程）。
  旧 release 目录保留，可直接 `ln -sfn` 回切。安装根目录
  缺省 `/home/ss-rtdb`，可用 `--install-root=<dir>`、`RTDB_DEPLOY_INSTALL_ROOT` 或私有配置的
  `deploy.installRoot` 指定；安装器从不触碰 `conf/` 与 `rtdb-data/`。
- **自定义命令**：设置了 `RTDB_DEPLOY_RESTART_CMD` 时改为执行该命令，适用于不使用
  `releases/current` 布局的服务器。

---

## 3. 典型运维流程

```bash
# 1. 检查健康与负载（无需凭据）
curl http://127.0.0.1:6180/healthz
rtdbctl status

# 2. 创建最小权限的写入账号
rtdbctl user add collector --password "$COLLECTOR_PW" --role write
rtdbctl token issue collector --label 'edge-gateway-1'

# 3. 每日备份（服务保持运行）
rtdbctl backup plant_a /mnt/backups/$(date +%F)

# 4. 每周维护窗口：停服 → 修复 + 统计 → 启动
systemctl stop ss-rtdb
rtdbctl repair plant_a
rtdbctl size plant_a --by-day
systemctl start ss-rtdb
```

## 4. 下一步

- [04 — HTTP API](./04-http-api.md) —— 所有在线命令背后的接口契约。
- [08 — 运维与维护](./08-operations.md) —— 备份策略、保留策略、监控。

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-17 | 创建中文译本 | DeepSeek-V4.1-Flash |
| 2026-10-17 | §1 补充运行期配置文件 `conf/rtdb-server.json`（相对工作目录）及两种启动方式的差异 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增「交互式控制台按键」：`q` 安全退出、`r` 安全重启（就地重读配置），仅 TTY 生效 | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2.2 命令表与 §2.6 `backup` 新增 `--from` / `--to` 时间段参数（只复制范围内日目录、写 `manifest.json`、还原时按天合并） | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2.4 `status` 输出新增 `cpu.percent`、`cpu.systemPercent`、`memory.rssMb`、`memory.systemPercent`、`memory.heapPercent`，并补充单核百分比与整机占比的口径说明 | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2.4 `status` 输出新增 `write.qualityDropped`（质量落盘策略丢弃的点数） | DeepSeek-V4.1-Flash |
| 2026-12-05 | 仓库结构升级为双运行时布局：Node 工作区由 `src/` 迁至 `rtdb-node/`，Web 控制台由 `packages/admin` 独立为 `rtdb-web/` 工程（自带 `package.json`、锁文件与构建）；相关命令与路径同步更新 | DeepSeek-V4.1-Flash |
| 2026-12-06 | 「首次运行令牌」改为显式开启 `auth.enabled = true` 才适用（默认关闭、控制台免登录） | Tencent Hunyuan Hy |
| 2026-12-12 | §2.10 说明 `size --by-day --json` 的 `days[].files[]` 新增每个文件的相对名称与字节大小 | Tencent Hunyuan Hy |
| 2026-12-12 | §2 说明 `bin\upload-rtdb.bat` 的 gitignore 私有部署配置回退与 `ssh-askpass` 口令传递方式 | Tencent Hunyuan Hy |
| 2026-12-12 | 修正 `.sha256` 行尾为 LF，避免 Linux `sha256sum -c` 将 CR 计入文件名 | Tencent Hunyuan Hy |
| 2026-12-12 | 发布 zip 改用 Windows `tar.exe` 生成，条目使用 `/` 路径分隔符，避免 Linux 解压出反斜杠文件名 | Tencent Hunyuan Hy |
| 2026-12-12 | 修正优雅退出：`SIGINT`/`SIGTERM` 关闭监听返回 wrapped `net.ErrClosed` 时按成功退出（原 systemd 会记为 failed） | DeepSeek-V4.1-Flash |
| 2026-12-14 | §2 新增 `--restart` 两种模式：默认走内置安装器 `bin/lib/remote-install.sh`（停服→换 release→同步控制台→切软链→启动→版本校验，失败回滚，同名 tag 覆盖安装），设置 `RTDB_DEPLOY_RESTART_CMD` 时改用自定义命令；新增 `--install-root` / `RTDB_DEPLOY_INSTALL_ROOT` | DeepSeek-V4.1-Flash |
| 2026-12-17 | §2.4 `status` 输出新增 `write.backfilled` 与 `disk.*` 行并说明口径；Go `rtdbctl status` 文本输出补齐 `cpu.*` / `memory.*` / `segments.openFiles` / `cache.blocks`，与 Node 输出字段及顺序一致 | DeepSeek-V4.1-Flash |
| 2026-12-17 | §2 `--restart` 内置安装器：版本校验等待默认值由 30 秒改为 180 秒（`RTDB_WAIT` 可调，覆盖大库启动 30–60 秒场景）；回滚前先停止仍在启动的新实例再切回旧 release，避免旧软链下残留新进程 | DeepSeek-V4.1-Flash |
| 2026-12-19 | §2 命令表与新增 §2.14 登记离线子命令 `metadata rebuild <db> [--from/--to]`（日级 + 库级指标清单、`--json` 载荷、须停服执行）；修正 08 §1 对该小节的交叉引用 | Tencent Hunyuan Hy |
| 2026-12-19 | §2.14 改为当天与活跃日同样落盘，并合并缓冲中的新 key | Tencent Hunyuan Hy |
| 2026-12-24 | §2.2 命令表与 §2.11 `repair` 登记 `--recover-wal` 布尔开关（显式离线回收 WAL 坏行内嵌的完整记录、原子重写、幂等，报告新增 `recoveredWalEntries` / `discardedCorruptWalBytes`；默认仍严格返回 `E_CORRUPT_SEGMENT`） | DeepSeek-V4.1-Flash |
| 2026-12-28 | §2.2 命令表新增只读离线子命令 `diagnose [<db>] [--json]`（块级存储诊断汇总；无需数据根锁） | DeepSeek-V4.1-Flash |
| 2026-12-28 | §2.2 命令表与新增 §2.15 / §2.16 登记离线子命令 `alias`（列出 / 设置 / 删除指标别名）与 `compact`（干跑 / `--expire` 按前缀保留重写段），含锁规则与 `--json` 载荷 | DeepSeek-V4.1-Flash |
| 2026-12-29 | §2.2 命令表与新增 §2.17 登记离线子命令 `reblock`（默认干跑 / `--apply` / `--target-points` / `--format-version`，日段重封块、跳过 WAL 非空与回填侧车日、备份回滚、`--json` 载荷） | DeepSeek-V4.1-Flash |
