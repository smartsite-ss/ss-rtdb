[English](./README.md) · [简体中文](./README.zh-CN.md) · [日本語](./README.ja.md) · **Deutsch** · [Español](./README.es.md)

# ss-rtdb

Eine **leichtgewichtige Echtzeit-/Time-Series-Datenbank** für Industrie- und IoT-Workloads. Eine Engine,
zwei Formen, null Laufzeit-Abhängigkeiten.

`ss-rtdb` ist sowohl als **eingebettete Bibliothek** als auch als **eigenständiger Dienst** verfügbar.
Beide teilen sich dieselbe Engine und dasselbe Datenformat auf der Festplatte, sodass Sie im Prozess
starten und das Datenverzeichnis später ohne jede Migration an den Server übergeben können.

| Form | Paket / Binärdatei | Was es ist | Vergleichbar mit |
| ---- | ------------------ | ---------- | ---------------- |
| **A — Eingebettete Bibliothek** | `@ss/rtdb-core` | Ruft die Engine im Prozess auf; kein Netzwerk, keine Bereitstellung | SQLite |
| **B — Eigenständiger Dienst** | `rtdb-server` (mit `rtdbctl`, SDKs und Web-Konsole) | Ein Prozess stellt eine HTTP-API für viele Clients in vielen Sprachen bereit | InfluxDB |

## Produktvorstellung

Time-Series-Daten am Anlagenstandort brauchen selten einen Cluster: eine Station, eine Produktionslinie,
ein Edge-Gateway, einige hundert bis einige zehntausend Punkte pro Sekunde, aufbewahrt über Monate oder
Jahre. `ss-rtdb` ist genau für diese Größenordnung gebaut — ein einzelner Prozess, null
Drittanbieter-Abhängigkeiten und ein einziges Festplattenformat, nutzbar als einbettbare Bibliothek oder
als eigenständiger Dienst.

### Abwägungen gegenüber üblichen Time-Series-Stacks

| Übliches Problem | Was ss-rtdb dagegen tut |
| ---------------- | ----------------------- |
| Kommerzielle Time-Series-Datenbanken rechnen pro Knoten oder pro Kardinalität der Zeitreihen ab, die Kosten steigen mit jeder Metrik | Apache-2.0 ohne Lizenzierung nach Metrikanzahl; ein einzelner Knoten ist darauf ausgelegt, das Schreibziel von ≥50k Punkten/s zu halten |
| Bereitstellungen schleppen eine JVM, Cluster-Komponenten oder Drittanbieter-Laufzeitumgebungen mit sich, was auf Industrie-PCs und Edge-Gateways mühsam ist | Server und CLI hängen nur von Node-Builtin-Modulen ab und laufen direkt aus dem Quellcode; eine Einzeldatei-exe (Node SEA, ~89 MB) läuft ebenfalls auf einem Windows-Industrie-PC |
| Ein wiederholter Schreibvorgang dupliziert Daten, es sei denn, die Anwendung implementiert Idempotenz selbst | `(metric, timestamp)` ist der eindeutige Schlüssel, Duplikate werden nur in `duplicates` gezählt und Clients können sicher wiederholen |
| Ein Stromausfall oder Absturz beschädigt Dateien und erzwingt einen vollständigen Re-Import | WAL plus CRC pro Block, unveränderliche versiegelte Segmente; 1.000 Power-Loss-Injektionsläufe melden null Beschädigung, und ein Offline-`repair`-Befehl ist enthalten |
| Die Historie liegt in einem separaten Speicher, Abfragen brauchen SQL-Verkettung oder noch eine weitere Engine | Nur vier Primitive — `range` / `last` / `count` / `aggregate` — über einfaches HTTP, mit Node-/Python-SDKs und `rtdbctl` ab Werk |
| Backups erfordern Ausfallzeit und Exporte; Archivierung braucht eigene Skripte | Ein Backup ist eine Verzeichniskopie; Aufbewahrung und Kaltarchiv (`tar.gz`) arbeiten auf ganzen Tagesverzeichnissen, mit Offline-`size` / `restore` |
| Keine Konsole und kein betrieblicher Blick, der Zustand wird aus Logdateien gelesen | Eine eingebaute Web-Konsole (16 UI-Sprachen), `GET /api/v1/status` und Prometheus-`/metrics`, dazu `rtdbctl` für Routinebetrieb |

