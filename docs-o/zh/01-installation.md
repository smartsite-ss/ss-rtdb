# 01 — 安装

## 1. 前置条件

| 要求 | 版本 | 用途 |
| ---- | ---- | ---- |
| **Node.js** | **≥ 24** | 全部组件（引擎、服务、CLI、Node SDK） |
| npm | ≥ 10（随 Node 提供） | 工作区安装 / 构建 |
| Python | ≥ 3.9 | 仅 Python SDK（可选） |
| 磁盘 | 容量 = 保留天数 × 写入速率 | 数据根目录 |

之所以要求 Node ≥ 24，是因为源码用 TypeScript 编写，运行时通过 Node 的**原生类型剥离**
（`node rtdb-node/packages/server/src/main.ts`）直接执行，不涉及任何转译器、打包器或 `ts-node`。

> 运行时闭包（`core` / `client-node` / `server` / `cli`）**零第三方依赖**、**零原生模块**。
> 唯一的依赖树属于开发工具链（TypeScript、`@types/node`）以及可选的 Web 控制台（Vue + Vite）。

## 2. 获取源码

```bash
git clone <你的镜像或上游地址> ss-rtdb
cd ss-rtdb/rtdb-node        # npm 工作区根目录是 rtdb-node/，不是仓库根目录
```

仓库根目录只放文档；**所有 npm 命令都在 `ss-rtdb/rtdb-node` 下执行**，例外是 Web 控制台命令，
它们在 `ss-rtdb/rtdb-web` 下执行（独立 npm 工程，自带锁文件）。

## 3. 安装依赖

```bash
npm install
```

该命令会链接各工作区（`core`、`server`、`client-node`、`cli`）并安装开发工具链。
安装后不会自动执行构建。Web 控制台需要单独安装：

```bash
cd ../rtdb-web && npm install
```

## 4. 构建

**从源码运行服务与 CLI 完全不需要构建** —— `server` 与 `cli` 直接导入其依赖的 TypeScript 源码，
Node 在加载时剥离类型。只有以下场景才需要构建：

| 包 | 输出 | 需要它的场景 |
| -- | ---- | ------------ |
| `@ss/rtdb-core` | `packages/core/dist/` | 发布引擎，或被其他包消费 |
| `@ss/rtdb-client` | `packages/client-node/dist/` | 发布 Node SDK，或消费它 |
| `rtdb-web`（Web 控制台） | `rtdb-web/dist/` | 在 `/admin` 提供的 Web 控制台 |

```bash
npm run build                     # core + Node SDK（在 rtdb-node/ 下执行）
cd ../rtdb-web && npm run build   # 仅构建 Web 控制台（在 rtdb-web/ 下执行）
```

跳过 `rtdb-web` 构建时服务仍能正常启动，只是 `/admin` 会返回 404。

## 5. 验证安装

```bash
npm run typecheck     # rtdb-node 工作区 tsc --noEmit
npm test              # 引擎 / 段 / WAL / 保留策略 / CLI / 客户端 / 服务端测试套件
npm run check:deps    # 断言运行时闭包不含第三方依赖与原生依赖
cd ../rtdb-web && npm run typecheck && npm test   # Web 控制台类型检查 + 单元测试
```

首次运行的常见问题：

| 现象 | 原因 | 处理 |
| ---- | ---- | ---- |
| 启动时报 `SyntaxError: … TypeScript …` | Node 版本低于 24 | 升级 Node |
| `Cannot find module '@ss/rtdb-core'` | 工作区未链接 / 未构建 | `npm install && npm run build` |
| `/admin` 返回 404 | 未构建 Web 控制台产物 | `cd ../rtdb-web && npm run build` |
| 启动时报 `E_DB_LOCKED` | 数据根已被另一个进程占用 | 停止该进程（见 [08](./08-operations.md) §2 数据根锁） |

## 6. 从源码运行 vs. 从 `dist` 运行

两种方式都受支持，行为完全一致。

**从源码**（常规方式 —— 开发期方便，也是 `server` 与 `cli` 目前唯一的交付方式；
它们没有 `build` 脚本）：

```bash
node packages/server/src/main.ts          # 服务
node packages/cli/src/main.ts status      # CLI
```

两者也都通过 npm scripts 与 `bin` 入口暴露：

```bash
npm start --workspace @ss/rtdb-server     # 等价于 node packages/server/src/main.ts
npx rtdbctl status                        # @ss/rtdb-cli 的 bin 入口
npx rtdb-server                           # @ss/rtdb-server 的 bin 入口
```

可以用 `npm link` 将它们暴露为全局命令，或把已发布的包安装到自己的项目中。
真正发布编译产物的包（`core`、`client-node`）会把产物放在 `dist/`；Web 控制台另行构建到
`rtdb-web/dist/`。

## 7. 安装到你自己的项目

**嵌入式引擎（形态 A）：**

```bash
npm install @ss/rtdb-core
```

**客户端 SDK（形态 B）：**

```bash
npm install @ss/rtdb-client        # Node
pip install ./demo/client-python            # Python；也可直接拷贝 ss_rtdb_client/ 包目录
```

两个 SDK 都是纯 HTTP 客户端，不接触数据目录，因此可以运行在完全独立的进程、容器或主机上。

## 8. 可选：Python SDK

Python SDK **仅依赖标准库**（不用 `requests`，不用 `numpy`），支持 CPython ≥ 3.9。

```bash
cd demo/client-python
pip install -e .                                  # 可编辑安装
python -c "import ss_rtdb_client; print(ss_rtdb_client.__version__)"   # -> 0.1.0
```

用 `python -m pytest tests/` 运行其测试（pytest 需单独安装；包本身没有运行时依赖）。

## 9. 下一步

- [02 — 配置](./02-configuration.md)：设置端口、数据目录与鉴权。
- [03 — 运行服务与 `rtdbctl`](./03-running-and-cli.md)：启动服务并开始使用。

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-17 | 创建中文译本；随英文版更新同步 §4 构建流程、§6 运行方式、§8 Python SDK 版本输出 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 更正客户端 SDK 路径为 `packages/demo/client-node`、`packages/demo/client-python`（产物目录表、`pip install`、`cd` 三处） | DeepSeek-V4.1-Flash |
| 2026-12-05 | 仓库结构升级为双运行时布局：Node 工作区由 `src/` 迁至 `rtdb-node/`，Web 控制台由 `packages/admin` 独立为 `rtdb-web/` 工程（自带 `package.json`、锁文件与构建）；相关命令与路径同步更新 | DeepSeek-V4.1-Flash |
| 2026-12-05 | 跨运行时演示资产移出 `rtdb-node/packages/demo`：Node SDK 留在 `rtdb-node/packages/client-node`，Python SDK 迁至仓库根 `demo/client-python`；§4 产物目录、§7 `pip install`、§8 `cd` 三处路径同步 | DeepSeek-V4.1-Flash |
