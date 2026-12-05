# rtdb-go（Go 运行时）

> 状态：**G1a 解码原型**（2026-12-05）· 仅标准库 · `CGO_ENABLED=0` · 无第三方依赖
>
> 本目录是 ss-rtdb 的 Go 实现对等运行时。当前只落地「读」的一半：格式解析与全部编码器的读取，
> 用 `spec/fixtures/` 的黄金样本驱动，证明 Go 与 Node 对同一份磁盘字节的理解一致。写入路径、查询
> 原语、HTTP 服务与 CLI 尚未实现（见 §4）。

---

## 1. 目录

```
rtdb-go/
├── go.mod                      # module github.com/smartsite-ss/ss-rtdb/rtdb-go（无 require）
└── rtdbcore/
    ├── codec/                  # 值/时间戳编解码（codecId 0/1/2/4/5/6/7）
    │   ├── varint.go           # LEB128 + ZigZag
    │   ├── bitstream.go        # MSB-first 位流
    │   ├── timestamp.go        # 时间戳 DoD（编码 + 解码）
    │   ├── gorilla.go          # f64 Gorilla XOR（编码 + 解码）
    │   ├── int64.go            # i64 delta、bool RLE（编码 + 解码）
    │   ├── string.go           # 字符串字典/直存（编码 + 解码）
    │   ├── raw.go              # codecId 0、zlib 解包、值类型分发
    │   └── codec_test.go       # 黄金样本对拍
    └── format/
        ├── constants.go        # 格式常量（与 spec/format/constants.json 一致）
        ├── segment.go          # Header/BlockHeader/Footer/索引区/块解码
        ├── wal.go              # JSONL WAL 解析与半行处理
        └── format_test.go      # 段/WAL/认证文件样本对拍 + 损坏检测
```

## 2. 命令

```bash
cd rtdb-go
go vet ./...
go test ./...            # 读取 ../../../spec/fixtures，不需要 Node 在运行
go test ./... -run TestSegmentFixture -v
```

依赖策略（与设计文档 §2 一致）：`go.mod` 不含 `require`；只用 `encoding/*`、`hash/crc32`、`compress/zlib`、
`crypto/sha256`、`math/bits` 等标准库。`go vet` 与 CI 的 `go list -deps` 检查应保持零第三方包。

## 3. 已验证的行为

| 验证项 | 证据 |
| ------ | ---- |
| 确定性编解码**逐字节**一致 | `codec` 测试对 6 个样本先解码再编码，`payloadHex` 完全相等（zlib 样本仅解码） |
| 时间戳 DoD 往返 | `codec/timestamps-dod.json` 编解码一致 |
| 段结构解析 | Header/Block/Footer/索引区字段与 `segment/basic.json` 的元数据逐项相等 |
| 段内索引 = `.idx` 镜像 | 段内 `indexOffset..EOF` 的十六进制与 `indexHex` 完全相同 |
| 块解码 | 5 个块（含质量数组、接收时间窗、zlib 包装块）解出 19 个点，与 `expectedPoints` 一致 |
| 块 CRC 校验 | 翻转值载荷 1 bit 后 `ParseSegment` 必须失败 |
| WAL 解析 | 5 行解析结果与 `expectedEntries` 一致；去掉末尾换行后报告半行且丢 1 条 |
| 认证文件 | 令牌 `tokenHash` = 明文 SHA-256；用户哈希串为 `scrypt$16384$8$1$…` 形态 |

## 4. 尚未实现（按里程碑）

- **G1a 剩余**：段写入器、WAL 写入、数据根锁、恢复流程；`scrypt` 校验（RFC 7914）尚未移植，
  因此 `files/users.json` 只校验哈希串形态，不做口令派生。
- **G1b**：块索引快照、`range/last/count/aggregate/at`、retention/归档/备份。
- **G2**：HTTP 服务、认证与 RBAC、Influx 兼容层、配置加载（读 `spec/config` 生成物）、CLI。
- **G3/G4**：可观测性、性能门禁、发布包、单文件构建。

实现顺序与验收门禁见《rtdb-go 详细设计》§18；不要先写 HTTP 再补格式，字节层对不上会导致返工。

## 版本记录

| 版本 | 日期 | 更新内容 | 模型 |
| ---- | ---- | -------- | ---- |
| v0.1.0 | 2026-12-05 | 首版：`rtdbcore/codec`（varint、位流、DoD、Gorilla、i64 delta、bool RLE、字符串字典、raw/zlib 解包）与 `rtdbcore/format`（段头/块头/Footer/索引区/块解码、WAL 解析）落地；7 个测试用例全部通过 `spec/fixtures` 黄金样本（含字节级编码对拍、块 CRC 反例、WAL 半行） | DeepSeek-V4.1-Flash |
