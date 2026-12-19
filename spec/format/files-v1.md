# 数据目录与文件格式 v1

> 版本 v1.2 · 2026-12-19 · `formatVersion` = 1 · 常量见 [`constants.json`](./constants.json) 的 `files` / `auth` 段
>
> 本文件定义段文件与 WAL 之外的**全部落盘对象**：目录布局、命名规则、锁文件、数据库级策略文件、
> 认证文件（静态令牌 / 用户 / API 令牌）、归档与备份布局。段文件与 WAL 分别见
> [`segment-v1.md`](./segment-v1.md) 与 [`walfile-v1.md`](./walfile-v1.md)。

---

## 1. 目录布局

```
{dataDir}/
├── lock                              # 数据根独占锁（JSON，短期存在）
├── {database}/                       # 库目录，名称见 §2
│   ├── compat.json                   # 预留：数据目录版本（G1 起写入）
│   ├── retention.json                # 可选：本库保留天数
│   ├── quality.json                  # 可选：本库质量落盘策略
│   ├── metrics.json                  # 可选：库级指标清单（派生缓存，见 database-metrics-v1.md）
│   ├── {yyyyMMdd}/                   # 日目录，本地时区
│   │   ├── {yyyyMMdd}-{NNN}.seg
│   │   ├── {yyyyMMdd}-{NNN}.idx      # 仅封口段
│   │   ├── {yyyyMMdd}.metrics        # 可选：日指标清单（派生缓存，见 day-metrics-v1.md）
│   │   └── {yyyyMMdd}.wal
│   └── …
└── archive/
    └── {database}/{yyyyMMdd}.tar.gz  # 归档日目录（archiveDir 可改写归档根）
```

`{dataDir}` 下的其它文件（备份目录、日志、`.tmp` 残留）不参与数据语义，扫描时必须忽略。
**一个数据根同一时刻只允许一个进程打开**（`lock`），见 §3。

## 2. 命名规则

| 对象 | 规则 |
| ---- | ---- |
| 数据库名 | `^[a-zA-Z][a-zA-Z0-9_]{0,62}$`（1..63 字符，字母开头） |
| 用户名 | `^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$`（1..64 字符，字母开头） |
| 日目录 | `^[0-9]{8}$`，`yyyyMMdd`，**服务端本地时区** |
| 段文件 | `{yyyyMMdd}-{NNN}.seg`，`NNN` 为 `001..999` |
| 索引镜像 | 与段同名 `.idx` |
| 回填段 | `{yyyyMMdd}.bfill.seg` / `{yyyyMMdd}.bfill.idx`（v0.1.0 不写） |
| 日指标清单 | `{yyyyMMdd}.metrics`（可选派生缓存，可删除可重建，见 [`day-metrics-v1.md`](./day-metrics-v1.md)） |
| 库级指标清单 | `{database}/metrics.json`（可选派生缓存，可删除可重建，见 [`database-metrics-v1.md`](./database-metrics-v1.md)） |
| WAL | `{yyyyMMdd}.wal` |
| 归档 | `{yyyyMMdd}.tar.gz`，内部条目以 `{yyyyMMdd}/` 为前缀 |

日期号必须是**十进制数值**（`20261205`），不是字符串拼接；文件名日期与所在日目录必须一致。
序号用字典序即时间序，超过 999 时先滚动到新的一天或拒绝写入（v1 上限）。

## 3. 数据根锁 `lock`

- 内容：JSON 对象 `{"processId": 1234, "acquiredAt": 1699999999999}`，单行或格式化均可，读取方按 JSON 解析。
- 获取：以 **`O_CREAT | O_EXCL`（`wx`）** 创建后立即写入并 fsync；先探测后创建会留下竞态窗口。
- 冲突：文件存在且 `processId` 存活 → `E_DB_LOCKED`；进程已死（`ESRCH`）或 pid 非法 → 回收陈旧锁后重试。
- 存活判定：`kill(pid, 0)` 成功或返回 `EPERM` 视为存活；`ESRCH` 及其它错误视为已死。
- 释放：正常关闭时删除；崩溃遗留由下次启动回收。**释放前不得删除不属于自己的锁**（同进程多实例需共享引用计数）。

## 4. 数据库级策略文件

两者都位于**库目录根部**，都是「tmp + rename」原子写入；解析失败时**回退到全局默认**而不是报错（避免一个坏文件阻塞整库）。

### 4.1 `retention.json`

```json
{ "retentionDays": 30 }
```

- `retentionDays` 为非负整数，读取时钳位到 `0..3650`；`0` = 永久保留。
- 字段缺失/类型不符/JSON 损坏 → 视为未设置（沿用全局 `retentionDays`）。
- 写入内容固定为 `{"retentionDays":N}\n`（单行 + 换行）。

