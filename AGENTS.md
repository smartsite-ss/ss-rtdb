# AGENTS.md

本文件面向在该仓库中工作的 AI 编码代理（以及新加入的开发者）。人类读者请先看
[README.md](./README.md) 与 [docs-o/zh](./docs-o/zh/README.md)。

> English summary: `ss-rtdb` is a two-form real-time / time-series database (embedded `@ss/rtdb-core`
> and standalone `rtdb-server` + `rtdbctl` + SDKs + Vue 3 console). The Node backend lives in the npm
> workspace at `rtdb-node/` and the Web console is the independent `rtdb-web/` project. **All npm
> commands run in `rtdb-node/`, except the console commands, which run in `rtdb-web/`.** The runtime
> closure (`core` / `client-node` / `server` / `cli`) must keep **zero third-party and zero native
> dependencies**, and every behavior change must be mirrored in **both** `docs-o/en/` and `docs-o/zh/`.
> Two backends ship the same engine and disk format: Node (`rtdb-node/`) and Go (`rtdb-go/`). Every
> feature or bug fix must land on **both sides within the same change set** (see §4 item 13).

## 1. 项目速览

- **两种形态，一套引擎、一套磁盘格式**（无需迁移）：
  - 形态 A：嵌入式库 `@ss/rtdb-core` —— 进程内调用，无网络、无部署，类比 SQLite。
  - 形态 B：独立服务 `rtdb-server` + `rtdbctl` + Node/Python SDK + Vue 3 控制台，类比 InfluxDB。
- **数据模型**：`database → metric → point`。metric 名为扁平字符串（如
  `station01.powerMeter.kwh`），值类型由**首次写入锁定**；point 为
  `{ timestamp(ms epoch), value(f64|i64|bool|string), quality? }`。
- **写入幂等**：`(metric, timestamp)` 重复点计入 `duplicates`，客户端可安全重试。
- **设计边界**：单节点；无 SQL / JOIN / 事务 / 多租户（隔离以“一库一目录”实现）。
- 版本 `0.1.0`，许可证 Apache-2.0；**Node ≥ 24**（源码经 Node 原生类型剥离直接运行，
  所以 `server` / `cli` 无需构建）；Python SDK 要求 CPython ≥ 3.9。

## 2. 常用命令（工作目录默认 `rtdb-node/`；Web 控制台命令在 `rtdb-web/`）

| 目的 | 命令 |
| ---- | ---- |
| 安装工作区依赖 | `npm install` |
| 类型检查 | `npm run typecheck` |
| 全量测试 | `npm test` |
| 单个套件 | `npm run test:primitives` / `npm run test:encoder` / `node --test __tests__/engine.test.ts` |
| 依赖策略校验（运行时闭包无第三方） | `npm run check:deps` |
| 生成跨运行时黄金样本（`spec/fixtures/`） | `npm run spec:fixtures`（固定输入 + 固定时钟，重复生成逐字节一致） |
| 跨运行时门禁（Go 写 → Node 读） | `npm run check:go-fixtures`（读 `rtdb-go` 的 `testdata/go-written.json` 段、`rtdbcore/wal/testdata/go-written.json` 与 `go-hash.json` 口令哈希）；Go 侧 `cd rtdb-go && go test ./...`，黄金文件用 `RTDB_GO_UPDATE_GOLDEN=1 go test ./...` 重生成 |
| API 契约元数据同步 / 校验 | **只改** `spec/api/api-docs.json` 与 `spec/api/metrics.json`（唯一 canonical）→ `npm run sync:api-contracts` 生成两侧副本（Node `packages/server/src/*.json`、Go `rtdb-go/rtdbserver/server/{apidocs,metrics}.json`）→ `npm run check:api-contracts` 逐字节校验三份一致；副本为生成产物，禁止手改。`api-docs.json` 含 2 families / 11 groups / 42 endpoints / 8 条 501；`metrics.json` 含 44 项指标（36 项双运行时、8 项 Node 独有，带 `goNote`）。Go 侧另有同名校验测试，文件缺失时跳过 |
| 构建可发布产物（仅 core、client-node） | `npm run build` |
| 基准 | `npm run bench` |
| 吞吐回归门禁（退化 >15% 失败） | `npm run bench:regression`（`-- --update-baseline` 重录基线） |
| 启动服务（源码树） | `npm start --workspace @ss/rtdb-server`（等价 `node packages/server/src/main.ts`） |
| 启动服务（仓库或发布包，推荐） | `bin\start-server.bat` |
| 生成发布包（输出到 `release\ss-rtdb-<version>\`） | `bin\build-release.bat`（可指定版本：`bin\build-release.bat 0.2.0`） |
| 生成单文件 exe（Node SEA，输出 `release\sea\rtdb-server.exe`） | `bin\build-sea.bat` |
| 构建跨后端发布包（Node / Go，可输出 zip + sha256） | `bin\publish-rtdb.bat [--backend=node/go/node,go] [--target-os=win/linux] [--arch=amd64/arm64] [--tag=v0.2.0] [--zip]`（选项见脚本文件头；发布包默认引导管理员 `admin` / `admin`，写入 `SIGN-IN.txt`） |
| 构建并上传发布包到服务器（SCP，`--restart` 完成更新） | `bin\upload-rtdb.bat --host=<host> --user=<user> --dest=<dir> --tag=v0.2.0`（可加 `--backend=go --target-os=linux --restart`；`--restart` 默认走内置安装器 `bin\lib\remote-install.sh`：停服 → 解包到 `<install-root>/releases/<version>` → 同步 `admin/dist` → 切换 `current` 软链 → 启动 → 校验 `build.version`，失败自动回滚；同名 tag 重发即覆盖安装，`--install-root=` 缺省 `/home/ss-rtdb`。设置 `RTDB_DEPLOY_RESTART_CMD` 时改用自定义命令；`RTDB_DEPLOY_*` 环境变量或 gitignore 的 `release/private/deploy.conf.json` 可作默认值，口令经 `ssh-askpass` 读取；`.sha256` 为 LF 行尾便于 Linux `sha256sum -c`，zip 由 `tar.exe` 生成、`/` 路径分隔符可在 Linux 直接解压） |
| 使用 CLI / rtdbctl 包装脚本 | `node packages/cli/src/main.ts status`、`npx rtdbctl status`、`bin\rtdbctl.bat status` |
| 运行 Smart Site 模拟客户端（写入实时数据） | `npm run demo:smart-site -- --once --verify`；Windows 包装：`bin\demo-smart-site.bat list` / `bin\demo-smart-site.bat stream 60`（见文档 10） |
| 启动演示服务器（读取 `demo/conf` 统一配置） | `bin\start-demo-server.bat`（端口被占用时 `set RTDB_PORT=6190`） |
| 压测演示服务（服务端需已启动，脚本不拉服务） | `bin\start-demo-server.bat bench <pts/s> <seconds> [客户端参数]`；变量数阶梯（1000/3000/6000/10000 指标各一库）：`bin\start-demo-server.bat vars <pts/s> <seconds>`；客户端 `--metrics <n>` 按 `#k` 后缀复制目录 |
| 远程冒烟测试（对已发布实例写入并校验模拟数据） | `bin\start-demo-server.bat remote [host[:port] 或 URL]`（默认 `https://smartsite.top:8081`、库 `smart_site_remote`，默认 1 批 44 点 + `--verify`；位置参数可写 `smartsite.top:8081`，自动补 `https://`，裸 IP 会证书校验失败；`RTDB_REMOTE_URL` / `RTDB_REMOTE_DB` 覆盖；令牌 `--token` → `RTDB_TOKEN` → `bin\rtdb.remote.token` → `RTDB_DEMO_USER`/`RTDB_DEMO_PASSWORD` 登录后铸造 `role=write` 的 `demo-remote` 令牌并缓存，避免 `console login` 单会话语义导致长跑 401） |
| 控制台开发服务器 | 在 `rtdb-web/` 下执行 `npm run dev`（Vite） |
| 构建 / 校验 Web 控制台（在 `rtdb-web/`） | `npm run build`（vue-tsc + vite build，产物 `rtdb-web/dist/`）、`npm run typecheck`、`npm test` |
| Python SDK 测试 | `cd demo/client-python` 后 `python -m pytest tests/` |
| Go SDK 测试（独立模块） | `cd demo/client-go` 后 `go test ./...`（仅标准库；`rtdb-go` 经 `replace` 引用） |

