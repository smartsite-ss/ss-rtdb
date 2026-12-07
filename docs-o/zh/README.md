# ss-rtdb — 文档（中文）

**ss-rtdb** 是一个面向工业与物联网场景的通用轻量级实时 / 时序数据库。它以**两种形态**发布，
两种形态共享**同一个引擎**和**同一套磁盘数据格式**：

| 形态 | 包 / 可执行文件 | 形态特征 | 可类比 |
| ---- | ---------------- | -------- | ------ |
| **A — 嵌入式库** | `@ss/rtdb-core` | 进程内直接调用引擎，无网络、无部署 | SQLite |
| **B — 独立服务** | `rtdb-server`（配套 `rtdbctl`、SDK、Web 控制台） | 单进程暴露 HTTP API，支持多客户端、多语言 | InfluxDB |

由于两种形态使用相同的数据目录格式，你可以先以嵌入式方式起步，之后把整个目录交给
`rtdb-server`，**无需任何迁移**。

---

## 1. 能力概览

- **写入**：兼容 InfluxDB Line Protocol *以及* JSON 批量写入；目标吞吐 ≥5 万点/秒。
- **查询**：只有四个原语 —— `range`、`last`、`count`、`aggregate`
  （`avg` / `sum` / `min` / `max` / `count` / `last`）。
- **存储**：一天一个目录，目录内是按容量滚动的段文件；块编码采用
  Gorilla / delta-of-delta / RLE / 字典编码（整块压缩比 ≥10 倍）。
- **持久化**：WAL + 每块 CRC；已封存（sealed）的段不可变；注入掉电测试显示零损坏。
- **运维**：按整日目录做保留策略、冷归档（`tar.gz`）、拷目录即备份、离线修复，
  内置 status / Prometheus 指标 / 存活探针。
- **零运行时依赖**：引擎、服务、CLI 和两个 SDK 除 Node / Python 标准库外不依赖任何东西；
  无原生模块，无 `.node` / `.exe` 产物。
- **多用户**：角色 `admin` / `write` / `readonly`，scrypt 口令哈希，可吊销的 API 令牌。

### 非目标（设计使然）

仅支持单节点（当前版本不提供集群）；没有 SQL 引擎、没有 JOIN、没有事务，
除“一库一目录”的隔离外不支持多租户。

---

## 2. 文档索引

| # | 文档 | 当你想……时阅读 |
| - | ---- | -------------- |
| 01 | [安装](./01-installation.md) | 安装前置依赖、从源码构建、验证构建结果 |
| 02 | [配置](./02-configuration.md) | 配置端口、数据目录、鉴权、保留策略、存储、日志 |
| 03 | [运行服务与 `rtdbctl` CLI](./03-running-and-cli.md) | 启停服务；使用全部 CLI 子命令 |
| 04 | [HTTP API](./04-http-api.md) | 直接调用 REST 接口（curl / 任意语言） |
| 05 | [客户端 SDK（Node 与 Python）](./05-client-sdks.md) | 从应用代码集成 |
| 06 | [嵌入式引擎（形态 A）](./06-embedded-engine.md) | 把引擎嵌入自己的 Node 进程 |
| 07 | [Web 管理控制台](./07-web-admin.md) | 使用 / 部署浏览器管理控制台 |
| 08 | [运维与维护](./08-operations.md) | 备份、恢复、归档、保留策略、修复、监控 |
| 09 | [开发者指南](./09-developer-guide.md) | 仓库结构、测试、基准、贡献方式 |
| 10 | [Smart Site 数据模拟客户端](./10-smart-site-demo.md) | 按真实 Smart Site 标签向服务写入模拟实时数据（联调 / 压测 / 验收） |
| 11 | [存储格式与写入路径（细化设计）](./11-segment-format.md) | 理解段文件物理布局、块编码与 CRC、写入链路、WAL 与恢复的底层细节 |
| 12 | [立项逻辑：为什么自研 ss-rtdb](./12-product-rationale.md) | 了解产品动因、选型方法与边界；含在线体验入口 https://smartsite.top:8081/admin/ |

新用户建议按 **01 → 03 → 04** 阅读；运维人员建议按 **02 → 08** 阅读。

---

## 3. 五分钟快速上手

前置条件：**Node.js ≥ 24**（源码通过 Node 原生 TypeScript 类型剥离直接运行）与 npm。

```bash
# 1. 获取源码并安装 Node 工作区依赖
cd ss-rtdb/rtdb-node
npm install

# 2. （可选）构建 Web 控制台 —— 独立 npm 工程；跳过时 /admin 返回 404
cd ../rtdb-web
npm install
npm run build

# 3. 前台启动服务（直接运行源码，无需构建）
cd ../rtdb-node
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

显式开启鉴权（`auth.enabled = true`，默认为关闭）且未配置令牌时，服务会**自动生成令牌并写入 `./rtdb.token`**
（权限 `0600`）。读取它：

```bash
cat rtdb.token          # Linux / macOS
type rtdb.token         # Windows cmd
```

控制台（`/admin/`）默认免登录进入（`auth.enabled = false`）；把该开关设为 `true` 才显示登录页，
此时首启且用户目录为空会自动创建默认管理员 `admin` / `admin`
（见 [02 — 配置](./02-configuration.md) §6.4），登录后即用其换取 API 令牌。
也可以直接调登录端点（详见 [04 — HTTP API](./04-http-api.md) §7.3）：

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

写入两个点（行协议），再读回来：

```bash
TOKEN=$(cat rtdb.token)

