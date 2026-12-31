# 07 — Web admin console (`rtdb-admin`)

`rtdb-admin` is a Vue 3 single-page application. It **only consumes the public REST API**, so it can be
deployed in two ways:

| Form | How | When |
| ---- | --- | ---- |
| **Bundled** (default) | `rtdb-server` serves it at `http://<host>:<port>/admin/` | Single instance, simplest setup |
| **Standalone** | Deploy `rtdb-web/dist` to any static web server; configure the instance URL + token in the UI | One console managing many instances |

---

## 1. Build

```bash
cd ss-rtdb/rtdb-web
npm install                          # if not done yet
npm run build
```

Output: `rtdb-web/dist/`. The build uses `base: './'` so the bundle works from any path.

Brand assets live in `rtdb-web/src/assets/brand/` (taken from the Smart Site logo v3 set: `logo-full.png`
for the light-text lockup, `logo-icon-256.png` / `logo-icon-64.png` for the icon, and `favicon.png`), shared by
the sign-in page, the sidebar brand slot and the browser tab; swapping the brand means replacing that directory
(and pointing the favicon link in `index.html` at the new file).

Without this build the server still runs; `/admin` simply returns 404.

## 2. Bundled form

Default configuration already enables it:

```json
{ "admin": { "enabled": true, "staticDir": "" } }
```

- `staticDir: ""` → auto-discovery: the server probes `<cwd>/rtdb-web/dist`, `<cwd>/admin/dist` (release /
  SEA layout) and module-relative fallbacks, and serves the first one containing `index.html`.
- Open <http://127.0.0.1:6180/admin/> — **the trailing slash matters**; `/admin` 301-redirects to
  `/admin/` so the relative asset URLs resolve. Visiting the bare origin `/` **302-redirects to
  `/admin/`** (the root path still returns 404 when `admin.enabled=false`).
- The console opens **without signing in** by default: `auth.enabled = false` (the authentication switch in
  the server configuration) makes anonymous `GET /api/v1/auth/session` resolve an identity, so the workspace
  appears directly. Set `auth.enabled = true` to require a full-screen sign-in page; a user name + password
  are then traded for an API token through `POST /api/v1/auth/login`.
- With authentication enabled, a fresh instance creates the default administrator `admin` / `admin` (see
  [02 — Configuration](./02-configuration.md) §6.4); the form is pre-filled with both, so a first sign-in
  is one click.
- The form also carries the **server address** (empty = the origin that served the page, bundled form).
  An existing token can be pasted under **Use an existing token instead**; the console verifies it with
  `GET /api/v1/auth/session` before adopting it.
- The sidebar footer shows the current account and role, **Connection** (a dialog with the server address
  and token — saving an empty token signs out) and **Sign out** (revokes the token).
- The browser stores only the token (`localStorage`); **the password is never stored** (it is dropped with
  the sign-in form).
- No separate authentication layer: the console calls the same REST API and sends that token with each
  request, with exactly the same scopes.
- With authentication disabled (the default `auth.enabled = false`), an anonymous
  `GET /api/v1/auth/session` resolves the identity, so the console enters the workspace **without signing
  in** (the sidebar labels it `open access`) instead of dead-ending on a sign-in page that can never
  succeed. An instance with `auth.enabled = true` requires a sign-in.

To disable it (for example when you deploy the standalone form instead):

```json
{ "admin": { "enabled": false } }
```

To serve your own build from another location:

```json
{ "admin": { "enabled": true, "staticDir": "/opt/rtdb-admin/dist" } }
```

## 3. Standalone form

1. Build (`cd ss-rtdb/rtdb-web && npm run build`) and upload `rtdb-web/dist/` to your static
   host (nginx, object storage with website hosting, …).
2. Open the site and enter the **server address** on the sign-in page — e.g. `https://rtdb.example.com`.
   Leave it **empty** to talk to the origin that served the page (the bundled mode behaviour);
   **Test connection** verifies connectivity before signing in.
