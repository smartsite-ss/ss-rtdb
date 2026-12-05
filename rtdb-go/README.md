# rtdb-go（Go 运行时）

> 状态：**G1a + G1b + G2 完成（引擎 / 查询 / 运维 / HTTP 服务 / Influx 兼容 / CLI / Go SDK）**（2026-12-05）· 仅标准库 · `CGO_ENABLED=0` · 无第三方依赖
>
> 本目录是 ss-rtdb 的 Go 实现对等运行时。已落地「读」的全部编码器与段/WAL 解析，「写」的段编码与落盘、
> 追加式段写入器、WAL 追加与安全点截断、数据根锁、启动恢复（半块截断 + `.idx` 重建 + WAL 半行修复）、
> 引擎装配（整批校验 / 类型锁定 / 双水位背压 / 按日成块 / 批次台账）、查询四原语与 `queryAt`
> （块索引快照 + 解码块 LRU + 合并游标 + 流式聚合）、运维命令（`DatabaseStats` / `Stats` / `RunRetention` /
> `Backup` / `Restore`）、scrypt 口令哈希、HTTP 服务（原生全路由 + 鉴权 + 静态托管 + Prometheus + Influx 兼容面）、
> `rtdbctl` CLI（13 项子命令 + Go SDK 复用）与 Go SDK（`demo/client-go/`）；所有链路都用 `spec/fixtures/` 与
> 本目录的 Go 生成样本双向对拍，跨运行时一致性用例见仓库根 `conformance/`。

---

## 1. 目录