注意：`server` 与 `cli` 包**没有 `build` 脚本**（直接运行 `.ts`）；`rtdb-node` 的 `npm run build`
只构建 `core`、`client-node`，Web 控制台在独立工程 `rtdb-web/` 内构建。仓库没有 linter / formatter，
类型检查 + 测试即为质量门禁。

**SEA 单文件 exe（`bin\build-sea.bat`）要点**

- 单文件只包含代码：`admin\dist`（Web 控制台，由 `rtdb-web\dist` 复制而来）与 `rtdb-data\`（数据根）
  **按设计外置**在 exe 同目录。
- `server.ts` 用 `import.meta.url` 定位控制台，而 SEA 快照内没有模块 URL：打包时该引用被重写为
  `<exe 目录>\server\src\server.ts`，模块相对的候选路径因此落在 exe 目录内；运行期由
  `resolveAdminRoot()` 的 cwd 候选列表命中外置的 `<exe 目录>\admin\dist`（因此不要移动 `admin\` 目录）。
- 首次构建需要联网（`postject` 安装到 `bin\.sea-tools`，已 gitignore）；产物约 89 MB，
  中间产物保留在 `release\sea\.build\` 便于排查。
- 已验证：`PATH` 中不含 Node 时 exe 可独立运行，写入 / 查询 / `/admin/` 均正常。
- **重新构建前必须先停掉运行中的 `rtdb-server.exe`**：Windows 不允许覆盖正在执行的镜像，
  否则注入阶段报 `EBUSY: resource busy or locked`（脚本已给出「先停止实例再重试」的明确提示）。

## 3. 仓库布局与依赖方向

```
ss-rtdb/
├── rtdb-node/                # Node 后端 —— npm 工作区根目录（package-lock.json 已入库）
│   ├── packages/
│   │   ├── core/             # @ss/rtdb-core     引擎，零依赖（dependencies: {}）
│   │   ├── server/           # @ss/rtdb-server   HTTP 外壳，依赖 core；bin: rtdb-server
│   │   ├── cli/              # @ss/rtdb-cli      bin: rtdbctl，依赖 client-node/core/server
│   │   └── client-node/      # @ss/rtdb-client   纯 HTTP SDK，零依赖（rtdbctl 直接导入其源码）
│   ├── __tests__/            # node:test 套件（*.test.ts）+ benchmark/
│   └── scripts/              # check-runtime-dependencies.ts、check-throughput-regression.ts、sync-api-contracts.ts
├── rtdb-go/                  # Go 后端 —— 与 Node 同引擎同磁盘格式的第二实现（独立 go module，CGO_ENABLED=0）
│   ├── rtdbcore/             # 引擎：codec / format / store / wal / index / query / retention
│   ├── rtdbserver/           # HTTP 外壳：config / protocol / server / observability / auth / compat
│   ├── internal/             #   atomicfile 与 cli（rtdbctl 实现）
│   ├── cmd/rtdbctl/          #   rtdbctl 入口
│   └── conformance/          #   Go 侧格式一致性用例
├── demo/                     # 跨运行时演示资产（**非 npm 工作区**，仅仓库内使用，不进入发布包）
│   ├── client-go/            # Go SDK：独立模块 smartsite.top/ss-rtdb/demo/client-go，仅标准库
│   ├── client-python/        # ss-rtdb-client     Python SDK，仅标准库
│   ├── client-smart-site/    # Smart Site 实时数据模拟客户端（含 conf/ 统一配置）
│   ├── conf/                 # rtdb-server.json / client-smart-site.json
│   └── data/                 # 运行期数据目录（已 gitignore）
├── rtdb-web/                 # Web 控制台 —— 独立 npm 工程（自带 package.json、锁文件与构建）
│   ├── src/                  # Vue 3 + Vite 源码（只消费公开 REST API）
│   ├── tests/                # 控制台工具函数的 node:test 套件（csv / format / time range / xls）
│   └── dist/                 # 构建产物，由 /admin 提供（不入库）
├── conf/                     # rtdb-server.json —— 服务端默认配置（工作目录存在时自动加载）
├── bin/                      # 发布 / 启动批处理脚本（.bat 规则见 §4 第 10 条）
│   ├── build-release.bat     #   构建并打包到 release\ss-rtdb-<version>\
│   ├── build-sea.bat         #   生成单文件 release\sea\rtdb-server.exe（Node SEA）
│   ├── start-server.bat      #   前台启动服务（仓库与发布包通用）
│   ├── rtdbctl.bat           #   rtdbctl 包装脚本
│   ├── demo-smart-site.bat   #   Smart Site 模拟客户端包装（list/dry/once/stream/run）
│   ├── start-demo-server.bat #   启动演示服务器；bench/vars 再起压测客户端，remote 做远程冒烟
│   ├── publish-rtdb.bat      #   构建 Node / Go 发布包（zip + sha256），选项见文件头
│   ├── upload-rtdb.bat       #   构建发布包并通过 SCP 上传到服务器（--restart 走 SSH 重启）
│   ├── push-remote.bat       #   双远端推送：先推 origin（GitHub），再推 gitee（main → master）
│   ├── lib\                  #   共享子脚本：check-env.bat / push.bat / upload.bat
│   └── sea\build-sea.mjs     #   SEA 实现：esbuild bundle + --experimental-sea-config + postject
├── spec/api/                 # 跨运行时共享契约 JSON 的唯一 canonical 位置：api-docs.json / metrics.json（同步为两侧本地副本）
├── release/                  # 发布产物（build-release.bat 生成，**不入库**）
└── docs-o/                   # en/ 原始英文文档，zh/ 中文译本（逐页对应）
```

依赖方向（不得成环，引擎不得引入 HTTP 概念）：

```
cli ──┬──> server ──> core
      └──> client-node          （纯 HTTP，不含引擎）
