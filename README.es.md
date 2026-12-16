[English](./README.md) · [简体中文](./README.zh-CN.md) · [日本語](./README.ja.md) · [Deutsch](./README.de.md) · **Español**

# ss-rtdb

Una **base de datos ligera en tiempo real / de series temporales** para cargas de trabajo industriales
y de IoT. Un solo motor, dos formas, cero dependencias en tiempo de ejecución.

`ss-rtdb` se distribuye tanto como **biblioteca embebida** como **servicio independiente**. Ambas
comparten el mismo motor y el mismo formato de datos en disco, de modo que puedes empezar en el
propio proceso y luego entregar el directorio de datos al servidor **sin ninguna migración**.

| Forma | Paquete / binario | Qué es | Comparable a |
| ---- | ---------------- | ---------- | ------------- |
| **A — Biblioteca embebida** | `@ss/rtdb-core` | Llama al motor dentro del proceso; sin red, sin despliegue | SQLite |
| **B — Servicio independiente** | `rtdb-server` (con `rtdbctl`, los SDK y la consola web) | Un proceso expone una API HTTP a muchos clientes en muchos lenguajes | InfluxDB |

## Introducción del producto

Los datos de series temporales en planta rara vez necesitan un clúster: una estación, una línea de
producción, una pasarela de borde, de unos cientos a unas decenas de miles de puntos por segundo,
conservados durante meses o años. `ss-rtdb` está diseñado exactamente para esa escala — un solo
proceso, cero dependencias de terceros y un formato en disco, utilizable como biblioteca embebible
o como servicio independiente.

### Comparación con las soluciones convencionales de series temporales

| Punto de dolor habitual | Lo que hace ss-rtdb |
| ----------------- | ----------------- |
| Las bases de datos comerciales de series temporales cobran por nodo o por cardinalidad de series, así que el coste crece con cada métrica | Apache-2.0 sin licenciamiento por número de métricas; un solo nodo está diseñado para sostener el objetivo de escritura de ≥50k puntos/s |
| Los despliegues arrastran una JVM, componentes de clúster o runtimes de terceros, algo doloroso en PCs industriales y pasarelas de borde | El servidor y la CLI dependen solo de los módulos integrados de Node y se ejecutan directamente desde el código fuente; un exe de archivo único (Node SEA, ~89 MB) también funciona en un PC industrial con Windows |
| Una escritura reintentada duplica los datos a menos que la aplicación implemente la idempotencia por sí misma | `(metric, timestamp)` es la clave única, así que los duplicados solo se contabilizan en `duplicates` y los clientes pueden reintentar con seguridad |
| Un corte de energía o un fallo corrompe los archivos y obliga a reimportar todo | WAL más CRC por bloque y segmentos sellados inmutables; 1.000 ejecuciones de inyección de pérdida de energía reportan cero corrupción, e incluye un comando offline `repair` |
| El histórico vive en un almacén aparte, así que las consultas requieren ensamblar SQL u otro motor adicional | Solo cuatro primitivas — `range` / `last` / `count` / `aggregate` — sobre HTTP puro, con SDK Node / Python y `rtdbctl` listos para usar |
| Las copias de seguridad exigen paradas y exportaciones; el archivado necesita scripts a medida | Una copia de seguridad es una copia de directorio; la retención y el archivo en frío (`tar.gz`) operan sobre directorios de días completos, con `size` / `restore` offline |
| Sin consola ni vista operativa, así que la salud se lee de los archivos de registro | Una consola web integrada (16 idiomas de interfaz), `GET /api/v1/status` y `/metrics` de Prometheus, además de `rtdbctl` para las operaciones rutinarias |

### Dónde encaja y dónde no