```
rtdb-go/
├── go.mod                      # module smartsite.top/ss-rtdb/rtdb-go（无 require）
├── internal/
│   └── atomicfile/             # tmp + fsync + rename（含目录 fsync，Windows 上尽力而为）
├── rtdbcore/
│   ├── engine.go               # Engine：Open/Close/WriteBatch/ListDatabases/ListMetrics/HasMetric/SetRetention
│   ├── writer.go               # 每库写路径：整批校验、类型锁定、双水位背压、按日成块
│   ├── aliases.go              # 根包公开别名（Point / Value / 结果类型 / 上限常量）
│   ├── options.go              # 引擎选项：默认值、钳位（与 spec engineClamps 对账）、枚举校验
│   ├── types/                  # Value / Point / WritePoint / 查询结果 / MetricSummary / 上限常量
│   ├── errors/                 # 错误码（与 spec/http/errors.json 对账）、*Error 与 HTTP 状态映射
│   ├── codec/                  # 值/时间戳编解码（codecId 0/1/2/4/5/6/7）
│   │   ├── varint.go           # LEB128 + ZigZag
│   │   ├── bitstream.go        # MSB-first 位流
│   │   ├── timestamp.go        # 时间戳 DoD（编码 + 解码）
│   │   ├── gorilla.go          # f64 Gorilla XOR（编码 + 解码）
│   │   ├── int64.go            # i64 delta、bool RLE（编码 + 解码）
│   │   ├── string.go           # 字符串字典/直存（编码 + 解码）
│   │   ├── raw.go              # codecId 0、zlib 解包、值类型分发
│   │   ├── registry.go         # 写入侧自动选择（专用 → zlib → raw）
│   │   ├── codec_test.go       # 黄金样本对拍
│   │   └── registry_test.go    # 选择结果与 zlib 包装对拍
│   ├── format/
│   │   ├── constants.go        # 格式常量（与 spec/format/constants.json 一致）
│   │   ├── date.go             # 本地时区 yyyyMMdd 与时间戳互转
│   │   ├── segment.go          # Header/BlockHeader/Footer/索引区/块解码 + 块头前缀解析
│   │   ├── encode.go           # Header/BlockHeader/Footer/索引区编码
│   │   ├── wal.go              # JSONL WAL 解析与半行处理
│   │   ├── format_test.go      # 段/WAL/认证文件样本对拍 + 损坏检测
│   │   └── blockheader_test.go # 前缀解析与整块解析的一致性
│   ├── store/
│   │   ├── writer.go           # 整段写入（滚动、tmp+fsync+rename、拒绝覆盖）
│   │   ├── encode.go           # 单块编码导出 + 库名校验
│   │   ├── appender.go         # 追加式段写入器（续写未封口段、滚动、封口、`.idx`）
│   │   ├── scan.go             # 块索引扫描（封口段读 `.idx`，未封口段扫块头）
│   │   ├── writer_test.go      # 夹具逐字节复现、滚动、校验
│   │   ├── appender_test.go    # 追加/续写/跨日/滚动/与整段写入逐字节一致
│   │   ├── golden_test.go      # 生成 testdata/go-written.json
│   │   └── testdata/
│   │       └── go-written.json # Go 写出的段 + `.idx`，供 Node 解码对拍
│   ├── wal/
│   │   ├── wal.go              # 追加、批次台账、安全点截断、接管批次 0
│   │   ├── read.go             # 完整行解析、尾部半行、原子前缀重写
│   │   ├── wal_test.go         # 行格式、跨午夜、安全点、半行、坏行
│   │   ├── golden_test.go      # 生成 testdata/go-written.json
│   │   └── testdata/
│   │       └── go-written.json # Go 写出的 WAL，供 Node 解析对拍
│   ├── lock/
│   │   ├── lock.go             # O_EXCL + pid/acquiredAt，活主拒绝、陈旧锁回收
│   │   ├── lock_unix.go        # kill(pid, 0) 存活判定
│   │   ├── lock_windows.go     # OpenProcess + GetExitCodeProcess 存活判定
│   │   └── lock_test.go        # 抢锁、同进程互斥、陈旧锁、夹具文档
│   └── recovery/
│       ├── recovery.go         # 段体检 / 半块截断 / `.idx` 重建 / WAL 半行修复
│       └── recovery_test.go    # 健康目录、缺镜像、尾部垃圾、末块 CRC、标尺夹具
└── rtdbserver/
    ├── auth/
    │   ├── scrypt.go           # RFC 7914 scrypt + `scrypt$N$r$p$salt$hash`
    │   ├── store.go            # UserStore / TokenStore（rtdb-users.json / rtdb-tokens.json 读写）
    │   ├── scrypt_test.go      # RFC 向量、用户夹具、参数校验
    │   ├── store_test.go       # 用户/令牌生命周期与 spec/fixtures/files 黄金样本对拍
    │   ├── golden_test.go      # 生成 testdata/go-hash.json
    │   └── testdata/
    │       └── go-hash.json    # Go 生成的口令哈希，供 Node 校验
    ├── config/                 # rtdb-server.json 加载（schema 键 / 默认值 / 钳位 / 环境变量 / 语义校验）
    ├── protocol/               # JSON 与行协议编解码、错误体 + HTTP 状态映射（spec/http 对账）
    ├── server/                 # 原生 /api/v1/* 全路由 + 鉴权 + CORS + 静态托管 + Prometheus + /api/docs
    └── compat/                 # Influx 兼容面：/ping、三代写端点、gzip、InfluxQL 只读子集、501 拒绝集
```

Go SDK 已移出本模块，位于仓库根 `demo/client-go/`（独立模块 `smartsite.top/ss-rtdb/demo/client-go`，仅标准库）；
本模块通过 `require` + `replace ../demo/client-go` 引用它，`go test ./...` 仍覆盖 `rtdbctl` 的远端命令。
另外还有 `internal/cli` + `cmd/rtdbctl`（`rtdbctl` 命令行）与 `conformance/`（目录驱动的跨运行时一致性测试，消费仓库根 `conformance/format/cases.json`）。

## 2. 命令