rtdb-web ──> 公开 REST API      （纯 HTTP；不导入任何 Node 后端包）
```

`docs-e/` 是本地文档草稿目录，已被 `.gitignore` 忽略 —— **不要提交它**。

## 4. 硬约束（违反会破坏构建、发布或数据安全）

1. **运行时零依赖**：`core` / `client-node` / `server` / `cli` 只能使用 Node 内置模块
   （`node:fs`、`node:crypto`、`node:http`…）。新增第三方运行时依赖会被 `npm run check:deps`
   拒绝，需要充分理由与有记录的例外。
2. **不使用 TS `enum`**：`erasableSyntaxOnly` 已开启，请用 `as const` 对象 + 字面量联合类型
   （参见 `packages/core/src/types.ts` 的 `ValueType`）。
3. **相对导入必须带 `.ts` 扩展名**（`import { X } from './engine.ts'`），
   因为启用了 `allowImportingTsExtensions` + `rewriteRelativeImportExtensions`。
4. **类型导入用 `import type { … }`**（`verbatimModuleSyntax`）。
5. **所有代码文件必须以 Apache-2.0 文件头开始（强制，无例外）** —— 覆盖 `rtdb-node/**`、`rtdb-web/**`
   与仓库根 `demo/**` 下的
   `.ts` / `.js` / `.mjs` / `.cjs` / `.vue` / `.css` / `.html` / `.py` / `.toml`，
   测试（`__tests__/**`、`rtdb-web/tests/**`）、基准、脚本（`scripts/**`）与构建配置同样适用。新建文件的第一步
   就是写入这 4 行（注释语法按语言调整）：

   ```ts
   // Copyright (c) 2025 Smart Site Team
   // SPDX-License-Identifier: Apache-2.0
   // https://smartsite.top/
   // Contact: zkxxa@qq.com, zcwebms@gmail.com
   ```

   - 语言差异：Python / TOML / YAML 用 `#`；HTML 与 Vue 的 `<template>` 顶部用
     `<!-- … -->`；CSS 用 `/* … */`；Windows 批处理（`.bat` / `.cmd`）用 `REM`。
   - `package.json` 等 JSON 文件不能写注释，但必须在 `license` 字段声明 `Apache-2.0`。
   - 修改既有文件时不得删除或改动该文件头；新增文件必须补上。
   - 提交前自检（应无输出）：

     ```bash
     cd rtdb-node && grep -rl --include='*.ts' --include='*.vue' --include='*.py' \
       -L 'SPDX-License-Identifier: Apache-2.0' packages/*/src ../demo/client-smart-site/src __tests__ scripts
     cd ../rtdb-web && grep -rl --include='*.ts' --include='*.vue' \
       -L 'SPDX-License-Identifier: Apache-2.0' src tests
     ```

6. **错误处理**：抛 `RtdbError` 并携带 `ERROR_CODE`（`packages/core/src/errors.ts`），
   服务端经 `ERROR_CODE_HTTP_STATUS` 映射为 HTTP 状态；路由层问题用 `HttpFailure`。
   禁止抛裸字符串。
7. **数据面 API 变更必须同时改两个 SDK**（Node 与 Python 保持契约一致）。
8. **一个 `dataDir` 同一时刻只能被一个进程打开**（`{dataDir}/lock`）；`size` / `repair` /
   `restore` / `archive`、以及不带 `days` 的 `retention` 属于离线命令，必须在服务停止后执行，
   否则返回 `E_DB_LOCKED`。
9. **Python SDK 仅使用标准库**（`urllib`、`json`…），不得引入 `requests` / `numpy`。
10. **`bin/` 下的批处理脚本（`.bat` / `.cmd`）必须内容全英文 + UTF-8 编码（强制）**：
    - 注释、`echo`、错误提示、变量名等一律使用英文，**不得出现中文**（cmd 代码页差异会导致
      输出与解析乱码）。
    - 文件编码必须为 **UTF-8 且不带 BOM**（`cmd.exe` 不识别 BOM：带 BOM 时首行会变成
      `锘緻echo` 并报「不是内部或外部命令」，`@echo off` 失效、整份脚本逐行回显）；
      **禁止** GBK / ANSI、UTF-16 / UTF-16LE / UTF-16BE。
    - 行尾必须为 **CRLF**（不得写为 LF）。
    - 文件头同样使用 Apache-2.0 注释，关键字为 `REM`：

      ```bat
      REM Copyright (c) 2025 Smart Site Team
      REM SPDX-License-Identifier: Apache-2.0
      REM https://smartsite.top/
      REM Contact: zkxxa@qq.com, zcwebms@gmail.com
      ```

    - 提交前自检（`nonASCII` 必须为 0 且 `BOM=False`；含 BOM 时 `nonASCII` 会是 3，正好被这条挡下）：

      ```powershell
      Get-ChildItem bin/*.bat | ForEach-Object {
        $b = [IO.File]::ReadAllBytes($_.FullName)
        $bom = ($b[0] -eq 0xEF -and $b[1] -eq 0xBB -and $b[2] -eq 0xBF)
        "{0}: BOM={1} nonASCII={2}" -f $_.Name, $bom, ($b | Where-Object { $_ -gt 0x7F }).Count
      }
      ```

11. **代码注释一律英文（强制）**：
    - 适用范围：**全部代码文件**，包括前端 `rtdb-web/**` —— `rtdb-node/**` 下的
      `.ts` / `.js` / `.mjs` / `.vue` / `.css` / `.html` / `.py`、`rtdb-node/__tests__/**`、`rtdb-node/scripts/**`、
      `bin/**`、构建配置；含行内注释、块注释、JSDoc、模板与样式注释、构建配置说明。
      **新增文件与本次改动的代码必须使用英文注释**；历史文件中的中文注释在修改该文件时一并
      改为英文，不要求一次性重写全部存量。
    - 日志文案、错误信息、变量/函数/类型命名同样使用英文。中文只允许出现在 `docs-o/`、`docs-e/`、
      根 `README.md`、`AGENTS.md`、前端语言包 `rtdb-web/src/locales/**` 的
      **用户可见文案**、`i18n.ts` 中 `LOCALE_OPTIONS` 的本地语言名，以及测试 / 演示夹具中的中文
      **数据值**（如设备名、指标名）。
    - 注释引用既有中文文档路径时可保留路径原文（如 `docs-e/03-详细设计/...`），说明文字仍用英文。
    - 提交前对本次改动涉及的文件自检（应为空；命中即需改写为英文）：

      ```bash
      git diff HEAD --name-only -- rtdb-node rtdb-web bin \
        | grep -vE '(/locales/|src/i18n\.ts)$' \
        | xargs -r grep -nP '[\x{4e00}-\x{9fff}]'
      ```

12. **前端必须支持多语言（强制，无例外）**：
    - 所有前端界面（当前为 `rtdb-web`）的**用户可见文案**必须取自 i18n 语言资源，
      禁止在 `.vue` / `.ts` 中硬编码整句中文或英文（`console` 调试日志、`code`/`mono` 展示的
      协议字段名、HTTP 路径与错误码除外）。
    - **默认语言为英文（`en`）**，必须同时提供**中文（`zh`）**；当前语言集与 Smart Scada 对齐为 16 种：
      `en` / `zh` / `zh-TW` / `ja` / `ko` / `th` / `de` / `fr` / `ru` / `pt-BR` / `id` / `vi` /
      `es-MX` / `tr` / `ms` / `ar`，增删语言须同步 `rtdb-web/src/i18n.ts` 的 `LOCALE_OPTIONS` 与词典。
      阿拉伯语只翻译文案，页面整体保持 LTR；语言相关样式（字体栈、字距复位、局部 RTL 隔离）放在
      `rtdb-web/src/styles.css`。
      语言选择持久化在浏览器本地（`localStorage`），刷新后保持。
    - 新增/修改文案时**必须同时补齐全部语言词典的键**，每份词典都以 `Record<MessageKey, string>`
      约束于 `locales/en.ts`；缺键会导致 `vue-tsc` 失败，不允许运行时回退或抛错。
    - 提交前自检（`.vue` 模板与脚本中不应出现成句中文）：

      ```bash
      grep -rnP '[\x{4e00}-\x{9fff}]' --include='*.vue' rtdb-web/src
      grep -rnP '[\x{4e00}-\x{9fff}]' --include='*.ts' rtdb-web/src \
        | grep -v '/locales/' | grep -v 'src/i18n\.ts'
      ```

13. **功能新增与缺陷修复必须 Node / Go 双后端同步（强制，无例外）**：
    - 本仓库有两套后端实现，共用同一磁盘格式、HTTP 契约、错误码与指标目录，用户可在两者间
      无迁移切换：Node（`rtdb-node/packages/{core,server,cli,client-node}`）与
      Go（`rtdb-go/rtdbcore`、`rtdb-go/rtdbserver`、`rtdb-go/internal/cli`、`rtdb-go/cmd/rtdbctl`）。
    - 任何功能或缺陷修复落到后端时，必须**同一变更周期内改两侧对应代码并保证行为一致**：
      引擎 / 存储 / 查询 → `packages/core/src/` + `rtdb-go/rtdbcore/`；
      协议 / HTTP / 观测 → `packages/server/src/` + `rtdb-go/rtdbserver/`；
      CLI → `packages/cli/src/` + `rtdb-go/internal/cli`；
      SDK → `packages/client-node/` + `demo/client-go`（Python 见第 7 条）。
    - 两侧**测试与黄金样本同步补齐**，跨运行时一致性由 `npm run check:go-fixtures`、
      `cd rtdb-go && go test ./...`、`node conformance/run.mjs` 三门禁共同验证（见 §8 第 7 条）。
    - 确实无法同时交付时，必须在《接口矩阵》（`docs-e/01-架构设计/接口矩阵.md`）把未实现方标为
      `⬜`、在代码注释标注适用范围，并保证旧行为不变；仅改一侧而既不标注也不登记，视为变更未完成。
    - 两侧接口差异只允许出现在登记过的例外中（如 `spec/api/metrics.json` 用 `goNote` 标注的
      Node 独有指标），**不得以「另一侧以后再说」为由长期单边实现**。

## 5. 代码约定

- 编译选项（`rtdb-node/tsconfig.base.json`）：`target/lib` ES2023、`module` NodeNext、`strict`、
  `noImplicitOverride`、`noImplicitReturns`、`noFallthroughCasesInSwitch`、`noUnusedLocals`、
  `noUnusedParameters`、`useDefineForClassFields`。
- 代码中的**注释与标识符为英文**（强制口径见 §4 第 11 条）；文档内容放 `docs-o/`；
  前端文案的多语言要求见 §4 第 12 条。
- 数据类型边界：`i64` 限 ±2^53（安全整数）；`string` 值 ≤256 字节 UTF-8；指标名 ≤512 字节；
  时间戳为毫秒 epoch（行协议纳秒会被截断为毫秒）；数据库名匹配 `^[a-zA-Z][a-zA-Z0-9_]{0,62}$`。
- 查询只有四个原语：`range` / `last` / `count` / `aggregate`；`aggregate` 的 `avg` 是
  **时间加权平均**（等权平均请客户端自算 `sum / count`）。

## 6. 测试与基准

- 测试套件位于 `rtdb-node/__tests__/`，使用内置 `node:test`：`primitives`、`encoder`、`format`、
  `segment`、`segment-writer`、`segment-reader`、`wal-recovery`、`write-path`、
  `memory-index`、`pool`、`retention`、`engine`、`server`、`client`、`cli`。
- 基准在 `rtdb-node/__tests__/benchmark/`（B1 压缩、B2 吞吐、B3 区间延迟、B4 跨日、B5 端点分解、
  B6 满负载、B7 跨时间跨度查询性能、POWER-LOSS 掉电注入）。用 `RTDB_BENCH_SCALE=small npm run bench` 可缩短运行。
- 验收阈值：写入 ≥50 000 点/s 且 P99 <500 ms；16 384 点整块压缩 ≥10×；
  单指标 7 天区间查询 ≤300 ms（冷）/ ≤50 ms（热）；1 000 次掉电注入零损坏。
- Go 运行时（`rtdb-go/`）用标准 `go test`：`codec` / `format` / `store` / `wal` / `lock` / `recovery` /
  `options` / `errors` / `auth`，基准目录直接 `go test ./...`。该仓库策略是 `CGO_ENABLED=0`，
  因此 `go test -race` 不可用（需要 cgo），并发正确性靠「包内无共享可变状态 + 锁包自带互斥」保证。
- Go SDK 是独立模块（`demo/client-go/`，仅标准库）：在 `demo/client-go` 下执行 `go test ./...`；
  `rtdb-go` 通过 `require` + `replace ../demo/client-go` 引用它，`rtdb-go` 的 `go test ./...` 仍会编译该依赖。
- 跨平台环境噪声会把回归失败降级为警告，不要因此“调松”阈值。

## 7. 文档同步（强制）

- 任何行为、配置项、HTTP 接口、CLI 子命令、SDK 签名变更，都必须**同时**更新
  `docs-o/en/<页>.md` 与 `docs-o/zh/<页>.md`（两套页码一一对应：`README` + `01`…`11`）。
- 新增/删除页面时，同步更新 `docs-o/en/README.md` 与 `docs-o/zh/README.md` 的索引表，
  以及仓库根 `README.md` 的双语文档索引表。
- **每次修改任何文档都必须在被改页面末尾追加一行修订记录（强制，无例外）**：
  - 中文文档（`docs-o/zh/**`、根 `README.md`、`AGENTS.md`）→ 章节标题 `## 更新日志`；
  - 英文文档（`docs-o/en/**`）→ 章节标题 `## Revision history`。
  - 表格固定三列：中文为「日期 | 变更 | 处理模型」，英文为 `Date | Change | Model`；
    「处理模型」填写实际执行本次修改的模型名称（例如 `DeepSeek-V4.1-Flash`）。
  - 新建页面时即在末尾创建该章节并写入首行记录；**只允许追加，不得改写或删除既有历史行**。
  - 提交前自检（中文文档与英文文档的计数应分别等于文档总数）：

    ```bash
    git grep -c '^## 更新日志' -- docs-o/zh README.md AGENTS.md
    git grep -c '^## Revision history' -- docs-o/en
    ```
- 页内交叉引用使用“§N 小节名”文字描述，不要写基于英文标题生成的锚点。
- 不要把 `docs-e/`、运行时数据（`rtdb-data/`、`*.token`）、`dist/`、`node_modules/` 提交入库。

## 8. 变更工作流（检查清单）

1. 引擎行为同时改 `packages/core/src/` 与 `rtdb-go/rtdbcore/`；协议 / HTTP 同时改
   `packages/server/src/` 与 `rtdb-go/rtdbserver/`；保持引擎无 HTTP 概念（强制口径见 §4 第 13 条）。
2. 新的公开符号从对应包的 `index.ts` 导出（Go 侧为同包导出标识符）。
3. 在 `rtdb-node/__tests__/` 增加测试（新行为必须有覆盖）；Go 侧在对应包内补 `*_test.go`。
4. 若属于数据面，同时更新 Node 与 Python SDK，并同步 `demo/client-go` 的 Go SDK。
5. 新增 `rtdbctl` 子命令：在 `packages/cli/src/commands.ts` 的 `COMMANDS` 与 `USAGE_TEXT`
   中注册，并同步 `rtdb-go/internal/cli`；明确选择在线（HTTP）或离线（本地 dataDir）传输方式。
6. 更新 `docs-o/en/` 与 `docs-o/zh/` 对应页面（见 §7）。
7. 提交前运行：`npm run typecheck && npm test && npm run check:deps && npm run check:api-contracts`；
   同时执行 `npm run check:go-fixtures`、`cd rtdb-go && go test ./...`、`node conformance/run.mjs`
   （任一侧未通过即不得提交）；
   涉及写入路径、编码器、段格式或调度时加 `npm run bench:regression`。
   改动 `spec/api/**` 后必须先 `npm run sync:api-contracts` 再跑 `check:api-contracts`（副本随源码一起提交）。
   改动 `rtdb-web/` 时另行在其目录下执行 `npm run typecheck && npm test`。
8. 发布前：`npm run build`，并在 `rtdb-web/` 下 `npm run build`，并确认 Apache-2.0 文件头检查无输出。

## 9. 提交与远端推送

本仓库配置了两个远端，内容需保持一致：

| 远端 | 地址 | 分支 | 说明 |
| ---- | ---- | ---- | ---- |
| `origin` | `https://github.com/smartsite-ss/ss-rtdb.git` | `main` | 本地 `main` 跟踪 `origin/main` |
| `gitee` | `https://gitee.com/stuhu/ss-rtdb.git` | `master` | 需显式指定分支推送 |

```bash
git push                                # GitHub
git push gitee main:master              # Gitee（否则 git 会推 origin）
bin\push-remote.bat                     # 先 origin 后 gitee（main 自动映射为 master）
bin\push-remote.bat main master         # 也可显式指定本地分支与 gitee 分支
```

- **提交信息一律使用英文（强制，无例外）**，**由 AI 生成的提交标题、提交正文、PR 描述等提交相关说明同样使用英文**，
  不得使用中文或中英混写；沿用类型前缀说明变更类型，例如
  `feat(core): …`、`fix(server): …`、`docs: …`、`test: …`，细节写入英文正文。
- 若本机网络把 `github.com` 解析到不可达 IP（表现为 `Failed to connect to github.com port 443`
  或 `Recv failure: Connection was reset`），可临时绕过解析，无需改任何 git 配置：

  ```bash
  git -c "http.curloptResolve=github.com:443:140.82.113.4" push origin main
  # 备选 IP：140.82.112.4 / 140.82.114.4
  ```

## 10. 运行时注意事项

- 服务默认监听 `127.0.0.1:6180`，数据根默认 `./rtdb-data`（相对启动目录）。
  显式开启鉴权后首次启动才会生成令牌文件 `./rtdb.token`（`0600`，所有写入/查询都需要它）。
- 运行期配置文件：工作目录下的 `conf/rtdb-server.json` 存在时**自动加载**（仓库与发布包都自带，
  内容即内置默认值，可直接改）；`RTDB_CONFIG` / `--config` 指定其他文件时**取代**它而非叠加。
- `auth.enabled` 默认关闭（Web 控制台据此免登录进入 `open access`）；非回环监听必须显式开启鉴权，否则启动失败（`E_AUTH`）。开启鉴权时首启引导管理员为 `admin` / `admin`。
- 无需鉴权的观测端点：`GET /healthz`、`GET /api/v1/status`、`GET /metrics`（Prometheus）。
- Web 控制台在 `/admin/`（结尾斜杠必需；根路径 `/` 会 302 跳转过去），需先在 `rtdb-web/` 下
  执行 `npm run build`（产物 `rtdb-web/dist/`），否则返回 404。
- 已忽略的本地产物：`node_modules/`、`dist/`、`tsbuildinfo`、`*.log`、`rtdb-data/`、`demo/data/`、`*.token`、
  `coverage/`、`bench-out/`、Python 缓存目录、`docs-e/`、`release/`、`bin/.sea-tools/`。

---

## 更新日志

| 日期 | 变更 | 处理模型 |
| ---- | ---- | -------- |
| 2026-10-17 | 创建本文件（面向 AI 编码代理的仓库指南）；同日补充 §7「中文文档更新日志」规则 | DeepSeek-V4.1-Flash |
| 2026-10-17 | §4 强化「所有代码文件必须带 Apache-2.0 文件头」；§7 修订记录规则扩展至中英全部文档；补齐 `rtdb-web/index.html` 文件头 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增 §4 第 10 条：`bin/` 下 `.bat` / `.cmd` 必须全英文内容、UTF-8 编码、CRLF 行尾、`REM` 形式的 Apache-2.0 文件头；§3 布局补 `bin/`；§4 第 5 条注释语法补 `REM` | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增发布/启动脚本 `bin\build-release.bat`、`bin\start-server.bat`、`bin\rtdbctl.bat`；§2 命令表与 §3 布局同步；§10 忽略清单补 `release/`；`.gitignore` 忽略 `release/` | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增 SEA 单文件打包 `bin\build-sea.bat` + `bin\sea\build-sea.mjs`（esbuild bundle、`import.meta.url` 重写、`postject` 注入、控制台外置）；§2 补命令与 SEA 要点、§3 布局、§10 忽略 `bin/.sea-tools/` | DeepSeek-V4.1-Flash |
| 2026-10-17 | §10 补充根路径 `/` 302 跳转到 `/admin/`（修复 SEA 发布后访问站点根路径返回 `E_NOT_FOUND: Unregistered route: /`） | DeepSeek-V4.1-Flash |
| 2026-10-18 | §2 命令表与 §3 布局补充 `bin\start-demo-server.bat` 的 `vars` 子命令（1000/3000/6000/10000 指标阶梯压测）与客户端 `--metrics` 变量数缩放；详见文档 10 §3.3.1 | Step-5-Preview |
| 2026-10-17 | 新增 `packages/demo/client-smart-site` Smart Site 实时数据模拟客户端：§2 命令表、§3 布局补充；文档 10 同步 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增 `bin\demo-smart-site.bat` 包装脚本（list / dry / once / stream / run）；§2 命令表与 §3 布局同步 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增 `packages/demo/conf/` 统一配置（`rtdb-server.json`、`client-smart-site.json`）与 `bin\start-demo-server.bat`；客户端支持 `--config` / `--no-config` | DeepSeek-V4.1-Flash |
| 2026-10-17 | `workspaces` 增加 `packages/demo/*`，`check:deps` 支持嵌套工作区；§2 Python SDK 路径、§3 布局、§4 文件头自检路径同步到 `packages/demo/client-*` | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增运行期配置目录 `conf/`（`rtdb-server.json` 默认配置，工作目录存在时自动加载）；§3 布局与 §10 运行时注意事项同步 | DeepSeek-V4.1-Flash |
| 2026-10-17 | §2 SEA 要点补充：重建 exe 前必须停止运行中的实例，`bin/sea/build-sea.mjs` 对 `EBUSY` 覆盖失败给出明确提示 | DeepSeek-V4.1-Flash |
| 2026-10-17 | 演示客户端新增性能模式（`--points-per-tick` / `--rate` / `--total-points`）与 `bin\start-demo-server.bat bench`（**仅跑压测客户端，不启动服务端**，服务端由人工在外部启动）；§2 命令表与 §3 布局同步。同轮修正 §4 第 10 条：`.bat` 必须 **UTF-8 无 BOM**（cmd.exe 不识别 BOM，会导致 `@echo off` 失效） | DeepSeek-V4.1-Flash |
| 2026-10-17 | 新增文档 11「存储格式与写入路径（细化设计）」（中英对照，含索引与根 README 同步）；§7 页码范围更新为 `01`…`11` | GLM-5.3-Flash |
| 2026-10-18 | §6 基准清单新增 B7（跨时间跨度查询性能：1/5/10/20/30/50/100 天的 range/count-exact/avg/queryAt 冷热延迟与堆增量） | GLM-5.3-Flash |
| 2026-10-18 | §2 命令表与 §3 布局补充 `bin\start-demo-server.bat remote`（对已发布实例 `https://smartsite.top:8081` 写入 1 批 44 点并 `--verify`，支持 `--duration` 等持续写入与令牌三级回退）；详见文档 10 §3.5 | DeepSeek-V4.1-Flash |
| 2026-10-18 | `remote` 增加位置参数目标地址（`host[:port]` 自动补 `https://`，或完整 URL），即 `remote smartsite.top:8081 --duration 60 --interval 1000`；文档 10 §3.5 中英同步 | DeepSeek-V4.1-Flash |
| 2026-10-18 | `remote` 令牌改为“登录后铸造 `role=write` 无过期的 `demo-remote` 令牌并缓存到 `bin\rtdb.remote.token`”：`console login` 令牌单会话语义会被并发 admin 登录吊销，实测 60 s 长跑第 50 s 起全部 `401 E_AUTH`；重试等待改 `ping`（`timeout` 在 stdin 重定向时直接退出） | DeepSeek-V4.1-Flash |
| 2026-11-14 | §4 第 12 条：前端语言扩展至 14 种（en / zh / zh-TW / ja / ko / th / de / fr / ru / pt-BR / id / vi / es-MX / tr），全部词典以 `Record<MessageKey, string>` 约束；第 11 条中文豁免范围改为整个 `locales/**`，两处自检 grep 同步排除 `locales/` | DeepSeek-V4.1-Flash |
| 2026-11-14 | 新增 `bin\push-remote.bat` 双远端推送脚本（先 origin 后 gitee，main → master；含分支 / 分离 HEAD / 出站包 >50MB 守卫与 GitHub 不可达时的手动重试提示）；§3 布局同步 | DeepSeek-V4.1-Flash |
| 2026-11-14 | §4 第 11 条改为「代码注释一律英文」，覆盖前端 `rtdb-web/**`，自检改为只检查本次改动文件并排除语言包与 `i18n.ts` 的本地语言名；§9 明确提交信息（含 AI 生成的提交标题 / 正文 / PR 描述）一律英文，不得中英混写；同步清理 `commands.ts`、`App.vue`、`LoginView.vue` 中的既有中文注释 | DeepSeek-V4.1-Flash |
| 2026-12-05 | 仓库结构升级为双运行时布局：Node 工作区由 `src/` 迁至 `rtdb-node/`，Web 控制台由 `packages/admin` 独立为 `rtdb-web/` 工程（自带 `package.json`、锁文件与构建）；相关命令与路径同步更新 | DeepSeek-V4.1-Flash |
| 2026-12-05 | §2 新增「生成跨运行时黄金样本」命令 `npm run spec:fixtures`（`rtdb-node/scripts/gen-spec-fixtures.ts`，产物为 `spec/fixtures/` 文本样本）；同轮交付 `spec/` 契约层（格式/HTTP/配置/CLI）与 `rtdb-go` 解码原型 | DeepSeek-V4.1-Flash |
| 2026-12-05 | §2 新增「跨运行时门禁（Go 写 → Node 读）」命令 `npm run check:go-fixtures`（`rtdb-node/scripts/check-go-fixtures.ts`，解码 `rtdb-go/rtdbcore/store/testdata/go-written.json` 并用 Node 校验 `rtdb-go/rtdbserver/auth/testdata/go-hash.json`）；Go 侧补段写入器与 RFC 7914 scrypt，`spec/format/segment-v1.md` v1.1 明确 codec 选择为写入方本地策略 | DeepSeek-V4.1-Flash |
| 2026-12-05 | §2 跨运行时门禁补充 WAL 样本；§6 增加 Go 运行时测试说明（`CGO_ENABLED=0` 下 `-race` 不可用）；同轮完成 G1a 剩余：`rtdbcore/wal`（安全点/接管批次/半行）、`rtdbcore/lock`、`rtdbcore/recovery`、`rtdbcore/options.go`、`rtdbcore/errors`、`internal/atomicfile`，新增 WAL 黄金样本与 Node 解析门禁 | DeepSeek-V4.1-Flash |
| 2026-12-05 | G1b 首步「引擎装配」：`rtdb-go/rtdbcore` 新增 `types/`、`engine.go`、`writer.go`、`aliases.go`，`store` 增加追加式段写入器（`Appender`）与块索引扫描（`ScanBlockRefs`），`format` 增加 `ParseBlockHeaderPrefix`，`errors` 增加 `HTTPStatus/StatusOf`；矩阵 `LIB-01..04/11..14/24/25` 转 ✅（Go ✅16 / 待开发 98）；`Options.WALEnabled` 改为 `WALDisabled`（零值=启用） | DeepSeek-V4.1-Flash |
| 2026-12-05 | G1b 查询与运维层收尾（Go 运行时）：`rtdb-go` 新增 `rtdbcore/{index/memory.go,query.go,stats.go,backup.go,retention/*}`，落地查询四原语 + `queryAt`（块索引快照 + 解码 LRU + 合并游标 + 流式聚合）、`DatabaseStats`/`Stats`/`RunRetention`/`Backup`/`Restore` 与 `retention.json`/`quality.json`/USTAR+gzip 归档；新增 Node 写段 → Go 查询逐点对账门禁（消费 `spec/fixtures/segment/basic.json`）；接口矩阵升至 v2.0（Go ✅ 33 / ⬜ 81），`go test ./...` 与 `npm run check:go-fixtures` 全绿 | GLM-5.3-Flash |
| 2026-12-05 | G2 全量落地（Go 运行时）：`rtdb-go` 新增 `rtdbserver/{config,protocol,server,observability,static}`、`rtdbserver/compat`、`client`（Go SDK）与 `internal/cli` + `cmd/rtdbctl`（`rtdbctl` 13 项子命令，退出码 0/1/2、`--json`、离线命令走数据根锁）；仓库根新增 `conformance/`（5 个格式用例 + 双端运行器 `node conformance/run.mjs`，Node 半边 `rtdb-node/__tests__/conformance.format.test.ts`）；接口矩阵升至 v2.1（Go ✅ 109 / 🟡 3 / ⬜ 2 / ➖ 7） | GLM-5.3-Flash |
| 2026-12-05 | `bin/` 脚本按功能拆分：新增 `bin\lib\check-env.bat`（node / go / git / scp / ssh 统一检查）、`bin\lib\push.bat`（双远端推送实现）、`bin\lib\upload.bat`（SCP 上传）；`push-remote.bat` 改为薄包装，`publish-rtdb.bat` 改用共享检查；新增 `upload-rtdb.bat`（构建 + 上传 + 可选 SSH 重启）；§2 命令表与 §3 布局同步 | DeepSeek-V4.1-Flash |
| 2026-12-05 | 发布包凭据统一为 `admin` / `admin`：`publish-rtdb-gen.mjs` 改写打包后的 `conf/rtdb-server.json` 的 `auth.bootstrapUsername/bootstrapPassword` 并生成 `SIGN-IN.txt`；Go 运行时 `rtdbctl serve` 补齐引导管理员（与 Node `ensureBootstrapAdmin` 对齐）及空 `auth.usersFile/tokensFile` 回退到 `{dataDir}/rtdb-users.json`、`rtdb-tokens.json`；新增两项 Go 单测，`go test ./...` 全绿 | DeepSeek-V4.1-Flash |
| 2026-12-06 | §4 第 12 条：前端语言集与 Smart Scada 对齐扩展至 16 种（新增 `ms` / `ar`），并说明阿拉伯语只翻译文案、页面保持 LTR，语言相关样式集中在 `rtdb-web/src/styles.css` | DeepSeek-V4.1-Flash |
| 2026-12-05 | `/api/docs` 元数据改为跨运行时共享 JSON：canonical `rtdb-node/packages/server/src/api-docs.json`（2 families / 11 groups / 38 endpoints / 8 条 501），Node 以 `import … with { type: 'json' }` 加载、Go 用 `//go:embed` 加载同一份副本；新增 `npm run sync:api-docs` / `npm run check:api-docs` 与 Go 侧字节一致性测试；两运行时 HTML 逐字节一致、OpenAPI 深度等价 | DeepSeek-V4.1-Flash |
| 2026-12-05 | 错误码与指标目录改为跨运行时共享：新增 `__tests__/contract.errors.test.ts` 对照 `spec/http/errors.json` 校验 Node 核心/服务层错误码与 HTTP 状态（Go 侧同步扩展 `StatusOf` 断言）；新增 canonical `packages/server/src/metrics.json`（42 项，34 项双运行时共享、8 项 Node 独有）与 `npm run sync:api-metrics` / `npm run check:api-metrics`，Node/Go 的 `/metrics` 名称、HELP、TYPE 均由目录驱动，输出与改造前一致 | DeepSeek-V4.1-Flash |
| 2026-12-05 | API 契约 JSON 收敛到唯一 canonical 目录 `spec/api/`（`api-docs.json` / `metrics.json`）：新增 `rtdb-node/scripts/sync-api-contracts.ts` 统一生成 Node 包源码副本与 Go `//go:embed` 副本，`npm run sync:api-docs` / `sync:api-metrics` 四个脚本合并为 `sync:api-contracts` / `check:api-contracts`，删除 `sync-api-docs-json.ts` / `sync-api-metrics-json.ts`；Go 侧一致性测试改为对照 `spec/api/*.json`；§2 命令表与 §3 布局同步 | DeepSeek-V4.1-Flash |
| 2026-12-05 | 细化 §2「API 契约元数据同步 / 校验」说明：明确 `spec/api/**` 为唯一可改位置、副本为生成产物禁止手改、`sync → check` 的先后顺序与两端副本路径；§8 提交前检查加入 `npm run check:api-contracts`，并要求改动 `spec/api/**` 后先同步再校验 | DeepSeek-V4.1-Flash |
| 2026-12-05 | Go SDK 迁至仓库根 `demo/client-go/` 并成为独立模块 `smartsite.top/ss-rtdb/demo/client-go`（仅标准库）：`rtdb-go/go.mod` 增加 `require` + `replace ../demo/client-go`，`internal/cli` 导入路径同步；§2 新增 Go SDK 测试命令、§3 布局与 §6 测试说明更新 | DeepSeek-V4.1-Flash |
| 2026-12-05 | 跨运行时演示资产移出 `rtdb-node/packages/demo`：`client-python` / `client-smart-site` / `conf` 迁至仓库根 `demo/`，Node SDK 留在 `rtdb-node/packages/client-node`（`rtdbctl` 源码级导入）；`workspaces` 收窄为 `packages/*`，`data` 改为 `demo/data`；§2 Python SDK 路径、§3 布局、§4 文件头自检、§10 忽略清单与两个 `bin` 演示脚本同步 | DeepSeek-V4.1-Flash |
| 2026-12-06 | §10 同步 `auth.enabled` 默认关闭（Web 免登录）与开启鉴权时的 `admin` / `admin` 引导账号；Node/Go 内置默认值、运行期配置、schema、登录表单与 16 种语言提示一并调整 | Tencent Hunyuan Hy |
| 2026-12-07 | 新增 §4 第 13 条「功能新增与缺陷修复必须 Node / Go 双后端同步」：给出引擎 / 协议 / CLI / SDK 两侧路径映射、门禁三重验证、单边交付时须在《接口矩阵》标 `⬜` 并注明适用范围；§8 检查清单第 1/2/3/4/5/7 条同步改为双运行时口径 | DeepSeek-V4.1-Flash |
| 2026-12-07 | 首部英文摘要补「Node / Go 双后端同变更集交付」提示；§3 布局补 `rtdb-go/`（rtdbcore / rtdbserver / internal / cmd / conformance），与 §4 第 13 条路径映射对齐 | DeepSeek-V4.1-Flash |
| 2026-12-12 | §2 上传命令补充 gitignore 的 `release/private/deploy.conf.json` 私有部署配置与 `ssh-askpass` 口令读取；新增 `bin\lib\ssh-askpass.bat` | Tencent Hunyuan Hy |
| 2026-12-12 | 修正 `bin\publish-rtdb.bat` 的 `.sha256` 为 LF 行尾，避免 Linux `sha256sum -c` 把 CR 当作文件名；同步 §2 命令说明 | Tencent Hunyuan Hy |
| 2026-12-12 | `bin\publish-rtdb.bat` 改用 Windows `tar.exe` 生成 zip，条目使用 `/` 路径分隔符，避免 Linux 解压出反斜杠文件名；§2 命令说明同步 | Tencent Hunyuan Hy |
| 2026-12-12 | 启动 WAL 重放改为 64K 点分批（Go `rtdbcore/engine.go`、Node `packages/core/src/engine.ts`），最后统一 flush 并完成收养批次；避免大崩溃窗口在内存中复制整份 WAL；文档 11 中英同步 | DeepSeek-V4.1-Flash |
| 2026-12-12 | Go `rtdbctl serve` 优雅退出修正：关闭监听导致的 wrapped `net.ErrClosed` 视为正常，SIGINT/SIGTERM 退出码 0；文档 03 中英同步 | DeepSeek-V4.1-Flash |
| 2026-12-14 | 新增 `bin/lib/remote-install.sh`（服务器端覆盖式安装器：停服→换 release→同步控制台→切软链→启动→版本校验，失败回滚）；`bin\upload-rtdb.bat --restart` 默认改走该安装器，新增 `--install-root` / `RTDB_DEPLOY_INSTALL_ROOT` / 私有配置 `deploy.installRoot`，`RTDB_DEPLOY_RESTART_CMD` 仍可覆盖；§2 命令表同步 | DeepSeek-V4.1-Flash |
| 2026-12-15 | 写入路径两项修正（Node / Go 同步）：① 一次 flush 的块先全部编码、再按数据日升序追加，跨零点只在日边界滚动一次（原先每指标在两天目录各留一个 4 KB 单块段，实测每天每库 130–360 个）；② WAL 安全点解卡——连续 12 次兜底 sweep 队首批次仍未完成时强制冲刷阻塞指标（可低于 `blockMinPoints`），避免停更指标把整段 WAL 钉死（公网实例一天积攒 1 GB）；文档 08 / 11 中英同步 | DeepSeek-V4.1-Flash |
| 2026-12-15 | 数据库详情 `days[].files[]` 新增 `modifiedAt`（文件 mtime，毫秒 epoch）：Node `packages/core/src/size.ts` 与 Go `rtdbcore/retention/size.go` / `rtdbserver/server/handlers.go` 同步，`spec/api/api-docs.json` 字段摘要更新；Web 控制台数据库面板的文件弹窗新增「修改时间」列（16 种语言补齐），旧服务端不带该字段时显示 `—` | DeepSeek-V4.1-Flash |
| 2026-12-15 | 新增磁盘监控：配置段 `monitor`（`diskPath` / `diskWarnPercent` 70 / `diskCriticalPercent` 80，1..100 钳制，Node/Go + schema + conf），`GET /api/v1/status` 新增 `disk` 块（不可测为 `null`）、`/metrics` 新增 5 个 `rtdb_disk_*` 指标族（Node/Go 同步）；Node/Go SDK 解析 `disk`、两侧 CLI `status` 增加磁盘行；Web 状态页新增「磁盘空间」分组与预警/紧急横幅（16 种语言补齐）；文档 02 / 04 / 07 / 08 中英同步并新增 08 §9.1 磁盘告警与 `wal.outstandingBatches` / `segments.bytesToday` 监控基线 | DeepSeek-V4.1-Flash |
| 2026-12-16 | P0 压缩率优化第 1 项（Node / Go 同步）：WAL 安全点解卡按指标区分「停更」与「仍在增长」——连续 12 次 sweep 缓冲点数不变才强制冲刷，增长指标继续积累到 `blockMinPoints` 成正常块，长期低增长最多保留 180 次 sweep（约 15 分钟）；避免健康指标每 60 秒被打散成 ~90 点的小块；文档 08 / 11 中英同步 | Tencent Hunyuan Hy |
| 2026-12-19 | 数据库详情新增 `metadataFiles[]`（库根 `metrics.json` / `quality.json` / `retention.json` 的 `name` / `bytes` / `modifiedAt`）：Node `size.ts` 与 Go `retention/size.go` + `rtdbserver/server/handlers.go` 同步，Web 控制台展开区新增「数据库元数据文件」分区（16 种语言补齐）；`spec/api/api-docs.json` 与文档 04 / 07 中英同步 | Tencent Hunyuan Hy |
| 2026-12-19 | 新增 `GET /api/v1/databases/{db}/metadata/{file}` 下载端点（白名单 `metrics.json` / `quality.json` / `retention.json`，`query` 权限，附件响应）：Node / Go 双端同步，Web 元数据文件表新增「下载」按钮（16 种语言补齐）；`api-docs.json` 端点计数 38 → 39，文档 04 / 07 中英同步 | Tencent Hunyuan Hy |
| 2026-12-19 | 逐指标元数据（名称 / 探测值类型 / 显示名 / 单位 / 标签）：`metrics.json` 格式 v1 → v2 新增 `metricInfo` 并纳入指纹（修复 Go `valueType:null` 读取与写缓冲指标漏报两处 bug），新增 `GET` / `PUT /api/v1/metrics/{db}/metadata` 端点；Node `engine.ts`/`server.ts`、Go `daymetrics.go`/`handlers.go` + SDK（Node/Go/Python）双端同步，Web 指标清单新增 Label / Unit / Tags 列与编辑弹窗（16 种语言补齐）；`api-docs.json` 端点计数 39 → 41，黄金样本重生成，`spec/format/database-metrics-v1.md` 升级至 v2.0，文档 04 / 07 中英同步 | Tencent Hunyuan Hy |
| 2026-12-28 | 优化方案 P0/P1 首批落地（Node / Go 同步）：新增只读块级诊断 `rtdbctl diagnose [<db>] [--json]`（核心 `diagnoseDataRoot` / `DiagnoseDataRoot`，不加锁）；新增 `write.receivedTime`（默认 `true`，`false` 时新块省略 16 B 接收窗）及配置 / schema / conf / 环境变量 `RTDB_WRITE_RECEIVED_TIME`，Go `rtdbctl serve` 补齐写配置到引擎选项映射；新增 `POST /api/v1/query/batch`（`metricNames` 和/或元数据 `tagFilter` 多指标执行同一原语，支持 `groupBy`，`missing` 容错，`spec/api/api-docs.json` 端点 41 → 42）；Node / Go / Python SDK 新增 `queryBatch` / `query_batch` 与原子快照 `writeSnapshot` / `write_snapshot`（Go SDK `QueryBatch` / `WriteSnapshot`）；文档 02 / 03 / 04 / 05 / 08 / 11 与 `spec/cli/commands.md` 中英同步 | DeepSeek-V4.1-Flash |
| 2026-12-28 | 定时 rollup（优化方案 §9.2.4，Node / Go 同步）：新增配置段 `rollup`（`enabled` 默认 `false`、`targetDatabase` 默认 `rollup`、`sourceDatabases` 留空取全部非目标库、`windowMs`/`intervalMs`/`lookbackWindows`、`aggregate` 默认 `avg`）与 7 个 `RTDB_ROLLUP_*` 环境变量；引擎 `runRollup`（Node）/`RunRollup`、`RunRollupAt`（Go）按 epoch 对齐重算尾部完整窗口并幂等写入汇总库（同 metric 名 f64 v1 块、复制 label/unit/tags 元数据、仅数值指标），Go 后台循环同步补齐每小时 retention 扫描；同步 schema、conf、文档 02 / 08 中英 | DeepSeek-V4.1-Flash |
| 2026-12-28 | P1 剩余优化（Node / Go 同步）：持久化标签倒排索引 `{db}/tag-index.json`（由 `metrics.json` 派生、指纹校验、缺失/过期按需重建，纯 `tagFilter` 批量查询直接读取，显式名+标签过滤先按别名解析）；指标别名 `{db}/aliases.json` + 离线 `rtdbctl alias <db> [<old> <new>] [--remove <old>]`（读侧传递重定向全部查询原语与 `hasMetric`、结果保留请求名、备份携带、恢复清缓存、拒绝成环）；`retention.json` 可选 `prefixes` 按指标前缀保留（最多 256 条、最长匹配生效）与离线 `rtdbctl compact <db> [<yyyyMMdd>] [--expire]`（干跑默认、按块重写段仅丢弃过期指标块、原子替换 `.seg`/`.idx`、无剩余段删除整日、WAL 非空日跳过、刷新派生指标清单，干跑亦持数据根锁）；`spec/format/files-v1.md` v1.3、`spec/cli/commands.md` v1.6/v1.7、文档 02/03/04/06/08/11 中英同步 | DeepSeek-V4.1-Flash |
| 2026-12-29 | 格式版本 2 可选写入（Node / Go 同步，默认仍 v1）：`spec/format/segment-v2.md`（`SSRTDB02`、字典索引区、v2 不写 `.idx` 镜像、稀疏质量段 bit4 与 `reserved` 长度、引擎默认省略接收时间窗）、`spec/format/{constants.json,files-v1.md,README.md}`、`spec/fixtures/segment/v2.json` 与 `FMT-SEG-02` 跨运行时用例；配置 `write.formatVersion` / `RTDB_WRITE_FORMAT_VERSION`（仅 `2` 选择 v2）；恢复/诊断/压缩/列段适配 v2；新增 `rtdb-node/__tests__/format-v2.test.ts`、`rtdb-go/rtdbcore/format/format_v2_test.go`、`rtdb-go/rtdbcore/format_v2_test.go` 与两侧配置测试；`docs-o` 02/08/11 中英与 `docs-e` 压缩率设计说明 v1.1、每日保存量对比 v1.8 同步 | DeepSeek-V4.1-Flash |
| 2026-12-29 | 块尺寸可观测性（Node / Go 同步）：`/metrics` 新增 `rtdb_block_points`（`histogram`，分桶 64/256/1024/4096/16384/65536/+Inf）与 `rtdb_block_avg_points`（`gauge`），统计引擎本次打开以来追加到段的块点数分布、总量、块数与均值；`spec/api/metrics.json` 42 → 44 项（36 项双运行时、8 项 Node 独有）并同步两侧副本；Node `SegmentWriter` 回调 / `EngineStats.blocks` 与 Go `writer.onBlockAppended` / `EngineStats.Blocks` 对齐，补充 Node/Go 引擎与 `/metrics` 测试；文档 04 / 08 中英同步 | DeepSeek-V4.1-Flash |
| 2026-12-29 | 离线重封块（Node / Go 同步）：新增 `rtdbctl reblock <db> [<yyyyMMdd>] [--apply] [--target-points <n>] [--format-version <1|2>]`，核心 `reblockDatabase`（Node `packages/core/src/reblock.ts`）/ `ReblockDatabase`（Go `rtdbcore/reblock.go`）：读出所选日段全部点逐块校验 CRC、按时间戳排序去重后按目标块大小重新编码，在库目录临时目录生成段并备份替换（失败回滚）；WAL 非空或含 `bfill.seg` 的日跳过；重封块省略接收时间窗并清除回填标志；完成后刷新派生指标元数据；干跑也持数据根锁；`spec/cli/commands.md` v1.8、文档 03 中英同步；测试 `reblock.test.ts` / `rtdbcore/reblock_test.go` / `internal/cli/reblock_test.go` | DeepSeek-V4.1-Flash |
| 2026-12-29 | 服务端配置与发布包默认写入格式切换为 v2（Node / Go 同步）：`write.formatVersion` 默认由 `1` 改为 `2`（Node `packages/server/src/config.ts`、Go `rtdbserver/config/config.go`），显式 `1` 可回退 v1，非法值回退 `2`；嵌入式引擎直接调用默认仍为 `1`；`conf/rtdb-server.json`、`demo/conf/rtdb-server.json` 与 `spec/config/rtdb-server.schema.json` 同步；文档 02 / 11 中英与 `spec/format/segment-v2.md` v1.1 更新 | DeepSeek-V4.1-Flash |
| 2026-12-29 | 写入点 `name` 自动落库到指标元数据（Node / Go 同步）：JSON 写点新增可选 `name`（如 `deviceName.tagName`），首次写入时填充 `{db}/metrics.json` 中该指标空的 `metricInfo[].label`（首个名称生效、不覆盖已有/PUT 展示名，稳态零额外磁盘 I/O）；Node `types.ts`/`json-codec.ts`/`engine.ts`、Go `types/types.go`/`protocol/json.go`/`rtdbcore/engine.go`+`daymetrics.go` 双端对齐；三端 SDK（Node `ClientWritePoint.name`、Python `WritePoint.name`、Go `WritePoint.Name`）同步；`spec/api/api-docs.json`、`spec/format/database-metrics-v1.md` v2.1、文档 04 / 05 中英同步 | Tencent Hunyuan Hy |
| 2026-12-29 | 修复 Go 侧 `GET`/`PUT /api/v1/metrics/{db}/metadata` 响应字段大小写：`store.DatabaseMetricInfo` 补 JSON tag 输出小写 `name`/`valueType`/`label`/`unit`/`tags`，与 Node、API 契约及 Web 控制台对齐（磁盘 `metrics.json` 由手写编码器生成，不受影响）；新增 HTTP 字段断言测试 | Tencent Hunyuan Hy |