3. **Sign in** with a user name + password, or expand **Use an existing token instead** and paste a token
   issued elsewhere (`admin` scope for the Access control panel).
4. After signing in, the **Connection** dialog in the sidebar footer can change the base URL or token
   (a new token is verified first); both are stored in the browser's local storage only — never on the
   server — so each operator keeps their own credentials.
5. On the server instance, allow the console's origin:

```json
{
  "host": "0.0.0.0",
  "cors": { "allowedOrigins": ["https://rtdb-admin.example.com"] },
  "auth": { "enabled": true, "mode": "token" }
}
```

> CORS is **opt-in and disabled by default**. A non-loopback listener must also keep
> `auth.enabled = true`; otherwise startup fails.

Because the console is a pure static site with no server-side state, you can serve one copy to many
operators and let each of them point it at whichever instance they manage.

---

## 4. Panels

The workspace uses a **fixed left sidebar + top bar + content** layout: the sidebar groups the panels as
Overview (Status), Data (Databases / Metrics / Backup) and Security (Access control), with the account,
**Connection** and **Sign out** at the bottom; the top bar shows the current panel name, the **runtime
identity badge** (`Go · v0.2.3 · 2026-12-09`), the API-docs entry
and the language switch. Below 900 px the sidebar collapses into a horizontal navigation strip and wide
tables scroll horizontally instead of squeezing their columns.