```bash
cd rtdb-go
go vet ./...
go test ./...                                    # 读取 spec/fixtures + 本地 testdata，不需要 Node 在运行
go test ./... -run TestSegmentFixture -v
go test ./conformance/                           # 目录驱动的跨运行时一致性用例（conformance/format/cases.json）
RTDB_GO_UPDATE_GOLDEN=1 go test ./...            # 重新生成段、WAL、口令哈希三个 testdata 样本
go run ./cmd/rtdbctl --version                   # rtdbctl（CLI）；子命令契约见 spec/cli/commands.md
```

Go SDK 是独立模块，需单独测试（仅标准库、无外部依赖）：

```bash
cd demo/client-go
go vet ./... && go test ./...
```

跨运行时门禁（在 `rtdb-node/` 下执行，读取本目录的 Go 生成样本）：

```bash
cd ../rtdb-node
npm run check:go-fixtures    # Go 写段 → Node 解码逐点一致；Go 写 WAL → Node 逐行解析；Node 校验 Go 的 scrypt 哈希
```

一致性双端运行器（仓库根，Node + Go 两半一起跑）：

```bash
node conformance/run.mjs
```

依赖策略（与设计文档 §2 一致）：`go.mod` 不含 `require`；只用 `encoding/*`、`hash/crc32`、`compress/zlib`、
`crypto/{hmac,rand,sha256,subtle}`、`math/bits` 等标准库。`go vet` 与 CI 的 `go list -deps` 检查应保持零第三方包。

## 3. 已验证的行为

