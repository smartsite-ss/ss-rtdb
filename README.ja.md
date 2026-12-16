[English](./README.md) · [简体中文](./README.zh-CN.md) · **日本語** · [Deutsch](./README.de.md) · [Español](./README.es.md)

# ss-rtdb

産業・IoT 向けの**軽量リアルタイム / 時系列データベース**。1 つのエンジン、2 つの形態、ランタイム依存ゼロ。

`ss-rtdb` は**組み込みライブラリ**と**スタンドアロンサービス**の 2 形態で提供され、両者は同じエンジンと同じディスク上のデータ形式を共有しています。そのため、まずプロセス内で組み込みとして使い始め、後からデータディレクトリをそのままサーバーへ引き渡すことができ、**移行は一切不要**です。

| 形態 | パッケージ / 実行ファイル | 概要 | 類似製品 |
| ---- | ---------------- | ---------- | ------------- |
| **A — 組み込みライブラリ** | `@ss/rtdb-core` | プロセス内からエンジンを直接呼び出し。ネットワーク不要、デプロイ不要 | SQLite |
| **B — スタンドアロンサービス** | `rtdb-server`（`rtdbctl`、SDK、Web コンソールを同梱） | 1 プロセスが HTTP API を公開し、多言語の多数のクライアントから利用 | InfluxDB |

## 製品紹介

現場（プラントフロア）の時系列データにはクラスタはまず必要ありません。1 つのステーション、1 つの生産ライン、1 台のエッジゲートウェイ、毎秒数百〜数万点程度のデータを数か月〜数年保持する、という規模です。`ss-rtdb` はまさにこの規模のために設計されています —— シングルプロセス、サードパーティ依存ゼロ、ディスク形式は 1 種類だけで、組み込みライブラリとしてもスタンドアロンサービスとしても使えます。

### 従来の時系列ソリューションとのトレードオフ

| よくある課題 | ss-rtdb の対応 |
| ----------------- | ----------------- |
| 商用の時系列データベースはノード数やシリーズ基数で課金されるため、メトリクスが増えるほどコストが増大 | Apache-2.0 でメトリクス数によるライセンス制限なし。単一ノードで ≥50,000 点/秒の書き込み目標を維持できるよう設計 |
| デプロイには JVM、クラスタ構成要素、サードパーティランタイムが必要で、産業用 PC やエッジゲートウェイでは導入が大変 | サーバーと CLI は Node の組み込みモジュールのみに依存し、ソースのまま直接実行可能。単一ファイル exe（Node SEA、約 89 MB）なら Windows の産業用 PC でも動作 |
| 書き込みのリトライで重複データが発生し、冪等性をアプリケーション側で自前実装する必要がある | `(metric, timestamp)` がユニークキーとなり、重複は `duplicates` にカウントされるだけなので、クライアントは安全にリトライできる |
| 停電やクラッシュでファイルが破損し、全件再取り込みが必要になる | WAL とブロック単位の CRC、イミュータブルな封印済みセグメント。1,000 回の停電注入テストで破損ゼロ、オフラインの `repair` コマンドも同梱 |
| 履歴データが別ストアに置かれ、クエリに SQL の組み立てや別エンジンの導入が必要 | `range` / `last` / `count` / `aggregate` の 4 プリミティブのみを素の HTTP で提供し、Node / Python SDK と `rtdbctl` を同梱 |
| バックアップには停止時間とエクスポートが必要で、アーカイブには独自スクリプトが必要 | バックアップはディレクトリコピーそのもの。リテンションとコールドアーカイブ（`tar.gz`）は日単位ディレクトリに対して動作し、オフラインの `size` / `restore` も利用可能 |
| コンソールや運用ビューがなく、状態把握のためにログファイルを読むしかない | 内蔵 Web コンソール（16 UI 言語）、`GET /api/v1/status` と Prometheus の `/metrics`、日常運用のための `rtdbctl` |

### 適した用途と適さない用途