curl -X POST "http://127.0.0.1:6180/api/v1/write?db=plant_a" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: text/plain" \
  --data-binary $'station01.powerMeter.kwh 1024.5\nstation01.powerMeter.kwh 1030.25'

curl -X POST "http://127.0.0.1:6180/api/v1/query/last" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"db":"plant_a","metricName":"station01.powerMeter.kwh"}'
```

无需凭据的健康检查：

```bash
curl http://127.0.0.1:6180/healthz     # {"status":"ok"}
curl http://127.0.0.1:6180/api/v1/status
curl http://127.0.0.1:6180/metrics     # Prometheus 暴露格式
```

Web 控制台地址：<http://127.0.0.1:6180/admin/>（需要先在 `rtdb-web/` 下 `npm install && npm run build`，见
[07](./07-web-admin.md)）。

---

## 4. 仓库结构

```
ss-rtdb/
├── rtdb-node/                   # Node 后端 —— npm 工作区根目录（package.json 在此）
│   ├── packages/
│   │   ├── core/                # @ss/rtdb-core      — 引擎，零依赖
│   │   ├── server/              # @ss/rtdb-server    — 形态 B 的 HTTP 服务（rtdb-server）
│   │   ├── cli/                 # @ss/rtdb-cli       — rtdbctl
│   │   └── client-node/         # @ss/rtdb-client    — Node.js SDK（纯 HTTP）
│   ├── __tests__/               # 单元 / 集成测试
│   ├── scripts/                 # 依赖审计、吞吐回归门禁
│   └── package.json             # 工作区根脚本
├── demo/                        # 跨运行时演示资产（非 npm 工作区）
│   ├── client-python/           # ss-rtdb-client     — Python SDK（仅标准库）
│   ├── client-smart-site/       # Smart Site 实时数据模拟客户端
│   ├── conf/                    # rtdb-server.json / client-smart-site.json
│   └── data/                    # 运行期数据（已 gitignore）
├── rtdb-web/                    # Web 控制台 —— 独立 npm 工程（自带锁文件与构建）
│   ├── src/                     # Vue 3 + Vite 源码（只消费公开 REST API）
│   ├── tests/                   # 控制台工具函数的 node:test 套件
│   └── package.json             # 控制台脚本（dev / build / typecheck / test）
└── docs-o/
    ├── en/                      # 英文文档
    └── zh/                      # 本中文文档
```

---

## 5. 数据模型速览

```
数据根目录（dataDir）
 └── database            # 首次写入时自动创建；目录级隔离
      └── metric         # 扁平名称，如 "station01.powerMeter.kwh"；值类型由首次写入锁定
           └── point { timestamp: 毫秒 epoch, value: f64 | i64 | bool | string, quality?: u8 }
```

- **值类型**：`f64`、`i64`、`bool`、`string`。指标首次写入即锁定类型，后续类型不符返回
  `E_TYPE_MISMATCH`。
- **i64** 限制在 ±2^53，以保证 SDK 侧数值精确；**string** 值上限 256 字节 UTF-8；
  **指标名**上限 512 字节 UTF-8。
- **时间戳**为毫秒 epoch。行协议时间戳是纳秒，会被截断为毫秒。
- **数据库名**：首字符为字母，其后为字母 / 数字 / `_`，最长 63 个字符。

---

## 6. 许可证与联系方式

Apache License 2.0。每个源文件都带有标准 Apache-2.0 文件头；提交补丁前请先阅读
[09 — 开发者指南](./09-developer-guide.md) 的 §6 编码规范。

- 网站：<https://smartsite.top/>
- 联系：zkxxa@qq.com，zcwebms@gmail.com

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-30 | 文档索引新增 12 — 立项逻辑：为什么自研 ss-rtdb（含在线体验入口；由 `docs-e/80-宣传` 迁入并改为 docs-o 内的交叉引用） | Hy4-preview |
| 2026-10-17 | 创建中文文档索引；补齐 09 开发者指南链接，修正许可章节引用 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 文档索引新增 10 — Smart Site 数据模拟客户端 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 快速上手补充控制台登录（首启默认管理员 `admin` / `ss-rtdb`）与 `POST /api/v1/auth/login` 示例 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 文档索引新增 11 — 存储格式与写入路径（细化设计） | GLM-5.3-Flash |
| 2026-12-05 | 仓库结构升级为双运行时布局：Node 工作区由 `src/` 迁至 `rtdb-node/`，Web 控制台由 `packages/admin` 独立为 `rtdb-web/` 工程（自带 `package.json`、锁文件与构建）；相关命令与路径同步更新 | DeepSeek-V4.1-Flash |
| 2026-12-06 | 快速上手改为默认免登录（`auth.enabled = false`），开启鉴权后的默认管理员口令改为 `admin` / `admin` | Tencent Hunyuan Hy |
| 2026-12-05 | 跨运行时演示资产移出 `rtdb-node/packages/demo`：`client-python` / `client-smart-site` / `conf` 迁至仓库根 `demo/`，`client-node` 留在 `rtdb-node/packages/client-node`；§4 仓库结构同步 | DeepSeek-V4.1-Flash |