| 验证项 | 证据 |
| ------ | ---- |
| 确定性编解码**逐字节**一致 | `codec` 测试对 6 个样本先解码再编码，`payloadHex` 完全相等（zlib 样本仅解码） |
| 自动 codec 选择 | 5 个夹具块的选中 codecId 与 Node 一致（i64 块因 deflate 输出较大改选 5，属契约允许） |
| 时间戳 DoD 往返 | `codec/timestamps-dod.json` 编解码一致 |
| 段结构解析 | Header/Block/Footer/索引区字段与 `segment/basic.json` 的元数据逐项相等 |
| 段内索引 = `.idx` 镜像 | 段内 `indexOffset..EOF` 的十六进制与 `indexHex` 完全相同 |
| 块解码 | 5 个块（含质量数组、接收时间窗、zlib 包装块）解出 19 个点，与 `expectedPoints` 一致 |
| 块 CRC 校验 | 翻转值载荷 1 bit 后 `ParseSegment` 必须失败 |
| **段写入逐字节复现** | `BuildSegmentBytes` 重写 `segment/basic.json`：4 个确定性 codec 块与参考字节**完全相同**，zlib 块解码后逐点一致；Header 日期/创建时间与 `flags bit0` 一致 |
| 段写入落盘语义 | `WriteSegments` 按 `MaxBytes` 滚动（序号连续）、先写 `.idx` 再写 `.seg`（tmp + fsync + rename）、已存在段拒绝覆盖、非法选项报错 |
| 跨运行时（Go 写 → Node 读） | `npm run check:go-fixtures` 解出 16 个点（f64 + 接收窗、i64 ±2^53、bool + 质量位、UTF-8 字符串），时间戳/值/质量全部一致 |
| WAL 行格式 | 五种值形态（f64 / bool / string / i64 + `vt` / 非零 `q`）逐字节匹配参考行格式；`spec/fixtures/wal/basic.json` 的 5 行解析结果与 `expectedEntries` 一致 |
| WAL 半行与安全点 | 尾部无换行的半行被报告并由 `RepairTail` 截断；完成批次前缀释放、未完成批次保留；清空用路径截断、保留前缀用原子重写 |
| WAL 跨午夜与接管 | 跨午夜批次写入两个日文件（两个区间）；重开时既有内容登记为接管批次 0，完成后可清空 |
| 数据根锁 | `O_EXCL` 抢锁、同进程第二实例与活主均返回 `E_DB_LOCKED`、陈旧锁与不可解析内容回收一次、释放幂等 |
| 启动恢复 | 健康目录零改动；缺 `.idx` 原子重建；未封口尾部垃圾截断；末块 CRC 失败丢弃该块；WAL 半行修复；二次恢复零改动 |
| 恢复兼容参考实现 | 用 `segment/basic.json`（Node 写出，含 zlib 块）搭一个数据根，`Recover` 判定为已封口、5 个块、零截断零重建 |
| 引擎选项 | 默认值与参考实现逐项相同；10 项钳位与 `spec/format/constants.json#engineClamps` 对账；越界钳位产生警告、非法枚举报错 |
| 错误码 | 21 个 `E_*` 与 `spec/http/errors.json` 全表一致 |
| scrypt 正确性 | RFC 7914 §12 三组向量（N=16/1024/16384）逐字节一致；`files/users.json` 的 `ss-rtdb` 口令验证通过 |
| scrypt 与 Node 互认 | `check:go-fixtures` 用 Node 的 `verifyPasswordHash` 接受 Go 生成的哈希，并拒绝错误口令 |
| 认证文件 | 令牌 `tokenHash` = 明文 SHA-256；用户哈希串为 `scrypt$16384$8$1$…` 形态 |
| 引擎写入与封口 | `WriteBatch` 校验 → WAL → 缓冲 → 成块 → 段追加；`Close` 后每库有已封口段与 `.idx`，WAL 被安全点清空 |
| 追加式写入 = 整段写入 | 同一个块分别经 `Appender` 与 `WriteSegments` 封口，`.seg` 与 `.idx` **逐字节相同** |
| 类型锁定与批内一致 | 同批同指标混用类型、跨批改类型均返回 `E_TYPE_MISMATCH`；非法指标名/值返回 `E_BAD_METRIC_NAME` / `E_INVALID_POINT` |
| 双水位背压与去重 | 预计点数超 `maxPendingPoints` 返回 `E_RATE_LIMITED` 且零状态变更；同批 `(metric, ts)` 只保留首次出现 |
| 质量策略 | `quality.store=good` 时 Bad 点按 `reject` 整批失败（`E_QUALITY_REJECTED`）或按 `drop` 丢弃计数 |
| 按日成块 | 跨午夜的同一批点被拆分到两个日目录、各自成块并封口；块的 timestamps 稳定升序 |
| 重启重放 | 仅写 WAL 不写段后重开引擎：指标摘要可见、`Close` 后点全部落到段、WAL 清零 |
| 元数据与保留覆盖 | `ListDatabases/ListMetrics/HasMetric` 来自启动扫描 + 写入增量；`SetRetention` 写 `retention.json`（钳位 0..3650，重启保留） |
| 错误码→HTTP | `errors.HTTPStatus` 21 条与 `spec/http/errors.json` 的 `httpStatus` 全表一致 |
| **查询四原语 + `queryAt`** | 合并游标（段优先去重）、升/降序 + limit、索引估算与精确计数、六算子窗口聚合（时间加权 `avg` 含边界外延）、`step/linear` 插值四态 + 质量合成；21 个测试覆盖段 + 缓冲混合、重启后重查、快照失效 |
| **跨运行时查询对账** | `TestQueryMatchesNodeWrittenSegmentFixture` 把 `spec/fixtures/segment/basic.json`（Node 写出的 5 块段）落成数据根，Go `QueryRange`/`QueryLast`/`QueryCount` 的输出与 `expectedPoints` 逐点一致（f64/i64/bool/string + 质量位） |
| **retention / 备份 / 恢复** | `RunRetention` 删除过期日（跳过当日 / 活跃段日 / WAL 非空日）、`ArchiveBeforeDelete` 先归档后删且归档可解包还原；`Backup` 整库与日范围（manifest）、`Restore` replace/merge 后查询结果恢复到备份内容 |
| **运维统计** | `DatabaseStats`（块计数/字节/值类型/段封口/WAL/保留策略）与 `Stats`（写入计数、缓冲、缓存字节、运行时内存、查询延迟分位、当日字节） |

