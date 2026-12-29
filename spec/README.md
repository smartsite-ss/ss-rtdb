# ss-rtdb 契约层（`spec/`）

> 版本 v1.6 · 2026-12-19 · 适用实现：`rtdb-node`（参考实现 v0.1.0）、`rtdb-go`（对等实现，G1 起）
>
> 本目录是 ss-rtdb 的**语言中立契约**：磁盘字节、HTTP 字段、错误码、配置默认值、CLI 行为在此定义一次，
> 两个运行时各自实现，任何一方都**不得**另立第二套定义。
>
> 本目录只写「是什么」，不写「为什么」与「怎么实现」：设计动机、性能预算、里程碑见设计文档，
> 条目编号与交付进度见接口矩阵。文档之间冲突时，以本目录为准。

---

## 1. 权威顺序

| 顺序 | 载体 | 作用 | 冲突时 |
| ---- | ---- | ---- | ------ |
| 1 | `spec/` | 字节级与线级契约 | **以此为准**；实现向契约靠拢 |
| 2 | 《接口矩阵》 | 契约条目编号与 Node/Go 交付状态 | 编号只增不改；条目内容以本目录为准 |
| 3 | 设计文档 | 动机、取舍、实现建议、里程碑 | 与本目录冲突的段落视为过期，需修订 |

**已落盘数据是最高约束**：契约不得描述一种现有数据无法读取的格式。修改格式契约前必须先证明
「现有 `rtdb-node` 数据目录仍可读」，否则只能新增格式版本（`formatVersion` 递增）而不是改写 v1。

---

## 2. 目录与交付状态

| 文件 | 承载内容 | 状态 |
| ---- | -------- | ---- |
| [`compat.json`](./compat.json) | 契约版本号（format / api / config / cli）与产品版本 | ✅ |
| [`format/constants.json`](./format/constants.json) | 段 / WAL / 索引 / 认证文件的全部数值常量 | ✅ |
| [`format/segment-v1.md`](./format/segment-v1.md) | 段文件 v1：Header、Block、Footer、索引区、`.idx` 镜像、CRC 范围 | ✅ |
| [`format/segment-v2.md`](./format/segment-v2.md) | 段文件 v2（`SSRTDB02`）：无 `.idx`、字典索引区、稀疏质量段、引擎默认省略接收时间窗 | ✅ |
| [`format/walfile-v1.md`](./format/walfile-v1.md) | WAL 行格式、批次与安全点、截断与接管规则 | ✅ |
| [`format/files-v1.md`](./format/files-v1.md) | 目录布局、文件名、`lock` / `retention.json` / 用户与令牌 JSON、口令哈希串 | ✅ |
| [`format/day-metrics-v1.md`](./format/day-metrics-v1.md) | 日指标清单 `{yyyyMMdd}.metrics`：路径、JSON、段指纹、校验与重建规则 | ✅ |
| [`format/database-metrics-v1.md`](./format/database-metrics-v1.md) | 库级指标清单 `{database}/metrics.json`：JSON、库指纹、日级→库级级联、快速路径与范围重建 | ✅ |
| [`http/openapi.yaml`](./http/openapi.yaml) | 原生 `/api/v1/*` + Influx 兼容面的路径、参数、请求/响应 schema | ✅ |
| [`http/errors.json`](./http/errors.json) | 错误码全表、HTTP 状态、`Retry-After`、错误体字段 | ✅ |
| [`http/status.schema.json`](./http/status.schema.json) | `GET /api/v1/status` 响应 schema（字段 / 类型 / 单位） | ✅ |
| [`config/rtdb-server.schema.json`](./config/rtdb-server.schema.json) | `rtdb-server.json` 全键、默认值、钳位、环境变量、语义校验 | ✅ |
| [`cli/commands.md`](./cli/commands.md) | `rtdbctl` 子命令、参数、传输方式、退出码、`--json` 结构 | ✅ |
| [`fixtures/`](./fixtures/README.md) | Node 生成的黄金样本（编码器载荷、封口段、WAL、认证/锁文件，全部为文本 + 十六进制） | ✅ |
| [`conformance/`](../conformance/README.md)（仓库根，不在本目录） | 跨运行时用例，按接口矩阵编号组织（骨架 + 5 个格式用例 + 双端运行器 `run.mjs`） | ✅ G2 |

`openapi.yaml` 由参考实现的路由表与请求/响应类型生成，允许人工补充描述；**路径集合与状态码集合**
必须与参考实现一致，CI 做结构 diff。