- **Encaja**: adquisición en tiempo real a nivel de dispositivo / línea / PCS, caché local en pasarelas
  de borde, el backend histórico de una pila SCADA (como [ss-scada](#related)), y análisis de series
  temporales en un solo nodo a decenas de miles de puntos por segundo con cientos a miles de métricas
  por base de datos.
- **No encaja**: escalado horizontal entre nodos ni escrituras distribuidas fuertemente consistentes;
  SQL, JOINs o transacciones; aislamiento multiusuario (hoy el aislamiento es una base de datos por
  directorio).

Para verlo en marcha, abre la [demostración en vivo](https://smartsite.top:8081/admin/) o arráncalo
localmente con la sección «Inicio rápido» de más abajo. Una página única en inglés independiente está
en [PRODUCT.md](./PRODUCT.md).

## Capturas de pantalla

Las capturas siguientes provienen de la instancia de demostración en vivo en
<https://smartsite.top:8081/admin/> (interfaz en chino).

| Captura y descripción |
| :---: |
| ![Inicio de sesión del admin](./docs-o/assets/admin/login.png)<br>**Inicio de sesión** — inicia sesión con usuario y contraseña o con un token Bearer; el selector en la esquina superior derecha cambia entre 16 idiomas de interfaz. |
| ![Resumen de estado](./docs-o/assets/admin/status.png)<br>**Estado** — resumen, escritura y WAL, almacenamiento y caché, entorno de ejecución y latencia de consultas, con refresco automático de 5 segundos. |
| ![Bases de datos](./docs-o/assets/admin/databases.png)<br>**Bases de datos** — crea bases de datos, define retención por día completo, copia de seguridad y archivo. |
| ![Métricas](./docs-o/assets/admin/metrics.png)<br>**Métricas** — explora las métricas por prefijo e inspecciona su tipo de valor, número de puntos y último punto. |
| ![Consulta de métricas](./docs-o/assets/admin/metric-query.png)<br>**Consulta de métricas** — elige una base de datos y un rango temporal, inspecciona el resultado de `range` y expórtalo como CSV. |
| ![Tokens de acceso](./docs-o/assets/admin/access-tokens.png)<br>**Tokens de acceso** — gestiona usuarios y roles, y emite o revoca tokens de API. |

## Puntos destacados

- **Escrituras**: acepta el protocolo de línea de InfluxDB además de lotes JSON; el rendimiento
  objetivo es ≥50k puntos/s y las escrituras son idempotentes por `(metric, timestamp)`, así que los
  reintentos siempre son seguros.
- **Consultas**: solo cuatro primitivas — `range`, `last`, `count` y `aggregate`
  (`avg` / `sum` / `min` / `max` / `count` / `last`, donde `avg` es ponderado en el tiempo).
- **Almacenamiento**: un directorio por día con archivos de segmento rodados por capacidad; la
  codificación de bloques usa Gorilla / delta-de-delta / RLE / codificación de diccionario para una
  compresión de bloque completo ≥10×.
- **Durabilidad**: WAL más CRC por bloque; los segmentos sellados son inmutables; las pruebas de
  inyección de pérdida de energía reportan cero corrupción.
- **Operaciones**: retención por día completo, archivo en frío (`tar.gz`), copia de seguridad copiando
  el directorio, reparación offline, estado integrado, métricas de Prometheus y una sonda de vida.
- **Cero dependencias en tiempo de ejecución**: el motor, el servidor, la CLI y ambos SDK no usan nada
  más que la biblioteca estándar de Node / Python — sin módulos nativos, sin artefactos `.node` / `.exe`.
- **Multiusuario**: roles `admin` / `write` / `readonly`, hashing de contraseñas con scrypt y tokens
  de API revocables.

> Objetivos excluidos de forma deliberada: solo un nodo (esta versión no tiene clustering); sin motor
> SQL, JOINs ni transacciones; sin multiusuario más allá del aislamiento de «una base de datos, un
> directorio».

## Documentación

La documentación detallada está disponible solo en inglés y chino; las dos series se corresponden
página por página.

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

Los usuarios nuevos deberían leer **01 → 03 → 04**; los operadores deberían leer **02 → 08**.

## Inicio rápido

Requisitos: **Node.js ≥ 24** (el código fuente se ejecuta directamente mediante el eliminado nativo
de tipos de TypeScript de Node) y npm.

```bash
# 1. Install the workspace dependencies (the npm workspace root is rtdb-node/)
cd rtdb-node
npm install

# 2. Start the server (foreground)
npm start --workspace @ss/rtdb-server
# -> rtdb-server started: http://127.0.0.1:6180 (dataDir=./rtdb-data)
```

Cuando la autenticación está habilitada explícitamente (`auth.enabled = true`; está desactivada por
defecto) el servidor genera un token y lo escribe en `./rtdb.token`:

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

Comprobaciones de salud sin credenciales: `/healthz`, `/api/v1/status`, `/metrics` (Prometheus).
Consola web: <http://127.0.0.1:6180/admin/> (primero `npm install && npm run build` en `rtdb-web/`,
ver el documento 07).

La consola se abre sin iniciar sesión por defecto (`auth.enabled = false`). Cambia ese interruptor a
`true` para exigir inicio de sesión; en el primer arranque, cuando el directorio de usuarios está
vacío, se crea el administrador por defecto `admin` / `admin` (ver el documento 02 §6.4). Iniciar
sesión canjea esas credenciales por un token de API; también puedes llamar al endpoint de inicio de
sesión directamente:

```bash
curl -X POST http://127.0.0.1:6180/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"admin"}'
```

Uso embebido (forma A):

```ts
import { RtdbEngine } from '@ss/rtdb-core';

const rtdb = new RtdbEngine({ dataDir: './rtdb-data' });
await rtdb.open();
await rtdb.writeBatch('plant_a', [
  { metricName: 'station01.powerMeter.kwh', timestamp: Date.now(), value: 1024.5 },
]);
await rtdb.close();
```

## Demostración en vivo

Una instancia pública está desplegada junto con el repositorio, así que la consola web y la API HTTP
pueden probarse sin una instalación local:

| Elemento | Dirección / notas |
| ---- | --------------- |
| Punto de entrada | <https://smartsite.top:8081/> (redirección 302 a la consola) |
| Consola web | <https://smartsite.top:8081/admin/> |
| Credenciales | `admin` / `admin` (administrador de arranque — cambia la contraseña justo después de iniciar sesión) |
| Datos de muestra | Base de datos `smart_site_remote`: 44 métricas simuladas (f64 / i64 / bool / string, muestreo de 1 s) |
| Endpoints sin autenticación | `/healthz`, `/api/v1/status`, `/metrics` (Prometheus) |
| Referencia de la API | `/api/docs` (JSON OpenAPI en `/api/docs/openapi.json`) |

```bash
curl https://smartsite.top:8081/healthz
curl https://smartsite.top:8081/api/v1/status
```

> El puerto es **solo TLS**: `http://…:8081` falla en el handshake (`wrong version number`), usa
> `https://`. Las consultas y escrituras necesitan un token (la consola canjea tus credenciales por
> uno). Los datos de muestra los escribe el cliente de simulación de este repositorio y pueden
> regenerarse en cualquier momento:

```bat
cd f:\work\smartdata\202603_trace\trunk\code\ss-rtdb
bin\start-demo-server.bat remote smartsite.top:8081 --duration 60 --interval 1000
```

El destino como parámetro posicional, el orden de resolución del token y los códigos de salida están
documentados en el [documento 10 §3.5](./docs-o/en/10-smart-site-demo.md).

## Estructura del repositorio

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

## Licencia y contacto

Licencia Apache 2.0 — cada archivo fuente lleva la cabecera estándar de Apache-2.0. Lee la
[sección §6 de convenciones de código de la guía del desarrollador](./docs-o/en/09-developer-guide.md)
antes de enviar un parche.

- Sitio web: <https://smartsite.top/>
- Contacto: zkxxa@qq.com, zcwebms@gmail.com
- Proyectos relacionados y códigos QR de WeChat: [ver «Proyectos relacionados y contacto» más abajo](#related)

---

<a id="related" name="related"></a>

## Proyectos relacionados y contacto

### Proyectos relacionados

Ambos proyectos pertenecen a la familia Smart Site: uno se encarga de la configuración HMI y la
adquisición de dispositivos, y el otro proporciona el almacenamiento de series temporales. Usados
juntos cubren la cadena completa «adquirir → configurar → almacenar → analizar».

| Proyecto | Descripción | Enlaces |
| ------- | ----------- | ----- |
| **ss-scada** (Smart Site) | Software de configuración SCADA de código abierto y plataforma de visualización de datos industriales: edición HMI de arrastrar y soltar, adquisición Modbus / OPC UA / MQTT / S7, motores de alarmas y scripts, servicio histórico integrado. | [Gitee](https://gitee.com/stuhu/ss-scada) · [GitHub](https://github.com/smartsite-ss/ss-scada) · [Demostración en vivo](https://smartsite.top/) (`test` / `test`) |
| **ss-rtdb** (este repositorio) | Base de datos ligera en tiempo real / de series temporales: utilizable como backend histórico de ss-scada, o embebida por sí sola en cualquier aplicación Node / Python. | [Gitee](https://gitee.com/stuhu/ss-rtdb) · [GitHub](https://github.com/smartsite-ss/ss-rtdb) · [Demostración en vivo](https://smartsite.top:8081/admin/) |

### Contacto

Para intercambio técnico, cooperación comercial o desarrollo a medida, usa cualquiera de los canales
siguientes.

<table>
  <tr>
    <td align="center"><img src="./docs-o/assets/contact/official-account.jpg" width="220" /><br /><strong>Cuenta oficial de WeChat</strong><br />Novedades del producto y notas de versión</td>
    <td align="center"><img src="./docs-o/assets/contact/video-account.jpg" width="220" /><br /><strong>Canales de WeChat</strong><br />Demostraciones y tutoriales</td>
    <td align="center"><img src="./docs-o/assets/contact/developer-wechat.png" width="220" /><br /><strong>WeChat del desarrollador</strong><br />Intercambio técnico y consultas comerciales</td>
  </tr>
</table>

- Teléfono: 15116488853
- Correo electrónico: zkxxa@qq.com, zcwebms@gmail.com

> Si ss-rtdb te resulta útil, se agradece un Star — y prueba la plataforma SCADA completa en
> [ss-scada](https://gitee.com/stuhu/ss-scada); los dos proyectos están hechos para funcionar juntos.

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-12-16 | Created as the Spanish translation of README.md, following the per-language README layout modeled on ss-scada | GLM-5.3-Flash |

> Las entradas históricas existentes se conservan en [la sección «更新日志 / Revision history» de README.md](./README.md); este archivo solo registra sus propios cambios.