## 4. 关键决策

- **单写者串行化**：每个引擎持有一把写锁（`writeMu`），所有写路径与定时 flush 串行执行；组提交、按库并行与编码池留给 G1c，正确性与字节布局不受影响。
- **`Options.WALDisabled`（零值 = 启用 WAL）**：Go 的 bool 零值无法表达「未设置」，改为显式关闭，避免 `Options{DataDir}` 静默关 WAL。
- **追加式写入复用单块编码**：`store.EncodeBlock` 是唯一编码入口，`Appender` 只负责文件布局，因此引擎产物与 `WriteSegments` 逐字节一致。
- **元数据摘要来自启动扫描 + 写入增量**：启动时对每个块做一次 41B 级块头探测拿值类型（封口段读 `.idx` 拿偏移），运行期按写入增量维护，不解码块载荷。
- **每库 `quality.json` 覆盖在 `Open` 时读取**（FMT-10）：缺省继承全局 `Options.QualityStore`，`WriteBatch`
  按库取有效策略；策略文件由调用方（或测试）写入，引擎只读不写。
- **codec 选择算法与 Node 同序**（专用 → zlib → raw，平局按此优先级），但压缩后字节依赖 deflate 实现，
  因此契约只要求确定性 codec 逐字节一致、zlib 块可互解（`spec/format/segment-v1.md` §4.2、`spec/README.md` §5）。
- **段头 `flags` bit0 跟随实际写入**：只有真正选了 codec 4 的块才置位；zlib 未被选中时不置位。
- **滚动阈值与 Node 同口径**：只比较「段头 + 块字节」（不含 Footer 与索引条目）；序号到达 999 后不再滚动，
  剩余块继续追加到该段（宁可超出软上限也不丢数据）。
- **`Integerify` 取最后一个 64 字节块的小端整数后对 N 取模**（N 为 2 的幂，等价于 `& (N-1)`）。
- **scrypt 参数上限**：`n` 必须是 2 的幂且 >1，`r*p < 2^30`，`128*N*r ≤ 64MiB`；超限一律返回错误 / 验证失败，
  不 panic，避免恶意哈希串造成内存耗尽。
- **WAL 与 Node 同语义**：一次 `Append` = 一个批次；安全点 = 最早未完成批次的起点；重开时既有内容为批次 0；
  清空走路径截断（Windows 上对追加句柄做 `ftruncate` 会失败），保留前缀走 tmp + fsync + rename 后重开句柄。
- **恢复只做「截断 + 重建」**，不删除完整 WAL 行、不自动封口遗留活跃段；WAL 完整行的释放交给安全点。
- **锁的存活判定按平台分文件**：Unix 用 `kill(pid, 0)`（EPERM 视为存活），Windows 用 `OpenProcess` +
  `GetExitCodeProcess`（拒绝访问视为存活）。

## 5. 尚未实现（按里程碑）

- **G1a（存储与运维原语层）已完成**：`format` / `codec` / `store` / `wal` / `lock` / `recovery` / `options` / `errors`。
- **G1b 已完成**：引擎装配（`Open/Close/WriteBatch`、库/指标元数据、`SetRetention`、类型导出与错误码→HTTP 映射）、
  块索引快照与解码缓存（`index/memory.go`）、查询四原语 + `queryAt`（`query.go`）、
  `stats`（计数/WAL/缓存/内存/查询分位；CPU/GC 观测未做）、`retention`（策略文件/过期计划/USTAR+gzip 归档/
  目录复制合并/体积统计）、`RunRetention` / `Backup` / `Restore`（`backup.go`）。