---

## 3. 版本与兼容

[`compat.json`](./compat.json) 记录四个独立主版本：

| 键 | 管什么 | 变更含义 |
| -- | ------ | -------- |
| `formatVersion` | 段 / 块 / WAL / 索引 / 认证文件字节 | 旧实现读到新数据必须**显式失败**，不得尽力解析 |
| `apiVersion` | HTTP 路径与字段（`/api/v1/*`） | 新增字段可向后兼容；删除/改义必须升主版本并新增路径前缀 |
| `configVersion` | 配置文件键与默认值 | 只允许「新增带默认值的键」；改默认值属行为变更，需双实现同步并记入修订 |
| `cliVersion` | 子命令、参数、退出码、`--json` 结构 | 新增子命令向后兼容；改输出结构须升主版本 |

兼容规则（两个运行时都必须满足）：

1. **可加不可改**：请求体/配置文件/响应体可以新增可选字段，旧客户端必须继续工作；不得复用已有字段名承载新语义。
2. **读到更高主版本必须失败**：段头 `version` 高于自身支持的主版本时，拒绝打开并给出
   「请升级到支持该版本的实现」提示。参考实现 v0.1.0 对该场景使用 `E_CORRUPT_SEGMENT`
   （尚无专用错误码，见 [`http/errors.json`](./http/errors.json) 的 `planned` 段）。
   `compat.json` 目前只存在于本目录（构建期注入版本号）；数据目录侧的 `compat.json`
   属 G1 交付（写入四个版本号与首个创建时间），v0.1.0 尚未写入，因此现有数据目录的版本判断只能依据段头。
3. **未识别的新增字段一律忽略**，不得因未知键拒绝整个文档（配置文件、JSON 存储、HTTP 请求体同此）。
4. **枚举扩展规则**：读侧遇到未知枚举值按「不可用」处理（如未知 `valueType` 视为损坏块），不得猜测映射。

---

## 4. 变更流程（契约先行）

1. 修改本目录对应文件，并在文件末尾追加一行修订记录（日期 / 变更 / 处理模型）。
2. 同步《接口矩阵》：新增条目用下一个编号，禁止重排既有编号；状态列分别标注 `rtdb-node` 与 `rtdb-go`。
3. 同一变更周期内改**两个实现**；无法同时交付时，先在矩阵把未实现方标为 `⬜`，并保证旧行为不变。
4. 补/更新 `fixtures/` 与 `conformance/` 用例；格式类变更必须有「旧数据仍可读」的回归样本。
5. 跑门禁（§5），提交信息用英文（`spec:` / `feat(core):` / `feat(go):` 前缀）。

**禁止**：在实现里写死一个「本实现特有」的默认值、错误码、文件名或字节布局；发现需要时先改 `spec/`。

---

## 5. 门禁

| 门禁 | 检查 | 失败含义 |
| ---- | ---- | -------- |
| JSON 合法性 | `spec/**/*.json` 全部可 `JSON.parse` | 契约文件损坏 |
| Schema 自校验 | 三个 `.schema.json` / `.json` 能通过 draft 2020-12 元校验 | 契约不可被工具消费 |
| 生成物一致 | `tools/gen-*` 重新生成后 `git diff --exit-code` | 生成的 Go 常量与契约漂移 |
| OpenAPI 对齐 | 路径/方法/状态码集合与参考实现路由表一致 | 文档与实现不符 |
| 黄金样本 | Node 写出 → Go 读出 → 逐点一致；确定性 codec 逐字节一致 | 格式实现分歧 |
| 默认值 | 两服务端 `GET /api/v1/status` 回显与 `conf/rtdb-server.json` 一致 | 默认值分叉 |

`zlib` 压缩流允许字节差异（编码器实现不同），只要求**可互解**；其余 codec 必须逐字节一致。

双向门禁的两半各自可独立运行：

| 方向 | 命令 | 输入 |
| ---- | ---- | ---- |
| Node 写 → Go 读 | `cd rtdb-go && go test ./...` | `spec/fixtures/`（本目录） |
| Go 写 → Node 读 | `cd rtdb-node && npm run check:go-fixtures` | `rtdb-go/rtdbcore/store/testdata/go-written.json`、`rtdb-go/rtdbcore/wal/testdata/go-written.json` 与 `rtdb-go/rtdbserver/auth/testdata/go-hash.json` |