| Panel | What it shows / does |
| ----- | -------------------- |
| **Status** | Grouped as **Version info (backend runtime / version / release date) → Overview (uptime / write throughput / databases / metrics / buffered points as large KPI tiles) → Write and WAL → Storage and cache → Disk space → Runtime resources → Query latency**, showing connection state, **disk usage / used / available / total and monitored path** (from `status.disk`, showing `—` against older servers or when unmeasurable), **process CPU usage (single-core % and machine share), resident / memory / heap usage**, write & query rates, WAL backlog, cache hit rate and latency percentiles; when `disk.state` is `warning` / `critical`, a yellow warning banner / red critical banner (with current usage and the crossed threshold) appears above the groups |
| **Databases** | Two categories: (1) location / size / status — directory (relative to the server working directory), distinct metric count (**Tag count**, `—` when an older server omits it), on-disk footprint with the segment / index / WAL split, the retention override and an expandable detail area (a **Database metadata files** section lists the database-root `metrics.json` / `quality.json` / `retention.json` when present, each with name, bytes and **modification time** from `metadataFiles[]` plus a **Download** button that fetches the raw file from the server; the section is hidden when an older server omits the field); the area also has a per-day detail table (day / file count / bytes, where **clicking a day row opens a dialog listing that day's files** with their relative name, size and **modification time** instead of printing every file inline; the time comes from `days[].files[].modifiedAt` and is rendered in local time, showing `—` when an older server omits the field); (2) a database-name filter whose result is the inventory table. Retention can be changed inline and is read back from `GET /api/v1/databases/{db}` |
| **Metrics** | **One card, two tabs**: `Metric inventory` and `Range preview`. Pressing `View` on an inventory row opens a **modal query dialog** instead of switching tabs: the range defaults to **today** (local midnight → now) inside the same "time range" control (presets, day picker, second-precision fields, All = the metric's full span) and the dialog **queries on open**, so the list is there without an extra click (a day of 1 s samples is 86 400 points, so the result is **paged**: **20 rows by default**, 20 / 50 / 100 / 200 per page, page bar with a `showing a–b of n` note); **Query** re-runs `POST /api/v1/query/range`, the table lists the returned points (local time + ms epoch + value + `vt` + quality) and **Export CSV** downloads **all** returned points regardless of the page (raw ms epoch + local time with UTC offset + the metric's Label, UTF-8 BOM, CRLF, RFC 4180 quoting). The inventory lists first/last timestamps and also shows **Latest value** and **Updated** columns (newest point of each visible row via **one** `POST /api/v1/query/last-batch` per page); the page **auto-refreshes every 5 s** by default (paused on the preview tab or a hidden browser tab) and the **Refresh live values** button reloads it immediately; pages refreshed earlier keep their values. A 10 000-metric database is **paged** (50 / 100 / 200 / 500 rows per page, default 100) with a page bar (`«` / Prev / Next / `»`, `Page x / y`, `Showing a–b of n`); changing the page or the page size re-reads the newly visible rows when live values were already loaded. No code path issues one request per metric any more, and the table never renders the whole catalogue at once. The preview variable is a **combobox**; switching it redraws immediately. Its options show the metric's **Label from `metrics.json` metadata instead of the metric ID** (falling back to the metric name when unset), with the full ID kept in the hover tooltip. The range is a **single "time range" control** (Grafana style): the trigger shows the current `start → end`, and the popover holds the presets (5m / 15m / 1h / 6h / 24h / 7d / All = the metric's full span) plus second-precision start / end pickers — a preset applies and queries immediately, manual fields apply on "Apply". The popover also offers a **day picker** (From day / To day, local time, both ends inclusive): picking a start day fills `00:00:00`, picking an end day fills `23:59:59`, and the two levels stay in sync (editing the exact time moves the days, picking one side fills the other). An empty or inverted range shows an inline message instead of firing a query. Queries can run raw (`query/range`), window-aggregated (`query/aggregate`, operators `avg`/`sum`/`min`/`max`/`count`/`last`) or interpolated (`query/at`, `step` / `linear`) — **aggregation and interpolation are both driven by the same Window (s/m/h)**: aggregation buckets the range into windows, interpolation resamples at `start, start + window, …`; the row **Limit** applies to raw queries only. Two hint lines state the rules — raw samples are joined without interpolation (gaps look like ramps) and `avg` is time-weighted with linearly interpolated neighbours — plus the measured sampling-interval median / largest gap. The current preview exports to `*.xls` (Excel 2003 SpreadsheetML, typed cells). The **metric inventory** (`GET /api/v1/metrics/{db}`) also exports to **CSV** in one click: database, metric name, type, first point and last point (each with a local-time + UTC-offset text column and a millisecond epoch column), plus the metric's Label from `metrics.json` metadata, with a UTF-8 BOM, CRLF endings and RFC 4180 quoting for names containing commas / quotes / newlines. Time cells are `YYYY-MM-DD HH:mm:ss (UTC+08:00)`; the trailing offset stops Excel/WPS from auto-converting the cell to a date, so seconds are not hidden and the timezone is explicit. The inventory also shows **Label / Unit / Tags** columns backed by `GET /api/v1/metrics/{db}/metadata` (`—` for empty values); an **Edit** button on each row opens a dialog to set display name, unit and `key=value` tag lines, saved through `PUT /api/v1/metrics/{db}/metadata`. Value types are probed by the engine and are not editable |
| **Backup** | Trigger a backup and show the result: enter the server-side target directory and pick the range with the **same "time range" control as the metrics panel** (day mode): the trigger shows `start day → end day`, the popover holds the presets (Today / 3d / 7d / 30d / No range) plus the **From day / To day** pickers (day granularity, server local time, both inclusive); an empty side means unbounded on that side, and both empty (or "No range") backs up the whole database. The result shows the mode (full = replace on restore / day range = merge on restore), the effective range and day count, file count and total bytes |
| **Access control** | Users (create / change password / change role / enable-disable / remove) and API tokens (issue / revoke; the plaintext is shown once). The token table has an explicit **Refresh** button, **hides retired `console login` sessions by default** (tick **Show retired sessions** to inspect them), and shows, per token, the last database it accessed, the last-use timestamp and the current write rate (points/s + payload bytes/s) reported by `GET /api/v1/admin/tokens`; its first row is the **static token** (`config-token`, i.e. `rtdb.token`, where the Smart Site demo client's writes are counted). The write-rate column sits **directly after the token id** (ids are abbreviated, the full id is in the tooltip), so it stays visible without horizontal scrolling, and the panel re-reads the endpoint every 5 s so the rates stay live. A hint explains that tokens are server-side credentials and closing a client does not revoke them |

Status data comes from `GET /api/v1/status`; everything else mirrors the endpoints documented in
[04 — HTTP API](./04-http-api.md).

The database-detail response (`GET /api/v1/databases/{db}`) also carries `metricCount`, the number of distinct
metric names across all existing day directories plus buffered metrics (equal to the `GET /api/v1/metrics/{db}`
length; see [04 — HTTP API](./04-http-api.md) §5.1). The Databases panel renders it as the **Tag count** column
between Size and Status, showing `—` against older servers that omit the field.

All panels (Status, Metrics, Databases, Backup and Access control) stretch to fill the available workspace area; only the content padding remains, and the sidebar keeps its width.

The **Version info** section and the top-bar badge both read the `build` block of that response, so the console
states which runtime answers (`Node.js` or `Go`), the release tag of the deployed package and its build
date without opening a shell on the server. Servers built before the block landed leave those fields empty
and the badge hidden; see [04 — HTTP API](./04-http-api.md) §8 for the field semantics.

The top bar carries one extra entry on its right edge: **API docs** opens the server's built-in reference
(`/api/docs`) in a new tab. The URL follows the applied API base URL — relative in the bundled form,
`<remote>/api/docs` in the standalone form — so it always documents the instance the console is talking to.
The reference page is generated by the server from its route table and is public (no sign-in needed); see
[04 — HTTP API](./04-http-api.md) §8.1.

---

## 5. Languages

The console ships **16 locales** and starts in **English**:

| Locale | Code | Dictionary |
| ------ | ---- | ---------- |
| Simplified Chinese | `zh` | `rtdb-web/src/locales/zh.ts` |
| English (default) | `en` | `rtdb-web/src/locales/en.ts` (source of truth) |
| Traditional Chinese | `zh-TW` | `rtdb-web/src/locales/zh-TW.ts` |
| Japanese | `ja` | `rtdb-web/src/locales/ja.ts` |
| Korean | `ko` | `rtdb-web/src/locales/ko.ts` |
| Thai | `th` | `rtdb-web/src/locales/th.ts` |
| German | `de` | `rtdb-web/src/locales/de.ts` |
| French | `fr` | `rtdb-web/src/locales/fr.ts` |
| Russian | `ru` | `rtdb-web/src/locales/ru.ts` |
| Brazilian Portuguese | `pt-BR` | `rtdb-web/src/locales/pt-BR.ts` |
| Indonesian | `id` | `rtdb-web/src/locales/id.ts` |
| Vietnamese | `vi` | `rtdb-web/src/locales/vi.ts` |
| Mexican Spanish | `es-MX` | `rtdb-web/src/locales/es-MX.ts` |
| Turkish | `tr` | `rtdb-web/src/locales/tr.ts` |
| Malay | `ms` | `rtdb-web/src/locales/ms.ts` |
| Arabic | `ar` | `rtdb-web/src/locales/ar.ts` |

- The top bar and the top-right corner of the sign-in page host a language picker
  (`components/LocaleMenu.vue`): the trigger shows the active code (`CN` / `EN` / `TW` / `JP`…), and each
  row pairs a code badge with the locale's endonym; the active row carries a primary-coloured left bar and
  badge. Selecting a row switches immediately; an outside click or Escape closes the menu.
- Every dictionary is typed as `Record<MessageKey, string>` against the English source of truth
  (`locales/en.ts`), so `npm run typecheck` in `rtdb-web/` (also part of `npm run build`) fails
  when any locale misses a key, keeping all dictionaries in lockstep.
- The choice is persisted in `localStorage` under `rtdbAdminLocale` and survives a reload; `<html lang>`
  and the document title follow it.
- Arabic follows the Smart Scada decision: only the copy is translated and the shell stays LTR (sidebar
  on the left, tables left-to-right). `styles.css` supplies an Arabic-capable font stack, resets the
  Latin letter-spacing that would break joining glyphs, and isolates inherently LTR content (numbers,
  protocol names, timestamps) inside any region that opts into `dir="rtl"` on its own.
- Switching language is purely local: nothing is sent to the server, and already displayed notices are
  re-rendered in the new language.
- Messages may contain `{placeholder}` segments (`{database}`, `{days}`, `{time}`, …) that `t()` fills from
  the values passed by the panel.

## 6. Interface themes

The top bar and the sign-in page carry a **theme picker** (`components/ThemeMenu.vue`) whose behaviour
matches the Smart Scada palette switcher:

| Theme | `data-theme` | Notes |
| ----- | ------------ | ----- |
| Follow system | resolves to `light` / `dark` | Reads `prefers-color-scheme` and follows OS changes |
| Light | `light` | The console's light palette |
| Dark (default) | `dark` | Dark surfaces and a dark sign-in card; used on a fresh browser profile |
| Classic | `classic` | Smart Scada's flat light skin (grey canvas, `#2196F3` accent, 4px radii) |
| Enterprise Blue | `enterprise-blue` | Pale blue canvas with deep-blue text and accent |

- The theme is written as `data-theme` on `<html>`; `styles.css` overrides the same set of CSS tokens per
  theme, so components only consume variables and never know which skin is active.
- **Dark is the default theme.** The choice is persisted in `localStorage` under `rtdbAdminTheme` and
  survives a reload. "Follow system" stores only the preference; the applied attribute is `light` or
  `dark`.
- Theme and language are independent and can be combined freely; the sidebar stays a dark rail in every
  theme.

## 7. Troubleshooting

| Symptom | Cause | Fix |
| ------- | ----- | --- |
| `/admin` returns 404 | Web console bundle (`rtdb-web/dist`) not built, or `admin.enabled: false` | Run `npm run build` in `rtdb-web/`; enable `admin` |
| Page loads but assets 404 | Opened `/admin` without the trailing slash from a custom proxy | Use `/admin/`; keep the 301 redirect |
| Root `/` returns `E_NOT_FOUND: Unregistered route: /` | Older server without the root redirect, or `admin.enabled=false` | Upgrade to a build with the root redirect; with the bundled console disabled, open `/admin/` and serve your own static site |
| Console shows `E_AUTH` / `401` | Not signed in, token expired, or anonymous access to a protected endpoint | Sign in; paste a valid token; check `rtdb.token` |
| Sign-in returns `401 E_AUTH` | Wrong user name / password, or the instance has a non-empty user directory without that user | Use `admin` / `admin` on a fresh instance, otherwise the credentials your operator provisioned |
| Default administrator password forgotten | Only the scrypt hash is stored, so it cannot be recovered | Change it with an admin token (`PUT /api/v1/admin/users/admin`), or stop the server, delete `rtdb-users.json` and restart (an empty directory recreates the default administrator) |
| Standalone console cannot reach the API | CORS disabled, or the origin is not allow-listed | Set `cors.allowedOrigins` and restart |
| Access control panel returns 403 | Token role is not `admin` | Issue an `admin`-role token |
| Reload keeps landing on the sign-in page | The stored token was rejected (`GET /api/v1/auth/session` returned 401) and the console cleared it | Sign in again, or paste a new token under the sign-in page's token section |
| Saving the connection settings returns to the sign-in page | The token was cleared in the **Connection** dialog (same as signing out) | Sign in again, or enter a valid token in the dialog |

## 8. Next steps

- [08 — Operations & maintenance](./08-operations.md)

---

## Revision history

| Date | Change | Model |
| ---- | ------ | ----- |
| 2026-10-17 | Revision-history section introduced (earlier revisions of this page predate the log) | DeepSeek-V4.1-Flash |
| 2026-10-17 | Documented the root `/` 302 redirect to `/admin/` and added an `E_NOT_FOUND: Unregistered route: /` troubleshooting row | DeepSeek-V4.1-Flash |
| 2026-10-17 | Documented console sign-in (default administrator `admin` / `ss-rtdb`, Sign in / Sign out, pasting an existing token) and added two sign-in troubleshooting rows | DeepSeek-V4.1-Flash |
| 2026-10-17 | Sign-in form moved to the top and pre-filled with `admin` / `ss-rtdb`; the header always shows a Sign in / Sign out entry point | DeepSeek-V4.1-Flash |
| 2026-10-17 | Console internationalised (English default + Chinese) with a header language switch persisted in `localStorage`; added §5 "Languages" and renumbered the following sections | DeepSeek-V4.1-Flash |
| 2026-10-17 | Databases panel reworked into two categories: location / size / status from the new `GET /api/v1/databases/{db}` endpoint (expandable per-day detail, retention read back) and a database-name filter whose result is the inventory table | DeepSeek-V4.1-Flash |
| 2026-10-17 | Location column shows the server-reported directory, now relative to the working directory instead of an absolute host path | DeepSeek-V4.1-Flash |
| 2026-10-17 | Token table: Refresh button, last accessed database + timestamp and write-rate columns, plus a hint that closing a client does not revoke a token | DeepSeek-V4.1-Flash |
| 2026-10-17 | Token table now pins a static-token row (`config-token`, i.e. `rtdb.token`) showing its access time and write rate, so static-token clients such as the demo are no longer invisible | DeepSeek-V4.1-Flash |
| 2026-10-17 | Token table re-laid out: the write-rate column follows the token id, ids are abbreviated (full value in the tooltip), owner/role and created/expires are merged, so the table no longer overflows horizontally; the panel silently re-polls every 5 s | DeepSeek-V4.1-Flash |
| 2026-10-17 | Metrics panel: second-precision pickers with quick ranges, raw vs windowed aggregation (`query/aggregate`), interpolation / aggregation rules and measured sampling-interval hints, and `*.xls` export of the preview | DeepSeek-V4.1-Flash |
| 2026-10-17 | Range merged into a single "time range" control: the trigger shows the span, the popover holds presets plus start/end, and presets query immediately | DeepSeek-V4.1-Flash |
| 2026-10-18 | Added the **API docs** nav entry (opens the server's `/api/docs` in a new tab; URL follows the applied API base URL) to §4 | DeepSeek-V4.1-Flash |
| 2026-10-18 | Metrics panel: the **Window** now drives interpolation as well (resampling stride `start, start + window, …`), so the window input is editable in both modes and the row **Limit** applies to raw queries only | DeepSeek-V4.1-Flash |
| 2026-10-18 | Backup panel gains an optional **start / end day** range (day granularity) and reports the backup mode (full vs day range) plus the effective range and day count | DeepSeek-V4.1-Flash |
| 2026-10-18 | Metric inventory gains **Export CSV** (database / metric / type / first-last local time and ms epoch; UTF-8 BOM + CRLF + RFC 4180 quoting) | DeepSeek-V4.1-Flash |
| 2026-10-18 | CSV time cells are now `YYYY-MM-DD HH:mm:ss (UTC+08:00)`, fixing Excel auto-converting them to dates (`1970/1/1 8:29`, seconds dropped, timezone unclear) | DeepSeek-V4.1-Flash |
| 2026-10-18 | Metrics "time range" control gains a **day picker** (From day / To day, whole local days, synced with the exact fields) and an inline message for empty/inverted ranges | DeepSeek-V4.1-Flash |
| 2026-10-18 | Metric inventory gains **Latest value / Updated** columns and a **Refresh live values** button (`query/last`, max 200 metrics with 6 in flight); the preview variable becomes a **combobox** that redraws on change | DeepSeek-V4.1-Flash |
| 2026-10-18 | Metrics panel merged into **one card with two tabs** (Metric inventory / Range preview); `Select` on a row switches to the preview tab, cutting vertical scrolling |
| 2026-10-18 | Backup panel picks its range with the shared **"time range" control** (day mode): presets Today / 3d / 7d / 30d / No range, either side may stay empty (unbounded); the control gains `granularity` (datetime / day) and `disabled` props | Step-5-Preview |
| 2026-10-18 | Inventory `Select` opens a **modal query dialog** (default range = today, `query/range`, point table capped at 500 rendered rows) with an **Export CSV** of exactly the queried points | Step-5-Preview |
| 2026-10-18 | Metric inventory becomes **paged** (50/100/200/500 rows, default 100, page bar with range note) and reads its **Latest value / Updated** columns with one `POST /api/v1/query/last-batch` per page instead of one `query/last` per metric; the 50-metric cap and its concurrency helper are gone | Step-5-Preview |
| 2026-10-18 | Query dialog **queries on open** (today) and renders the result as a **paged list, 20 rows by default** (20/50/100/200, page bar + range note); CSV export still contains every returned point | Step-5-Preview |
| 2026-10-18 | §4 status panel adds process CPU usage (single core / machine), resident memory, memory and heap usage | DeepSeek-V4.1-Flash |
| 2026-10-18 | Inventory row button label changed from `Select` to `View` (zh: 查看), matching what the button actually does | DeepSeek-V4.1-Flash |
| 2026-10-18 | Access-control token table hides retired `console login` sessions by default (tick "Show retired sessions" to inspect them) and reports how many are hidden | DeepSeek-V4.1-Flash |
| 2026-10-18 | Inventory live values and the `Updated` column now **auto-refresh every 5 s** by default (one `query/last-batch` per visible page; paused on the preview tab or a hidden tab), with the manual button and an on/off switch kept | DeepSeek-V4.1-Flash |
| 2026-10-18 | Sidebar navigation reordered: **Metrics** now follows **Databases** (Overview holds Status; the Data group is Databases / Metrics / Backup) | DeepSeek-V4.1-Flash |
| 2026-10-18 | Branding and sign-in page reworked: adopts the Smart Site logo v3 set (`src/assets/brand/` — horizontal lockup on the sign-in page, card icon, sidebar icon and favicon); the sign-in page is now a dark brand panel (grid / glow / feature list / version and site link) plus a white card (icon heading, password visibility toggle, server address, collapsible token section, copyright) with a narrow-screen layout; §1 documents the brand assets | DeepSeek-V4.1-Flash |
| 2026-10-18 | Console now uses a **sign-in gate + sidebar workspace**: an unauthenticated visitor only sees the full-screen sign-in page (server address, password sign-in, token sign-in, connectivity test) and the workspace mounts after the session is verified; the layout is re-cut into a grouped left sidebar (Overview / Data / Security) + top bar + content, connection settings move into a **Connection** dialog, the status panel is grouped into five card sections, and narrow screens collapse the sidebar and scroll wide tables; §2 / §3 / §4 / §5 / §6 updated | DeepSeek-V4.1-Flash |
| 2026-11-14 | Locale set expanded to 14 (Simplified/Traditional Chinese, English, Japanese, Korean, Thai, German, French, Russian, Brazilian Portuguese, Indonesian, Vietnamese, Mexican Spanish, Turkish); the toggle button became a dropdown picker whose trigger shows the active code; §5 "Languages" rewritten as a locale / code / dictionary table | DeepSeek-V4.1-Flash |
| 2026-12-06 | Locale set aligned with Smart Scada at 16 (adds Malay `ms` and Arabic `ar`); Arabic typography (font stack, letter-spacing reset) and local RTL bidi isolation added while the shell stays LTR | DeepSeek-V4.1-Flash |
| 2026-12-06 | Added the theme switcher (Follow system / Light / Dark / Classic / Enterprise Blue) to the top bar and sign-in page; `styles.css` now overrides design tokens per `data-theme`, with a new §6 "Interface themes" and renumbered sections | DeepSeek-V4.1-Flash |
| 2026-12-07 | Dark is now the default theme: a fresh browser profile applies `dark`, while an explicit user choice is still persisted | DeepSeek-V4.1-Flash |
| 2026-12-05 | Repository restructured for the dual-runtime layout: the Node workspace moved from `src/` to `rtdb-node/` and the Web console was extracted from `packages/admin` to the standalone `rtdb-web/` project (own `package.json`, lockfile and build); commands and paths updated accordingly | DeepSeek-V4.1-Flash |
| 2026-12-06 | `auth.enabled` now defaults to `false`, so the console starts in `open access` without signing in; when authentication is enabled the bootstrap administrator is `admin` / `admin`, and the sign-in form plus all 16 locale hints were updated | Tencent Hunyuan Hy |
| 2026-12-09 | §4 Status panel gains a **Build** section (backend runtime / version / release date) and the top bar a runtime identity badge, both fed by `build` in `GET /api/v1/status`; all 16 locales gained the five new keys | DeepSeek-V4.1-Flash |
| 2026-12-09 | Renamed that section from **Build** to **Version info** in all 16 locales (the fields are unchanged) | DeepSeek-V4.1-Flash |
| 2026-12-12 | §4 documents that all panels stretch to fill the available workspace area (the 1280px content cap was removed); only content padding remains | Tencent Hunyuan Hy |
| 2026-12-12 | §4 Databases panel now lists each day's individual files (relative name and size) under the aggregate day row; 16 locales gained the File name label | Tencent Hunyuan Hy |
| 2026-12-14 | §4 Databases panel: the per-day detail no longer prints every file inline — clicking a day row opens a dialog with that day (relative file name and size); 16 locales gained the three new keys (hint / title / close) | DeepSeek-V4.1-Flash |
| 2026-12-15 | §4 Databases panel: the per-day file dialog gains a **Modified** column fed by `days[].files[].modifiedAt` (local time, `—` when an older server omits the field); all 16 locales gained the key | DeepSeek-V4.1-Flash |
| 2026-12-15 | §4 Status panel gains a **Disk space** group (usage / used / available / total / monitored path, `—` against older servers or when unmeasurable) and `warning` / `critical` alert banners fed by the `disk` block of `GET /api/v1/status`; all 16 locales gained the eight new keys | DeepSeek-V4.1-Flash |
| 2026-12-19 | §4 notes that `GET /api/v1/databases/{db}` now returns `metricCount` (distinct metric names across existing day directories plus buffered metrics), ready for the console's upcoming label-count column; the column itself is not rendered yet | DeepSeek-V4.1-Flash |
| 2026-12-19 | §4 Databases panel now renders `metricCount` as the **Tag count** column between Size and Status (`—` on older servers); all 16 locales gained the key | Tencent Hunyuan Hy |
| 2026-12-19 | §4 Databases expanded detail gains a **Database metadata files** section listing `metadataFiles[]` (name / bytes / modified time; hidden against older servers); all 16 locales gained the title key | Tencent Hunyuan Hy |
| 2026-12-19 | §4 the database-metadata table gains a **Download** button per row, calling `GET /api/v1/databases/{db}/metadata/{file}` to fetch the server file; all 16 locales gained the label | Tencent Hunyuan Hy |
| 2026-12-19 | §4 metric inventory gains **Label / Unit / Tags** columns backed by `GET /api/v1/metrics/{db}/metadata` and an **Edit** dialog saving through `PUT`; all 16 locales gained the keys | Tencent Hunyuan Hy |
| 2026-12-29 | §4 both CSV exports (metric inventory and the historical-data dialog) append the metric's **Label** column sourced from `metrics.json` metadata | DeepSeek-V4.1-Flash |
| 2026-12-30 | §4 the Range preview metric dropdown now shows the metric's **Label instead of the metric ID** (falling back to the metric name when unset, with the full ID in the hover tooltip) | Tencent Hunyuan Hy |
