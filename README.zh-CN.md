[English](./README.md) · **简体中文** · [日本語](./README.ja.md) · [Deutsch](./README.de.md) · [Español](./README.es.md)

# ss-rtdb

面向工业与物联网场景的**轻量级实时 / 时序数据库**。一套引擎、两种形态、零运行时依赖。

`ss-rtdb` 以**嵌入式库**或**独立服务**两种形态提供，两者共享同一个引擎与同一套磁盘数据格式 ——
可以先在进程内嵌入式使用，之后把数据目录直接交给服务端，**无需任何迁移**。

| 形态 | 包 / 可执行文件 | 形态特征 | 可类比 |
| ---- | ---------------- | -------- | ------ |
| **A — 嵌入式库** | `@ss/rtdb-core` | 进程内直接调用引擎，无网络、无部署 | SQLite |
| **B — 独立服务** | `rtdb-server`（配套 `rtdbctl`、SDK、Web 控制台） | 单进程暴露 HTTP API，多客户端、多语言 | InfluxDB |

## 产品简介

工业现场的时序数据通常不需要一个集群：一个站、一条产线、一台设备网关，每秒几百到几万点，
保留几个月到几年。`ss-rtdb` 正是为这个量级设计的 —— 单进程、零第三方依赖、一套磁盘格式，
既是可嵌入的库，也是能独立部署的服务。

### 与传统时序方案的取舍

| 常见痛点 | ss-rtdb 的做法 |
| -------- | -------------- |
| 商业时序库按节点或序列基数计费，指标一多成本陡增 | Apache-2.0，无指标数授权限制；单节点即可承载 ≥5 万点/秒的写入目标 |
| 部署依赖 JVM、集群组件或第三方运行时，工控机与边缘网关难落地 | 服务端与 CLI 只依赖 Node 内置模块，源码免构建直接运行；另有单文件 exe（Node SEA，约 89 MB），Windows 工控机可直接启动 |
| 写入失败重试会产生重复数据，需要业务侧自己兜底 | 以 `(metric, timestamp)` 为唯一键，重复点只计入 `duplicates`，客户端可安全重试 |
| 掉电或异常退出后文件损坏，只能整体重导 | WAL + 每块 CRC 校验，已封存段不可变；1 000 次掉电注入测试零损坏，并提供离线 `repair` |
| 历史库与业务库分离，查询要拼 SQL 或再引入一个引擎 | 只有 `range` / `last` / `count` / `aggregate` 四个原语，HTTP 直连，Node / Python SDK 与 `rtdbctl` 开箱可用 |
| 备份需要停机导出，归档要额外写脚本 | 备份即拷目录；按整日目录做保留策略与冷归档（`tar.gz`），离线 `size` / `restore` 可用 |
| 控制台与运维视图缺失，运行状态只能翻日志 | 内置 Web 控制台（16 种界面语言）、`GET /api/v1/status` 与 Prometheus `/metrics`，`rtdbctl` 覆盖常用运维命令 |

### 适用与不适用