### 4.2 `quality.json`

```json
{ "store": "good-uncertain" }
```

- `store` ∈ `all` / `good-uncertain` / `good`；其它值视为未设置（沿用全局 `quality.store`）。
- 本文件只覆盖**落盘阈值**（`store`），不覆盖拒绝行为（`quality.onReject` 仍是服务级配置）。

## 5. 认证文件

### 5.1 静态令牌 `rtdb.token`

- 默认路径 `./rtdb.token`（相对进程工作目录），可由 `auth.tokenFile` 改写。
- 内容：**64 个十六进制字符**（32 随机字节）+ 一个 `\n`；读取时 `trim()`。
- 权限：创建时请求 `0600`（Windows 上 POSIX 位不可用，失败可忽略）。
- 生成时机：`auth.token` 为空且文件不存在或为空；此后启动直接复用文件内容。

### 5.2 用户库 `rtdb-users.json`

默认路径 `{dataDir}/rtdb-users.json`，`auth.usersFile` 可改写。

```json
{
  "users": [
    {
      "username": "admin",
      "role": "admin",
      "passwordHash": "scrypt$16384$8$1$<saltHex>$<hashHex>",
      "enabled": true,
      "createdAt": 1699999999999,
      "updatedAt": 1699999999999
    }
  ]
}
```

- `role` ∈ `admin` / `write` / `readonly`：`admin` → query+write+admin，`write` → query+write，`readonly` → query。
- 口令只以 scrypt 串保存，**永不出现明文**；格式见 §6。
- 结构性非法条目在加载时被**跳过**（不中断整库）；未知字段忽略。
- 首次启动且用户库为空时，若 `auth.bootstrapUsername` 非空，按 `auth.bootstrapPassword` 创建引导管理员。

### 5.3 API 令牌库 `rtdb-tokens.json`

默认路径 `{dataDir}/rtdb-tokens.json`，`auth.tokensFile` 可改写。

```json
{
  "tokens": [
    {
      "tokenId": "0f0b0c1a-6c2c-4c39-9d3e-4f1e6a1b2c3d",
      "user": "demo",
      "role": "write",
      "tokenHash": "<sha256 hex of the plaintext token>",
      "label": "demo-remote",
      "createdAt": 1699999999999,
      "expiresAt": null,
      "revokedAt": null
    }
  ]
}
```

- 明文令牌**只在签发时返回一次**，落盘只有 SHA-256（hex，小写）。
- `expiresAt` / `revokedAt` 为 `null` 表示「永不过期 / 未吊销」，否则为 ms epoch。
- `lastUsedAt` 只存在于进程内（用于使用统计），**不落盘**，读取方不得依赖该字段。
- 吊销是软删除（写 `revokedAt`），记录保留以便审计；`DELETE /api/v1/admin/tokens/:id` 返回 `{ok:true}`。

## 6. 口令哈希串

```
scrypt$16384$8$1$<saltHex>$<derivedKeyHex>
```

| 位置 | 含义 |
| ---- | ---- |
| 第 1 段 | 固定 `scrypt` |
| 第 2..4 段 | `N`（CPU/内存代价）= 16384、`r`（块大小）= 8、`p`（并行度）= 1 |
| 第 5 段 | 盐，16 字节的十六进制（32 字符），随机生成 |
| 第 6 段 | 派生密钥，64 字节的十六进制（128 字符） |

- 算法为 RFC 7914 scrypt（PBKDF2-HMAC-SHA256 + Salsa20/8 ROMix + PBKDF2 收尾），密钥长度取第 6 段字节数。
- 校验用**常量时间比较**；段数不为 6、首段不是 `scrypt`、段 2..4 非整数、hex 非法一律判定失败。
- 内存上限 64 MiB（`128 * N * r` ≈ 16 MiB，留足余量）。

## 7. 归档与备份

### 7.1 日归档

- 归档根：`archiveDir`（配置为空时用 `{dataDir}/archive`），落地 `{archiveRoot}/{database}/{yyyyMMdd}.tar.gz`。
- 归档内容：该日目录下所有文件，条目名为 `{yyyyMMdd}/{文件名}`；gzip 压缩，USTAR 格式。
- 还原：条目前缀 `{yyyyMMdd}/` 被剥离后写回目标日目录，**归档字节即还原字节**。

### 7.2 备份目录

```
{targetDir}/{database}/
├── {yyyyMMdd}/…            # 完整备份：全部日目录
├── retention.json          # 存在时一并复制
├── quality.json            # 存在时一并复制
└── manifest.json           # 仅范围备份写入
```