- **適している**: デバイス / ライン / PCS レベルのリアルタイム収集、エッジゲートウェイでのローカルキャッシュ、SCADA スタック（[ss-scada](#related) など）の履歴データバックエンド、毎秒数万点・1 データベースあたり数百〜数千メトリクス規模のシングルノード時系列分析。
- **適していない**: ノード間の水平スケールや強い一貫性を持つ分散書き込み。SQL、JOIN、トランザクション。マルチテナント分離（現在の分離は「1 データベース = 1 ディレクトリ」）。

実際の動作を確認するには、[オンラインデモ](https://smartsite.top:8081/admin/)を開くか、下記の「クイックスタート」でローカルに起動してください。英語のみの 1 ページ版紹介は [PRODUCT.md](./PRODUCT.md) にあります。

## スクリーンショット

以下のスクリーンショットは、オンラインデモインスタンス（<https://smartsite.top:8081/admin/>、中国語 UI）のものです。

| スクリーンショットと説明 |
| :---: |
| ![管理画面サインイン](./docs-o/assets/admin/login.png)<br>**サインイン** — ユーザー名とパスワード、または Bearer トークンでサインインします。右上のセレクターで 16 種類の UI 言語を切り替えられます。 |
| ![ステータス概要](./docs-o/assets/admin/status.png)<br>**ステータス** — 概要、書き込みと WAL、ストレージとキャッシュ、ランタイムとクエリレイテンシを表示し、5 秒間隔で自動更新します。 |
| ![データベース](./docs-o/assets/admin/databases.png)<br>**データベース** — データベースの作成、日単位のリテンション設定、バックアップとアーカイブ。 |
| ![メトリクス](./docs-o/assets/admin/metrics.png)<br>**メトリクス** — プレフィックスでメトリクスを閲覧し、値の型、ポイント数、最新ポイントを確認できます。 |
| ![メトリクスクエリ](./docs-o/assets/admin/metric-query.png)<br>**メトリクスクエリ** — データベースと時間範囲を選択し、`range` の結果を確認して CSV としてエクスポートできます。 |
| ![アクセストークン](./docs-o/assets/admin/access-tokens.png)<br>**アクセストークン** — ユーザーとロールを管理し、API トークンを発行・失効させます。 |

## 主な特徴

- **書き込み**: InfluxDB ラインプロトコルと JSON バッチの両方を受け付けます。目標スループットは ≥50,000 点/秒で、書き込みは `(metric, timestamp)` 単位で冪等なため、リトライは常に安全です。
- **クエリ**: プリミティブは `range`、`last`、`count`、`aggregate` の 4 つだけ
  （`avg` / `sum` / `min` / `max` / `count` / `last`。`avg` は時間加重平均）。
- **ストレージ**: 1 日 = 1 ディレクトリで、中に容量ベースでロールするセグメントファイルを配置。ブロックエンコーディングには Gorilla / delta-of-delta / RLE / 辞書エンコーディングを使用し、ブロック全体で ≥10 倍の圧縮を実現します。
- **耐久性**: WAL とブロック単位の CRC。封印済みセグメントはイミュータブル。停電注入テストで破損ゼロを報告しています。
- **運用**: 日単位のリテンション、コールドアーカイブ（`tar.gz`）、ディレクトリコピーによるバックアップ、オフライン修復、内蔵ステータス、Prometheus メトリクス、liveness プローブ。
- **ランタイム依存ゼロ**: エンジン、サーバー、CLI、両 SDK は Node / Python の標準ライブラリのみを使用 — ネイティブモジュールなし、`.node` / `.exe` 成果物なし。
- **マルチユーザー**: `admin` / `write` / `readonly` ロール、scrypt パスワードハッシュ、失効可能な API トークン。

> 意図的に対象外としている機能: シングルノードのみ（本リリースにクラスタリングはありません）。SQL エンジン、JOIN、トランザクションはありません。「1 データベース = 1 ディレクトリ」の分離以外のマルチテナンシーは対応していません。

## ドキュメント

英語が原文で、中国語が全文翻訳です。両者はページ単位で 1 対 1 に対応しています。詳細なドキュメントは現在、英語と中国語のみで提供されています。

| # | English docs | 中文文档 |
| - | ------------ | -------- |
| — | [Docs home](./docs-o/en/README.md) | [文档首页](./docs-o/zh/README.md) |
| 01 | [Installation](./docs-o/en/01-installation.md) | [安装](./docs-o/zh/01-installation.md) |
| 02 | [Configuration](./docs-o/en/02-configuration.md) | [配置](./docs-o/zh/02-configuration.md) |
| 03 | [Running the server & `rtdbctl`](./docs-o/en/03-running-and-cli.md) | [运行服务与 `rtdbctl` CLI](./docs-o/zh/03-running-and-cli.md) |
| 04 | [HTTP API](./docs-o/en/04-http-api.md) | [HTTP API](./docs-o/zh/04-http-api.md) |
| 05 | [Client SDKs](./docs-o/en/05-client-sdks.md) | [客户端 SDK（Node 与 Python）](./docs-o/zh/05-client-sdks.md) |
| 06 | [Embedded engine](./docs-o/en/06-embedded-engine.md) | [嵌入式引擎（形态 A）](./docs-o/zh/06-embedded-engine.md) |
| 07 | [Web admin console](./docs-o/en/07-web-admin.md) | [Web 管理控制台](./docs-o/zh/07-web-admin.md) |
| 08 | [Operations & maintenance](./docs-o/en/08-operations.md) | [运维与维护](./docs-o/zh/08-operations.md) |
| 09 | [Developer guide](./docs-o/en/09-developer-guide.md) | [开发者指南](./docs-o/zh/09-developer-guide.md) |
| 10 | [Smart Site demo client](./docs-o/en/10-smart-site-demo.md) | [Smart Site 数据模拟客户端](./docs-o/zh/10-smart-site-demo.md) |
| 11 | [Storage format & write path](./docs-o/en/11-segment-format.md) | [存储格式与写入路径（细化设计）](./docs-o/zh/11-segment-format.md) |
| 12 | [Product rationale: why we built ss-rtdb](./docs-o/en/12-product-rationale.md) | [立项逻辑：为什么自研 ss-rtdb](./docs-o/zh/12-product-rationale.md) |

初めての方は **01 → 03 → 04** の順に読むことをおすすめします。運用担当者は **02 → 08** をお読みください。

## クイックスタート

要件: **Node.js ≥ 24**（ソースは Node のネイティブな TypeScript 型ストリッピングにより直接実行されます）と npm。

```bash
# 1. Install the workspace dependencies (the npm workspace root is rtdb-node/)
cd rtdb-node
npm install

# 2. Start the server (foreground)
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

認証を明示的に有効化した場合（`auth.enabled = true`。デフォルトは無効）は、サーバーがトークンを生成して `./rtdb.token` に書き込みます:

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

認証不要のヘルスチェック: `/healthz`、`/api/v1/status`、`/metrics`（Prometheus）。
Web コンソール: <http://127.0.0.1:6180/admin/>（事前に `rtdb-web/` で `npm install && npm run build` を実行。詳細はドキュメント 07 を参照）。

コンソールはデフォルトでサインインなしで開けます（`auth.enabled = false`）。`true` に設定するとサインインが必要になります。初回起動時にユーザーディレクトリが空の場合は、デフォルト管理者 `admin` / `admin` が作成されます（ドキュメント 02 §6.4 を参照）。サインインすると、この認証情報と API トークンを交換できます。ログインエンドポイントを直接呼び出すこともできます:

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

組み込みでの利用（形態 A）:

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();
await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
]);
await rtdb.close();
```

## オンラインデモ

公開インスタンスがリポジトリと共にデプロイされているため、ローカルにインストールせずに Web コンソールと HTTP API を試せます:

| 項目 | アドレス / 備考 |
| ---- | --------------- |
| エントリーポイント | <https://smartsite.top:8081/>（コンソールへ 302 リダイレクト） |
| Web コンソール | <https://smartsite.top:8081/admin/> |
| 認証情報 | `admin` / `admin`（初期管理者 — サインイン後すぐにパスワードを変更してください） |
| サンプルデータ | データベース `smart_site_remote`: 44 個のシミュレーションメトリクス（f64 / i64 / bool / string、1 秒サンプリング） |
| 認証不要エンドポイント | `/healthz`、`/api/v1/status`、`/metrics`（Prometheus） |
| API リファレンス | `/api/docs`（OpenAPI JSON は `/api/docs/openapi.json`） |

```bash
curl https://smartsite.top:8081/healthz
curl https://smartsite.top:8081/api/v1/status
```

> このポートは **TLS のみ**です: `http://…:8081` はハンドシェイクに失敗します（`wrong version number`）。`https://` を使用してください。
> クエリと書き込みにはトークンが必要です（コンソールは認証情報をトークンと交換します）。サンプルデータはこのリポジトリのシミュレーションクライアントが書き込んでおり、いつでも再生成できます:

```bat
cd f:\work\smartdata\202603_trace\trunk\code\ss-rtdb
bin\start-demo-server.bat remote smartsite.top:8081 --duration 60 --interval 1000
```

位置引数によるターゲット指定、トークン解決の順序、終了コードの意味は[ドキュメント 10 §3.5](./docs-o/en/10-smart-site-demo.md) に記載されています。

## リポジトリ構成

```
ss-rtdb/
├── bin/                         # start / packaging scripts (start-server / build-release / build-sea ...)
├── conf/                        # rtdb-server.json — default server config, auto-loaded from the working directory
├── rtdb-node/                   # Node backend — npm workspace root (run its npm commands here)
│   └── packages/
│       ├── core/                # @ss/rtdb-core      — engine, zero runtime dependencies
│       ├── server/              # @ss/rtdb-server    — the form-B HTTP service (rtdb-server)
│       ├── cli/                 # @ss/rtdb-cli       — rtdbctl
│       └── client-node/         # @ss/rtdb-client    — Node.js SDK
├── demo/                        # cross-runtime demo assets (not npm workspaces)
│   ├── client-go/               # Go SDK (standalone module smartsite.top/ss-rtdb/demo/client-go)
│   ├── client-python/           # ss-rtdb-client     — Python SDK (standard library only)
│   ├── client-smart-site/       # Smart Site real-time data simulation client
│   ├── conf/                    # rtdb-server.json / client-smart-site.json
│   └── data/                    # runtime data (gitignored)
├── rtdb-web/                    # Web console — independent npm project (own lockfile and build)
│   ├── src/                     # Vue 3 + Vite sources (consumes the public REST API only)
│   └── tests/                   # node:test suites for the console helpers
└── docs-o/
    ├── en/                      # English documentation
    └── zh/                      # Chinese documentation
```

## ライセンスと連絡先

Apache License 2.0 — すべてのソースファイルに標準の Apache-2.0 ヘッダーが付いています。パッチを送る前に[開発者ガイド §6 コーディング規約](./docs-o/en/09-developer-guide.md)をお読みください。

- ウェブサイト: <https://smartsite.top/>
- 連絡先: zkxxa@qq.com, zcwebms@gmail.com
- 関連プロジェクトと WeChat QR コード: [下記の「関連プロジェクトと連絡先」を参照](#related)

---

<a id="related" name="related"></a>

## 関連プロジェクトと連絡先

### 関連プロジェクト

両プロジェクトは Smart Site ファミリーに属します。一方は HMI 設計（組込み設定）とデバイス収集を担当し、他方は時系列ストレージを提供します。併用することで「収集 → 設定 → 保存 → 分析」のチェーン全体をカバーできます。

| プロジェクト | 説明 | リンク |
| ------- | ----------- | ----- |
| **ss-scada**（Smart Site） | オープンソースの SCADA 設定ソフトウェアと産業データ可視化プラットフォーム: ドラッグ & ドロップの HMI 編集、Modbus / OPC UA / MQTT / S7 収集、アラームとスクリプトエンジン、内蔵の履歴データサービス。 | [Gitee](https://gitee.com/stuhu/ss-scada) · [GitHub](https://github.com/smartsite-ss/ss-scada) · [オンラインデモ](https://smartsite.top/)（`test` / `test`） |
| **ss-rtdb**（本リポジトリ） | 軽量リアルタイム / 時系列データベース: ss-scada の履歴データバックエンドとして、または単独で任意の Node / Python アプリケーションに組み込んで使用できます。 | [Gitee](https://gitee.com/stuhu/ss-rtdb) · [GitHub](https://github.com/smartsite-ss/ss-rtdb) · [オンラインデモ](https://smartsite.top:8081/admin/) |

### 連絡先

技術交流、商用提携、カスタム開発については、以下のいずれかのチャンネルをご利用ください。

<table>
  <tr>
    <td align="center"><img src="./docs-o/assets/contact/official-account.jpg" width="220" /><br /><strong>WeChat 公式アカウント</strong><br />製品ニュースとリリースノート</td>
    <td align="center"><img src="./docs-o/assets/contact/video-account.jpg" width="220" /><br /><strong>WeChat チャンネル（動画号）</strong><br />デモとチュートリアル</td>
    <td align="center"><img src="./docs-o/assets/contact/developer-wechat.png" width="220" /><br /><strong>開発者 WeChat</strong><br />技術交流とビジネス相談</td>
  </tr>
</table>

- 電話: 15116488853
- メール: zkxxa@qq.com, zcwebms@gmail.com

> ss-rtdb がお役に立ちましたら、Star をいただけると嬉しいです。そして、[ss-scada](https://gitee.com/stuhu/ss-scada) で完全な SCADA プラットフォームもお試しください。両プロジェクトは連携して動作するよう設計されています。

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-12-16 | Created as the Japanese translation of README.md, following the per-language README layout modeled on ss-scada | GLM-5.3-Flash |

> 既存の履歴は [README.md の「更新日志 / Revision history」](./README.md)に残っています。このファイルでは自身の変更のみを記録します。