- **适合**：设备 / 产线 / PCS 层实时数据采集、边缘网关本地缓存、SCADA 历史数据后端
  （如 [ss-scada](#related)）、单机部署的中小规模时序分析 —— 每秒数万点、单库数百至数千指标。
- **不适合**：需要跨节点水平扩展或强一致的分布式写入；需要 SQL / JOIN / 事务；需要多租户隔离
  （当前仅以"一库一目录"实现隔离）。

想直接看效果：[在线演示](https://smartsite.top:8081/admin/)，或在本地按下方「快速上手」启动。
英文一页版介绍见 [PRODUCT.md](./PRODUCT.md)。

## 界面截图

以下截图来自在线演示实例（<https://smartsite.top:8081/admin/>，中文界面）。

| 截图与说明 |
| :---: |
| ![管理端登录](./docs-o/assets/admin/login.png)<br>**登录页** — 账号口令或 Bearer 令牌两种登录方式，右上角下拉可切换 16 种界面语言。 |
| ![运行状态总览](./docs-o/assets/admin/status.png)<br>**运行状态总览** — 概览、写入与 WAL、存储与缓存、运行环境与查询延迟，支持 5 秒自动刷新。 |
| ![数据库管理](./docs-o/assets/admin/databases.png)<br>**数据库管理** — 建库、按整日目录的保留策略、备份与冷归档。 |
| ![指标清单](./docs-o/assets/admin/metrics.png)<br>**指标清单** — 按前缀浏览指标，查看值类型、点位数与最近点位。 |
| ![指标查询](./docs-o/assets/admin/metric-query.png)<br>**指标查询** — 选数据库与时间范围，查看 `range` 结果并导出 CSV。 |
| ![访问控制 · 令牌](./docs-o/assets/admin/access-tokens.png)<br>**访问控制 · 令牌** — 用户与角色管理，签发和吊销 API 令牌。 |

## 能力概览

- **写入**：兼容 InfluxDB Line Protocol，同时支持 JSON 批量写入；目标吞吐 ≥5 万点/秒，写入按
  `(指标, 时间戳)` 幂等，可安全重试。
- **查询**：只有四个原语 —— `range`、`last`、`count`、`aggregate`
  （`avg` / `sum` / `min` / `max` / `count` / `last`，其中 `avg` 为时间加权平均）。
- **存储**：一天一个日目录，目录内按容量滚动段文件；块编码采用 Gorilla / delta-of-delta /
  RLE / 字典编码，整块压缩比 ≥10 倍。
- **持久化**：WAL + 每块 CRC 校验；已封存的段不可变；掉电注入测试零损坏。
- **运维**：按整日目录做保留策略、冷归档（`tar.gz`）、拷目录即备份、离线修复，
  内置 status / Prometheus 指标 / 存活探针。
- **零运行时依赖**：引擎、服务、CLI 与两个 SDK 仅依赖 Node / Python 标准库，
  无原生模块、无 `.node` / `.exe` 产物。
- **多用户**：角色 `admin` / `write` / `readonly`，scrypt 口令哈希，可吊销的 API 令牌。

> 设计上的非目标：仅支持单节点（当前版本不提供集群）；没有 SQL 引擎、JOIN、事务，
> 除"一库一目录"隔离外不支持多租户。

## 文档

中文为完整译本，英文为原始文档，两套逐页对应：

| # | 中文文档 | English docs |
| - | -------- | ------------ |
| — | [文档首页](./docs-o/zh/README.md) | [Docs home](./docs-o/en/README.md) |
| 01 | [安装](./docs-o/zh/01-installation.md) | [Installation](./docs-o/en/01-installation.md) |
| 02 | [配置](./docs-o/zh/02-configuration.md) | [Configuration](./docs-o/en/02-configuration.md) |
| 03 | [运行服务与 `rtdbctl` CLI](./docs-o/zh/03-running-and-cli.md) | [Running the server & `rtdbctl`](./docs-o/en/03-running-and-cli.md) |
| 04 | [HTTP API](./docs-o/zh/04-http-api.md) | [HTTP API](./docs-o/en/04-http-api.md) |
| 05 | [客户端 SDK（Node 与 Python）](./docs-o/zh/05-client-sdks.md) | [Client SDKs](./docs-o/en/05-client-sdks.md) |
| 06 | [嵌入式引擎（形态 A）](./docs-o/zh/06-embedded-engine.md) | [Embedded engine](./docs-o/en/06-embedded-engine.md) |
| 07 | [Web 管理控制台](./docs-o/zh/07-web-admin.md) | [Web admin console](./docs-o/en/07-web-admin.md) |
| 08 | [运维与维护](./docs-o/zh/08-operations.md) | [Operations & maintenance](./docs-o/en/08-operations.md) |
| 09 | [开发者指南](./docs-o/zh/09-developer-guide.md) | [Developer guide](./docs-o/en/09-developer-guide.md) |
| 10 | [Smart Site 数据模拟客户端](./docs-o/zh/10-smart-site-demo.md) | [Smart Site demo client](./docs-o/en/10-smart-site-demo.md) |
| 11 | [存储格式与写入路径（细化设计）](./docs-o/zh/11-segment-format.md) | [Storage format & write path](./docs-o/en/11-segment-format.md) |
| 12 | [立项逻辑：为什么自研 ss-rtdb](./docs-o/zh/12-product-rationale.md) | [Product rationale: why we built ss-rtdb](./docs-o/en/12-product-rationale.md) |

新用户建议按 **01 → 03 → 04** 阅读；运维人员建议按 **02 → 08** 阅读。

## 快速上手

要求：**Node.js ≥ 24**（源码通过 Node 原生 TypeScript 类型剥离直接运行）与 npm。

```bash
# 1. 安装工作区依赖（npm 工作区根目录是 rtdb-node/）
cd rtdb-node
npm install

# 2. 启动服务（前台）
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

首次启动且开启了鉴权（默认）时，服务会生成令牌并写入 `./rtdb.token`：

```bash
cat rtdb.token          # Linux / macOS
type rtdb.token         # Windows cmd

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

无需凭据的健康检查：`/healthz`、`/api/v1/status`、`/metrics`（Prometheus）。
Web 控制台：<http://127.0.0.1:6180/admin/>（需先在 `rtdb-web/` 下 `npm install && npm run build`，见文档 07）。

控制台默认免登录进入（`auth.enabled = false`）；设为 `true` 才显示登录页，此时首启且用户目录为空
会自动创建默认管理员 `admin` / `admin`（见文档 02 §6.4），登录后即用其换取 API 令牌；也可以直接调登录端点：

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

嵌入式用法（形态 A）：

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();
await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
]);
await rtdb.close();
```

## 在线演示

仓库附带一个已部署的公开实例，无需本地安装即可体验 Web 控制台与 HTTP API：

| 项目 | 地址 / 说明 |
| ---- | ----------- |
| 站点入口 | <https://smartsite.top:8081/>（302 跳转控制台） |
| Web 控制台 | <https://smartsite.top:8081/admin/> |
| 登录账号 | `admin` / `admin`（首启引导管理员，登录后请立即修改密码） |
| 数据浏览 | 数据库 `smart_site_remote`：44 个模拟指标（f64 / i64 / bool / string 四类值型，1 秒采样） |
| 免鉴权观测端点 | `/healthz`、`/api/v1/status`、`/metrics`（Prometheus） |
| 接口文档 | `/api/docs`（OpenAPI JSON：`/api/docs/openapi.json`） |

```bash
curl https://smartsite.top:8081/healthz
curl https://smartsite.top:8081/api/v1/status
```

> 该端口为 **TLS-only**：`http://…:8081` 会握手失败（`wrong version number`），请使用 `https://`。
> 查询与写入需要令牌（控制台登录即用其换取）；示例数据由本仓库的模拟客户端写入，可随时重跑覆盖：