- **G2 已完成**：HTTP 服务（`rtdbserver/{config,protocol,server,observability,static}`：原生全路由、鉴权、
  CORS、静态托管、Prometheus、`/api/docs` 完整参考页与 `/api/docs/openapi.json` OpenAPI 3.1 文档，
  与 Node 运行时逐字节一致）、Influx 兼容面（`rtdbserver/compat`：三代写端点 +
  InfluxQL 只读子集 + 501 拒绝集）、Go SDK（`demo/client-go/`，SDKN-01..12 对等 + `StatusRaw` 透传）、
  CLI（`internal/cli` + `cmd/rtdbctl`，13 项子命令、退出码 0/1/2、`--json` 线格式、离线命令数据根锁）、
  一致性骨架（仓库根 `conformance/`：5 个格式用例 + 双端运行器 `node conformance/run.mjs`）。
- **G1c 剩余**：组提交、编码池、`stats` 的 CPU/GC 字段（当前记文档化偏差）。
- **G2 遗留**：SDKG-06 的 Node/Python × 两服务端 SDK 矩阵扩展。
- **G3/G4**：跨运行时切换加固、交叉编译、性能门禁 CI、发布包、单文件构建、`FMT-12` 回填侧车（M2）。

实现顺序与验收门禁见《rtdb-go 详细设计》§18。

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v0.1.0 | 2026-12-05 | 首版：`rtdbcore/codec`（varint、位流、DoD、Gorilla、i64 delta、bool RLE、字符串字典、raw/zlib 解包）与 `rtdbcore/format`（段头/块头/Footer/索引区/块解码、WAL 解析）落地；7 个测试用例全部通过 `spec/fixtures` 黄金样本（含字节级编码对拍、块 CRC 反例、WAL 半行） | DeepSeek-V4.1-Flash |
| v0.2.0 | 2026-12-05 | G1a 写入侧与认证原语落地：`codec.EncodeValuesAuto`（与 Node 同序选择）、`format.Encode*`（Header/BlockHeader/Footer/索引区）、`store.WriteSegments`（滚动、tmp+fsync+rename、拒绝覆盖）与 `BuildSegmentBytes`；`rtdbserver/auth` 实现 RFC 7914 scrypt 与 `scrypt$N$r$p$salt$hash` 验证。新增 `testdata/go-written.json`、`testdata/go-hash.json` 与 Node 侧门禁 `npm run check:go-fixtures`；段写入对 `segment/basic.json` 的 4 个确定性块逐字节复现，scrypt 通过 RFC 三组向量与 `files/users.json` 交叉验证 | DeepSeek-V4.1-Flash |
| v0.3.0 | 2026-12-05 | G1a 收尾：`rtdbcore/wal`（追加、批次台账、安全点截断、接管批次 0、半行修复、跨午夜双文件）、`rtdbcore/lock`（O_EXCL + 平台存活判定 + 陈旧锁回收）、`rtdbcore/recovery`（段体检 / 半块截断 / `.idx` 重建 / WAL 重放）、`rtdbcore/options.go`（默认值 + 10 项钳位 + 枚举校验）、`rtdbcore/errors`（21 个错误码，与 spec 对账）与 `internal/atomicfile`；新增 WAL 黄金样本与 Node 侧 WAL 解析门禁。测试覆盖锁竞争、跨午夜、安全点、半行、末块 CRC、参考段恢复与钳位对账 | DeepSeek-V4.1-Flash |
| v0.4.0 | 2026-12-05 | `/api/docs` 与 Node 运行时对齐：新增 `rtdbserver/server/apidocs.go`，完整移植家族/分组/端点表、配置相关可见性过滤（`compat.influx.enabled`、`admin.enabled`）、自包含 HTML（同一套 CSS 与过滤脚本）与 OpenAPI 3.1 文档（`/api/docs/openapi.json`）；两运行时页面逐字节一致、JSON 深度等价。新增 6 个 Go 测试 | DeepSeek-V4.1-Flash |
| v0.3.1 | 2026-12-05 | 状态与 §5 措辞校正：标为「G1a 存储与运维原语完成」，并把引擎装配（`Open/Close`、`writeBatch`、库/指标元数据、类型导出与错误码→HTTP 映射）明确归入 G1b 首步，与《rtdb-go 详细设计 v1.4》§18 覆盖矩阵一致；代码与测试无变化 | DeepSeek-V4.1-Flash |
| v0.4.0 | 2026-12-05 | G1b 首步「引擎装配」落地：`rtdbcore/types`（值类型 / 点 / 查询结果 / 上限常量）、`aliases.go`、`engine.go`（`Open/Close/WriteBatch/ListDatabases/ListMetrics/HasMetric/SetRetention`）、`writer.go`（整批校验 + 类型锁定 + 双水位背压 + 批内去重 + 按日成块 + 稳定排序）、`store` 追加式段写入器 `Appender` 与块索引扫描 `ScanBlockRefs`、`format.ParseBlockHeaderPrefix`、`errors.HTTPStatus/StatusOf`；`Options.WALEnabled` 改为 `WALDisabled`（零值=启用）。新增 store/engine/types/errors/format 测试，含「追加式写入与整段写入逐字节一致」；§3 补验证项、§4 补写路径决策、§5 记录 G1b 剩余 | DeepSeek-V4.1-Flash |
| v0.5.0 | 2026-12-05 | G1b 查询与运维层收尾落地：`rtdbcore/index/memory.go`（块索引快照 + 字节预算解码 LRU）、`rtdbcore/query.go`（`QueryRange/QueryLast/QueryLastMany/QueryCount/QueryAggregate/QueryAt`）、`rtdbcore/stats.go`（`DatabaseStats`/`Stats`）、`rtdbcore/backup.go`（`RunRetention`/`Backup`/`Restore`）、`rtdbcore/retention`（`retention.json`/`quality.json`、过期计划、USTAR+gzip 归档、目录复制/合并、体积统计）、`wal.Log.ReleaseDay` 与 `store.Appender.ActiveDay`；`quality.json` 覆盖接入写路径。新增 21 个查询/运维测试与 Node 写段 → Go 查询逐点对账门禁；状态行与 §5 更新为「G1a + G1b 完成」 | GLM-5.3-Flash |
| v0.6.0 | 2026-12-05 | G2 全量落地：`rtdbserver/config`（schema 对齐 + `Default()`）、`rtdbserver/auth`（UserStore/TokenStore）、`rtdbserver/protocol`（JSON/行协议 + 错误映射）、`rtdbserver/server`（原生全路由 + 鉴权 + 静态托管 + Prometheus + `/api/docs`）、`rtdbserver/compat`（Influx 三代写 + InfluxQL 只读 + 501 集）、`client`（Go SDK 全方法 + `StatusRaw`）、`internal/cli` + `cmd/rtdbctl`（13 项子命令 + 离线数据根锁命令）；新增 `conformance/` 目录驱动一致性测试（消费仓库根 `conformance/format/cases.json`）。目录树、§3 验证项、§5 剩余项同步；矩阵升至 v2.1（Go ✅ 109 / 🟡 3 / ⬜ 2） | GLM-5.3-Flash |
| v0.6.1 | 2026-12-05 | Go SDK 目录 `rtdb-go/client` 更名为 `rtdb-go/client-go`（与 `client-node` / `client-python` 命名对齐）：导入路径改为 `smartsite.top/ss-rtdb/rtdb-go/client-go`，Go 包名仍为 `client`，API 不变；`internal/cli` 引用与本文目录树同步 | DeepSeek-V4.1-Flash |
| v0.6.2 | 2026-12-05 | Go SDK 迁至仓库根 `demo/client-go/` 并成为独立模块 `smartsite.top/ss-rtdb/demo/client-go`（仅标准库、无外部依赖）；本模块 `go.mod` 增加 `require` + `replace ../demo/client-go`，`internal/cli` 导入路径同步；本文 §2 增加独立模块测试命令、§1 说明与目录描述同步 | DeepSeek-V4.1-Flash |