### Wo es passt — und wo nicht

- **Passt**: Echtzeiterfassung auf Geräte-/Linien-/PCS-Ebene, lokales Cachen auf Edge-Gateways, das
  Historie-Backend einer SCADA-Umgebung (etwa [ss-scada](#related)) und einmaschinige Time-Series-Analysen
  im Bereich von zehntausenden Punkten pro Sekunde mit hunderten bis tausenden Metriken pro Datenbank.
- **Passt nicht**: horizontale Skalierung über Knoten hinweg oder stark konsistente verteilte Schreibvorgänge;
  SQL, JOINs oder Transaktionen; Multi-Tenant-Isolation (derzeit ist die Isolation eine Datenbank pro Verzeichnis).

Um es in Aktion zu sehen, öffnen Sie die [Live-Demo](https://smartsite.top:8081/admin/) oder starten Sie
es lokal mit „Quick start“ unten. Eine eigenständige englische Ein-Seiten-Vorstellung liegt in
[PRODUCT.md](./PRODUCT.md).

## Screenshots

Die Screenshots unten stammen aus der Live-Demo-Instanz unter <https://smartsite.top:8081/admin/> (chinesische Oberfläche).

| Screenshot und Beschreibung |
| :---: |
| ![Admin-Anmeldung](./docs-o/assets/admin/login.png)<br>**Anmeldung** — Anmeldung mit Benutzername und Passwort oder einem Bearer-Token; die Auswahl in der oberen rechten Ecke schaltet zwischen 16 UI-Sprachen um. |
| ![Statusübersicht](./docs-o/assets/admin/status.png)<br>**Status** — Übersicht, Schreiben und WAL, Speicher und Cache, Laufzeitumgebung und Abfragelatenz, mit 5-Sekunden-Auto-Refresh. |
| ![Datenbanken](./docs-o/assets/admin/databases.png)<br>**Datenbanken** — Datenbanken anlegen, ganztägige Aufbewahrung einstellen, Backup und Archivierung. |
| ![Metriken](./docs-o/assets/admin/metrics.png)<br>**Metriken** — Metriken nach Präfix durchsuchen und Wertetyp, Punktzahl und letzten Punkt einsehen. |
| ![Metrikabfrage](./docs-o/assets/admin/metric-query.png)<br>**Metrikabfrage** — Datenbank und Zeitbereich wählen, das `range`-Ergebnis einsehen und als CSV exportieren. |
| ![Zugriffstoken](./docs-o/assets/admin/access-tokens.png)<br>**Zugriffstoken** — Benutzer und Rollen verwalten, API-Tokens ausstellen oder widerrufen. |

## Highlights

- **Schreibvorgänge**: akzeptiert InfluxDB Line Protocol ebenso wie JSON-Batches; der Zieldurchsatz
  liegt bei ≥50k Punkten/s und Schreibvorgänge sind pro `(metric, timestamp)` idempotent, Wiederholungen
  sind also immer sicher.
- **Abfragen**: nur vier Primitive — `range`, `last`, `count` und `aggregate`
  (`avg` / `sum` / `min` / `max` / `count` / `last`, wobei `avg` zeitgewichtet ist).
- **Speicherung**: ein Verzeichnis pro Tag mit kapazitätsbasiert rotierenden Segmentdateien darin;
  die Blockkodierung nutzt Gorilla / Delta-of-Delta / RLE / Wörterbuchkodierung für ≥10× Kompression
  ganzer Blöcke.
- **Dauerhaftigkeit**: WAL plus CRC pro Block; versiegelte Segmente sind unveränderlich;
  Power-Loss-Injektionstests melden null Beschädigung.
- **Betrieb**: ganztägige Aufbewahrung, Kaltarchiv (`tar.gz`), Backup durch Kopieren des Verzeichnisses,
  Offline-Reparatur, eingebauter Status, Prometheus-Metriken und ein Liveness-Probe.
- **Null Laufzeit-Abhängigkeiten**: Engine, Server, CLI und beide SDKs nutzen ausschließlich die
  Node-/Python-Standardbibliothek — keine nativen Module, keine `.node`- / `.exe`-Artefakte.
- **Mehrbenutzer**: Rollen `admin` / `write` / `readonly`, scrypt-Passwort-Hashing und widerrufbare API-Tokens.

> Bewusste Nicht-Ziele: nur ein einzelner Knoten (diese Version hat kein Clustering); keine SQL-Engine,
> JOINs oder Transaktionen; keine Multi-Tenancy jenseits der Isolation „eine Datenbank, ein Verzeichnis“.

## Dokumentation

Englisch ist der Originaltext und Chinesisch die vollständige Übersetzung; beide Sätze entsprechen sich
Seite für Seite. Eine deutsche Übersetzung der Detaildokumentation gibt es derzeit nicht — die
ausführlichen Dokumente stehen nur auf Englisch und Chinesisch zur Verfügung.

| # | Englische Dokumentation | Chinesische Dokumentation |
| - | ----------------------- | ------------------------- |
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

Neue Nutzer sollten **01 → 03 → 04** lesen; Betreiber sollten **02 → 08** lesen.

## Schnellstart

Voraussetzungen: **Node.js ≥ 24** (die Quellen laufen direkt über Nodes natives TypeScript-Type-Stripping)
und npm.

```bash
# 1. Install the workspace dependencies (the npm workspace root is rtdb-node/)
cd rtdb-node
npm install

# 2. Start the server (foreground)
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

Wenn die Authentifizierung explizit aktiviert ist (`auth.enabled = true`; standardmäßig ausgeschaltet),
erzeugt der Server ein Token und schreibt es in `./rtdb.token`:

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

Gesundheitsprüfungen ohne Zugangsdaten: `/healthz`, `/api/v1/status`, `/metrics` (Prometheus).
Web-Konsole: <http://127.0.0.1:6180/admin/> (zuerst `npm install && npm run build` in `rtdb-web/`,
siehe Dokument 07).

Die Konsole öffnet sich standardmäßig ohne Anmeldung (`auth.enabled = false`). Stellen Sie diesen
Schalter auf `true`, um eine Anmeldung zu verlangen; beim ersten Start, wenn das Benutzerverzeichnis
leer ist, wird der Standard-Administrator `admin` / `admin` angelegt (siehe Dokument 02 §6.4). Die
Anmeldung tauscht diese Zugangsdaten gegen ein API-Token ein; Sie können den Login-Endpunkt auch direkt
aufrufen:

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

Eingebettete Nutzung (Form A):

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();
await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
]);
await rtdb.close();
```

## Live-Demo

Eine öffentliche Instanz ist zusammen mit dem Repository bereitgestellt, sodass die Web-Konsole und die
HTTP-API ohne lokale Installation ausprobiert werden können:

| Punkt | Adresse / Hinweise |
| ----- | ------------------ |
| Einstiegspunkt | <https://smartsite.top:8081/> (302-Weiterleitung zur Konsole) |
| Web-Konsole | <https://smartsite.top:8081/admin/> |
| Zugangsdaten | `admin` / `admin` (Bootstrap-Administrator — Passwort direkt nach der Anmeldung ändern) |
| Beispieldaten | Datenbank `smart_site_remote`: 44 simulierte Metriken (f64 / i64 / bool / string, 1-s-Abtastung) |
| Endpunkte ohne Auth | `/healthz`, `/api/v1/status`, `/metrics` (Prometheus) |
| API-Referenz | `/api/docs` (OpenAPI-JSON unter `/api/docs/openapi.json`) |

```bash
curl https://smartsite.top:8081/healthz
curl https://smartsite.top:8081/api/v1/status
```

> Der Port ist **TLS-only**: `http://…:8081` scheitert am Handshake (`wrong version number`),
> verwenden Sie `https://`. Abfragen und Schreibvorgänge brauchen ein Token (die Konsole tauscht Ihre
> Zugangsdaten dagegen ein). Die Beispieldaten werden vom Simulationsclient dieses Repositorys
> geschrieben und lassen sich jederzeit neu erzeugen:

```bat
cd f:\work\smartdata\202603_trace\trunk\code\ss-rtdb
bin\start-demo-server.bat remote smartsite.top:8081 --duration 60 --interval 1000
```

Das Positionsargument für das Ziel, die Token-Auflösungsreihenfolge und die Exit-Codes sind in
[Dokument 10 §3.5](./docs-o/en/10-smart-site-demo.md) beschrieben.

## Repository-Struktur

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

## Lizenz und Kontakt

Apache License 2.0 — jede Quelldatei trägt den standardmäßigen Apache-2.0-Header. Lesen Sie vor dem
Einsenden eines Patches die
[Kodierkonventionen in §6 des Entwicklerhandbuchs](./docs-o/en/09-developer-guide.md).

- Website: <https://smartsite.top/>
- Kontakt: zkxxa@qq.com, zcwebms@gmail.com
- Verwandte Projekte und WeChat-QR-Codes: [siehe „Verwandte Projekte & Kontakt“ unten](#related)

---

<a id="related" name="related"></a>

## Verwandte Projekte & Kontakt

### Verwandte Projekte

Beide Projekte gehören zur Smart Site Familie: eines übernimmt HMI-Konfiguration und Geräteerfassung,
das andere stellt die Time-Series-Speicherung bereit. Zusammen decken sie die gesamte Kette
„Erfassen → Konfigurieren → Speichern → Analysieren“ ab.

| Projekt | Beschreibung | Links |
| ------- | ------------ | ----- |
| **ss-scada** (Smart Site) | Open-Source-SCADA-Konfigurationssoftware und Plattform für industrielle Datenvisualisierung: HMI-Bearbeitung per Drag-and-drop, Modbus / OPC UA / MQTT / S7-Erfassung, Alarm- und Skript-Engines, eingebauter Historie-Dienst. | [Gitee](https://gitee.com/stuhu/ss-scada) · [GitHub](https://github.com/smartsite-ss/ss-scada) · [Live-Demo](https://smartsite.top/) (`test` / `test`) |
| **ss-rtdb** (dieses Repository) | Leichtgewichtige Echtzeit-/Time-Series-Datenbank: als Historie-Backend für ss-scada nutzbar oder eigenständig in jede Node-/Python-Anwendung eingebettet. | [Gitee](https://gitee.com/stuhu/ss-rtdb) · [GitHub](https://github.com/smartsite-ss/ss-rtdb) · [Live-Demo](https://smartsite.top:8081/admin/) |

### Kontakt

Für technischen Austausch, geschäftliche Zusammenarbeit oder Auftragsentwicklung nutzen Sie einen der
folgenden Kanäle.

<table>
  <tr>
    <td align="center"><img src="./docs-o/assets/contact/official-account.jpg" width="220" /><br /><strong>WeChat offizieller Account</strong><br />Produktneuigkeiten und Release-Hinweise</td>
    <td align="center"><img src="./docs-o/assets/contact/video-account.jpg" width="220" /><br /><strong>WeChat Channels</strong><br />Demos und Anleitungen</td>
    <td align="center"><img src="./docs-o/assets/contact/developer-wechat.png" width="220" /><br /><strong>Entwickler-WeChat</strong><br />Technischer Austausch und geschäftliche Anfragen</td>
  </tr>
</table>

- Telefon: 15116488853
- E-Mail: zkxxa@qq.com, zcwebms@gmail.com

> Wenn ss-rtdb Ihnen hilft, ist ein Star willkommen — und probieren Sie die vollständige
> SCADA-Plattform unter [ss-scada](https://gitee.com/stuhu/ss-scada); die beiden Projekte sind darauf
> gebaut, zusammenzuarbeiten.

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-12-16 | Created as the German translation of README.md, following the per-language README layout modeled on ss-scada | GLM-5.3-Flash |

> Bestehende Verlaufseinträge bleiben in der [„更新日志 / Revision history“ von README.md](./README.md); diese Datei führt nur ihre eigenen Änderungen auf.