```bat
cd f:\work\smartdata\202603_trace\trunk\code\ss-rtdb
bin\start-demo-server.bat remote smartsite.top:8081 --duration 60 --interval 1000
```

位置参数目标地址、令牌解析顺序与退出码含义见[文档 10 §3.5](./docs-o/zh/10-smart-site-demo.md)。

## 仓库结构

```
ss-rtdb/
├── bin/                         # 启动 / 打包脚本（start-server / build-release / build-sea ...）
├── conf/                        # rtdb-server.json —— 服务端默认配置（由工作目录自动加载）
├── rtdb-node/                   # Node 后端 —— npm 工作区根目录（其 npm 命令在此执行）
│   └── packages/
│       ├── core/                # @ss/rtdb-core      — 引擎，零运行时依赖
│       ├── server/              # @ss/rtdb-server    — 形态 B 的 HTTP 服务（rtdb-server）
│       ├── cli/                 # @ss/rtdb-cli       — rtdbctl
│       └── client-node/         # @ss/rtdb-client    — Node.js SDK
├── demo/                        # 跨运行时演示资产（非 npm 工作区）
│   ├── client-go/               # Go SDK（独立模块 smartsite.top/ss-rtdb/demo/client-go，仅标准库）
│   ├── client-python/           # ss-rtdb-client     — Python SDK（仅标准库）
│   ├── client-smart-site/       # Smart Site 实时数据模拟客户端
│   ├── conf/                    # rtdb-server.json / client-smart-site.json
│   └── data/                    # 运行期数据（已 gitignore）
├── rtdb-web/                    # Web 控制台 —— 独立 npm 工程（自带锁文件与构建）
│   ├── src/                     # Vue 3 + Vite 源码（只消费公开 REST API）
│   └── tests/                   # 控制台工具函数的 node:test 套件
└── docs-o/
    ├── en/                      # 英文文档
    └── zh/                      # 中文文档
```