`manifest.json`（仅范围备份）：

```json
{
  "version": 1,
  "tool": "ss-rtdb",
  "database": "plant_a",
  "mode": "range",
  "startDay": 20261201,
  "endDay": 20261205,
  "days": [20261201, 20261202],
  "createdAt": "2026-12-05T08:00:00.000Z"
}
```

- 无 `manifest.json` 的备份按**整库替换**恢复；有清单的按**按日合并**恢复（只覆盖清单列出的日期），
  合并不删除范围外的数据，完成后删除清单文件，避免元数据进入数据根。
- `createdAt` 是 ISO-8601 UTC 字符串（与其它文件里的 ms epoch 不同，不要混用）。

## 8. 日指标清单 `{yyyyMMdd}.metrics`

- 日目录内可存在一个 `{yyyyMMdd}.metrics` 紧凑 JSON 文件，记录该日所有段文件出现过的去重指标名；
  它是**派生缓存**，段文件才是唯一事实来源，删除后由引擎按需重建。
- 路径、JSON 布局（`version` / `day` / `fingerprint` / `metrics`）、段指纹算法、校验与容错重建规则、
  写回条件（仅非今天的非活动日）与版本策略见 [`day-metrics-v1.md`](./day-metrics-v1.md)。
- 该文件不参与 `.seg` / `.idx` / `.wal` 的读取与格式校验；不识别它的旧实现按未知文件忽略。

### 8.1 库级指标清单 `metrics.json`

- 库目录下可存在一个 `metrics.json` 紧凑 JSON 文件，聚合全部已落盘日级清单的指纹与指标名并集；
  它是**二级派生缓存**，段文件与日级清单才是事实来源，删除后由引擎按需重建。
- 路径、JSON 布局（`version` / `database` / `days` / `metrics` / `fingerprint`）、库级指纹算法、
  校验规则、级联更新顺序与范围重建接口见 [`database-metrics-v1.md`](./database-metrics-v1.md)。
- 该文件不参与备份范围清单（`manifest.json` 的 `days` 仍只列日目录）；整库备份会随库目录整体复制，
  恢复后立即重建。

## 9. 原子写入约定

所有小型配置文件（策略、用户、令牌、清单、`.idx`）统一使用：

1. 写同目录临时文件 `<目标>.tmp`；
2. `fsync` 临时文件；
3. `rename` 覆盖目标（同卷原子）；
4. 失败时删除临时文件并报 `E_IO`。

JSON 文档统一 `2` 空格缩进 + 结尾换行；单行策略文件（`retention.json`、`quality.json`）与派生指标清单
（`{yyyyMMdd}.metrics`、`metrics.json`，单行紧凑 JSON 无结尾换行）除外。
扫描器必须忽略 `*.tmp`——它不匹配任何正式文件名。

## 10. 尚未写入的文件

| 文件 | 计划 | 现状 |
| ---- | ---- | ---- |
| `{dataDir}/compat.json` 或 `{database}/compat.json` | 记录 `formatVersion` / `apiVersion` / `configVersion` / `cliVersion` 与首个创建时间 | v0.1.0 不写；版本判断只能依据段头 `version` |
| `{yyyyMMdd}.bfill.seg/.idx` | 乱序回填段 | v0.1.0 不写；读取方遇到必须显式拒绝并提示降级（不得静默忽略） |

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v1.0 | 2026-12-05 | 首版：数据根目录布局、库/用户/日目录/段/归档命名规则、`lock` 的 O_EXCL 语义与存活判定、`retention.json` 与 `quality.json` 结构与回退规则、静态令牌/用户库/API 令牌库字段（口令 scrypt 串、令牌仅存 SHA-256、`lastUsedAt` 不落盘）、归档与备份布局及范围备份清单、tmp+rename 原子写入约定、未写入文件的显式边界 | DeepSeek-V4.1-Flash |
| v1.1 | 2026-12-19 | §1 目录布局与 §2 命名表新增日指标清单 `{yyyyMMdd}.metrics`（可选派生缓存）；新增 §8「日指标清单」并链接 `day-metrics-v1.md`，原 §8/§9 顺延为 §9/§10；§9 原子写入约定注明 `.metrics` 为单行紧凑 JSON 无结尾换行 | DeepSeek-V4.1-Flash |
| v1.2 | 2026-12-19 | §1 目录布局与 §2 命名表新增库级指标清单 `{database}/metrics.json`（二级派生缓存）；新增 §8.1 并链接 `database-metrics-v1.md`，说明其不进入备份范围清单但随整库备份复制；§9 原子写入约定补充 `metrics.json` 为单行紧凑 JSON 无结尾换行 | DeepSeek-V4.1-Flash |