Go 侧还直接用本目录做常量与结构对账：`format/constants.json#engineClamps`（引擎钳位）、
`http/errors.json`（错误码全表）、`fixtures/files/lock.json`（锁文档）、`fixtures/wal/basic.json`
（WAL 行解析）。

Go 侧的黄金文件由 `RTDB_GO_UPDATE_GOLDEN=1 go test ./...`（在 `rtdb-go/` 下）重新生成，内容为确定性输入，
生成结果逐字节稳定。

---

## 6. 不在本目录的内容

- 设计动机、取舍论证、性能预算、里程碑与人力估算 → 设计文档。
- 前端（`rtdb-web`）的界面文案与交互 → 前端语言包与前端设计文档。
- 运行期数据（`rtdb-data/`）、令牌文件、构建产物 → 不入库。
- 未来的 Flux / SQL / 集群 / 多租户契约 → 未立项，不预留字段。

---

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-05 | 首版：确立 `spec/` 为唯一事实源、三级权威顺序、四类版本号与兼容规则（可加不可改 / 高主版本必须失败 / 未知字段忽略 / 未知枚举按不可用）、契约先行变更流程、六项门禁与边界；登记 format、http、config、cli 交付状态（`fixtures/` 与 `conformance/` 待补） | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-05 | `fixtures/` 交付（7 个编码器样本、1 个封口段 + `.idx` 镜像、1 个 WAL、3 个认证/锁文件文档），状态改为 ✅ 并链到 `fixtures/README.md`；生成器 `rtdb-node/scripts/gen-spec-fixtures.ts`（`npm run spec:fixtures`）在落盘前做解码自检，重复生成逐字节一致 | DeepSeek-V4.1-Flash |
| v1.2 | 2026-12-05 | §5 补齐双向门禁的两半与命令：`go test ./...`（Node 写 → Go 读）与 `npm run check:go-fixtures`（Go 写 → Node 读，覆盖段解码与 `scrypt$…` 哈希验证）；`segment-v1.md` 升至 v1.1 明确「`valCodec` 选择是写入方本地策略，zlib 块只要求可互解」 | DeepSeek-V4.1-Flash |
| v1.3 | 2026-12-05 | §5 双向门禁补充 Go 写 WAL → Node 解析（`rtdb-go/rtdbcore/wal/testdata/go-written.json`）；登记 Go 侧直接对账的契约文件：`constants.json#engineClamps`、`errors.json`、`files/lock.json`、`wal/basic.json` | DeepSeek-V4.1-Flash |
| v1.4 | 2026-12-05 | `conformance/` 交付（G2）：仓库根目录、`format/cases.json` 用例目录（段解码 / WAL 解码 / 用户哈希 / 令牌哈希 / 锁文档 5 例）与双端运行器 `run.mjs`（Node 半边 `rtdb-node/__tests__/conformance.format.test.ts` + Go 半边 `rtdb-go/conformance/`）；§2 状态表登记 ✅ | GLM-5.3-Flash |
| v1.5 | 2026-12-19 | §2 状态表新增 `format/day-metrics-v1.md`（日指标清单派生缓存格式：路径、JSON、指纹、校验与重建）；`files-v1.md` 升至 v1.1 登记 `.metrics` 命名，`fixtures/files/day-metrics.json` 与 `conformance` 用例 `FMT-DAYMETRICS-01` 覆盖跨运行时字节一致 | DeepSeek-V4.1-Flash |
| v1.6 | 2026-12-19 | §2 状态表新增 `format/database-metrics-v1.md`（二级库级指标清单：级联更新、快速路径与范围重建）；同步 `files-v1.md` v1.2、`constants.json` 库级常量、`cli/commands.md` v1.2 的 `metadata rebuild`，新增 `fixtures/files/database-metrics.json` 与 `FMT-DBMETRICS-01`，Go 写 → Node 读门禁覆盖 Go 侧 `metrics.json` | DeepSeek-V4.1-Flash |
| v1.7 | 2026-12-29 | §2 状态表新增 `format/segment-v2.md`（格式版本 2：`SSRTDB02`、无 `.idx` 镜像、字典索引区、稀疏质量段 bit4 与 `reserved` 长度、引擎默认省略接收时间窗）；`constants.json` 补 `formatVersions` / `magicAsciiV2` / `qualitySparse` / `blockFlagMask`；新增 `fixtures/segment/v2.json` 与 `FMT-SEG-02` 跨运行时用例 | DeepSeek-V4.1-Flash |