## 许可证与联系

Apache License 2.0 —— 每个源文件都带有标准 Apache-2.0 文件头；提交补丁前请先阅读
[开发者指南 §6 编码规范](./docs-o/zh/09-developer-guide.md)。

- 网站：<https://smartsite.top/>
- 联系：zkxxa@qq.com，zcwebms@gmail.com
- 相关项目与微信二维码：[见文末「相关项目与联系」](#related)

---

<a id="related" name="related"></a>

## 相关项目与联系

### 相关项目

两个项目同属 Smart Site 体系，一个负责画面组态与设备采集，一个负责时序存储，配合使用即可覆盖
「采集 → 组态 → 存储 → 分析」的完整链路。

| 项目 | 说明 | 地址 |
| ---- | ---- | ---- |
| **ss-scada**（Smart Site） | 开源 SCADA 组态软件与工业数据可视化平台：拖拽式 HMI 组态、Modbus / OPC UA / MQTT / S7 采集、报警与脚本引擎、内置历史数据服务。 | [Gitee](https://gitee.com/stuhu/ss-scada) · [GitHub](https://github.com/smartsite-ss/ss-scada) · [在线演示](https://smartsite.top/)（`test` / `test`） |
| **ss-rtdb**（本项目） | 轻量级实时 / 时序数据库：可作 ss-scada 的历史数据后端，也可独立嵌入任何 Node / Python 应用。 | [Gitee](https://gitee.com/stuhu/ss-rtdb) · [GitHub](https://github.com/smartsite-ss/ss-rtdb) · [在线演示](https://smartsite.top:8081/admin/) |

### 联系

技术交流、商务合作或定制开发，欢迎通过下列任一方式联系。

<table>
  <tr>
    <td align="center"><img src="./docs-o/assets/contact/official-account.jpg" width="220" /><br /><strong>微信公众号</strong><br />产品动态与更新通知</td>
    <td align="center"><img src="./docs-o/assets/contact/video-account.jpg" width="220" /><br /><strong>视频号</strong><br />产品演示与使用教程</td>
    <td align="center"><img src="./docs-o/assets/contact/developer-wechat.png" width="220" /><br /><strong>开发者微信</strong><br />技术交流与商务咨询</td>
  </tr>
</table>

- 联系电话：15116488853
- 邮箱：zkxxa@qq.com，zcwebms@gmail.com

> 如果 ss-rtdb 对你有帮助，欢迎点一个 Star；也欢迎到 [ss-scada](https://gitee.com/stuhu/ss-scada)
> 体验完整的 SCADA 组态平台，两个项目互为配套。

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-12-16 | 参照 ss-scada 的多语言布局，把双语 README 拆分为按语言分文件：`README.md` 保留英文正文，`README.zh-CN.md` / `README.ja.md` / `README.de.md` / `README.es.md` 承载各语言译本；每个文件顶部加一行语言导航，并修正英文区控制台语言数（14 → 16） | GLM-5.3-Flash |

> 既有历史记录保留在 [README.md 的「更新日志 / Revision history」](./README.md#更新日志--revision-history)中，此处只记录本文件自身的变更。
