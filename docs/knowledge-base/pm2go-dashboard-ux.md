# pm2go dashboard: tags and groups, search, mobile layout, light theme, CSV export

Issue #137. Code: `servers/pm2go/hub/api_tags.go`, `csv.go`, `api_export.go`, UI `hub/ui/tags.js`, `search.js`, `theme.js` and edits in `style.css`, `core.js`, `charts.js`, `proc-table.js`, `page-overview.js`, `page-server.js`, `page-alerts.js`, `page-issues.js`, `page-audit.js`. Tests: `hub/dashboard_ux_test.go`, `hub/accounts_test.go` (role matrix), JS `hub/uitest/dashboard.test.js`.

## Tags and groups

Each server has an optional **group** (one, free text, at most 40 characters, no comma or control character) and up to **12 tags**. Tags are lower case, 1 to 32 characters of `a-z 0-9 . _ : / -`, starting with a letter or digit. The hub lower-cases, de-duplicates and sorts them and refuses anything else with `400` and a message.

- Storage: table `server_labels(server PRIMARY KEY, grp, tags, updated_at)`, **migration 13**. Tags are stored comma-joined (the tag alphabet has no comma). A server with no group and no tags has no row. The row is kept when the server is offline; there is no cleanup for servers that never come back.
- API: `GET /api/tags` (viewer) returns `[{server, group, tags}]` for servers that have labels; `PUT /api/servers/{name}/tags` (operator) body `{group, tags}` replaces both, `404` for a server the hub has never seen; `DELETE /api/servers/{name}/tags` (operator) clears. Every change is an audit entry `server.tags`.
- UI: overview groups the cards by group (servers without a group last under "Ungrouped"; one flat grid when nothing is grouped), shows tag chips on each card, has a text filter, a group select and tag chips (several tags = all must match). The state lives in the URL hash: `#/?q=web&tag=prod,eu&group=EU`, so a filtered view can be bookmarked or shared. The server page shows the labels and an "Edit tags" form for operators. The alerts page has the same group and tag chips (`#/alerts?tag=prod`): they filter active alerts and history by the tags of the alert's server.
- Not done (stretch goal): alert rule scope by tag. `Rule.Server` stays a server name or `*`.

## Search and shortcuts

- Search box in the header, key `/`. Items are built in the browser from `/api/servers`, `/api/tags`, `/api/servers/{name}` (processes, at most 40 servers, so one search stays below the read rate limit burst) and `/api/issues?status=open`, cached 15 s. A viewer finds exactly what the viewer may read. Every word must appear in the name or the extra fields (host name, group, tags, namespace, status); names that start with the first word rank first; at most 6 results per kind; arrow keys and Enter work.
- Overview filter and process table filter are instant and client side. The process filter (server page) keeps its text in the hash as `pq`; it keeps one view alive across the 3 s refresh, so typing is never interrupted.
- Shortcuts: `/` search, `?` help, `t` cycle theme, `Esc` close. They never fire while typing in a field and are ignored with Ctrl, Alt or Meta.

## Theme

`theme.js` is loaded in `<head>`, reads `localStorage` key `pm2go-theme` (`light` or `dark`; no key = follow the system) and sets `data-theme` on `<html>` before the first paint. The "Theme" button in the header (and key `t`) cycles system, light, dark and redraws the page. A blocked `localStorage` (private mode) is tolerated: the choice then lasts for the page only.

All colours are CSS variables in `style.css`. The light palette exists twice, in `@media (prefers-color-scheme: light) { :root:not([data-theme]) }` and in `:root[data-theme=light]`, because CSS cannot share a block between a media query and a selector; a unit test asserts both are identical and that dark and light define the same variables. A second test fails when a colour literal is added to the stylesheet outside the variable blocks (the few fixed ones: white text on solid badges, the dark text on the amber badge and the flame graph labels).

SVG charts and flame graphs read colours from the variables at draw time (`C.blue` etc. in `charts.js` are getters, `readCssVar` in `theme.js`).

**Contrast**: `dashboard.test.js` parses `style.css` and checks WCAG contrast of the text pairs in both themes: text and dim text on bg, panel and panel2, accent, ok, warn, crit, info text on those, log colours on the code background, white on solid badge and primary button fills, and chart line colours at 3:1 against the panel. Add a new text colour pair to that test when you add one.

## Mobile layout

- Below 1180 px the header collapses: brand, "Menu" button and search stay; navigation, account, theme and sign out open with the menu. (The full header needs about 1190 px.)
- Below 760 px: smaller page padding, rows wrap, charts and grids are one column (`minmax(min(320px, 100%), 1fr)`), tables scroll sideways **inside** their card (`.tablewrap`) with a sticky first column, the search results become a full width sheet.
- Touch targets: buttons, selects and inputs are at least 40 px high on narrow or coarse pointer screens (36 px for small buttons).
- Checked: no horizontal page scroll at 360, 375, 768 and 1440 px on every page in both themes (see the PR for the list).

## CSV export

`?format=csv` on the page routes, same filters, same role as the JSON route (the CSV handler runs inside the route's role wrapper via `csvOr` in `api.go`; the role matrix test has an entry for each):

| Route | Role | Filters | Columns |
|---|---|---|---|
| `GET /api/servers/{name}/metrics?format=csv` | viewer | `range` (15m, 1h, 6h, 24h, 7d), `series=procs` for per-process rows | host: time, cpu_percent, mem_percent, load1, disk_percent, net_rx_bytes_per_s, net_tx_bytes_per_s |
| `GET /api/deployments?format=csv` | viewer | `server`, `name`, `since`, `limit` | time, server, process, revision, previous_revision, branch, subject, author, dirty |
| `GET /api/issues?format=csv` | viewer | `status`, `limit` | last_seen, first_seen, server, process, status, count, source, sample, stack, fingerprint |
| `GET /api/alerts/history?format=csv` | viewer | `limit` | time, state, level, rule, server, process, message, value, notified_count, silenced, notify_error |
| `GET /api/audit?format=csv` | admin | `user`, `action` (`user.*` prefix form), `failed=1`, `limit` | time, user, ip, action, target, detail, success |

Rules (`csv.go`): RFC 4180 quoting by `encoding/csv`, CRLF line ends (an embedded newline in a quoted cell is written as CRLF too), UTF-8 without a byte order mark (Excel may need "import as UTF-8"), times as UTC RFC 3339. **Formula injection**: any text cell starting with `=`, `+`, `-`, `@`, tab or carriage return gets a leading single quote. Numbers and times formatted by the hub never get it, so a negative number stays a number. Header `Content-Disposition: attachment`, `Content-Type: text/csv; charset=utf-8`.

**Streaming**: rows are written as they are read and flushed every 500 rows. Audit pages through the table in blocks of 500, deployments and alert history stream from the database cursor, issues from the in-memory list. Without `limit` an export is capped at 200000 rows. The metrics export reuses the aggregation of the JSON route in a buffer (240 points per series at most, so it is small). An error after the first row cannot change the status code (the client sees a truncated file).

The pages show "Export CSV" links (server page: host and process CSV for the chosen range and deployments, alerts: history, issues: current status tab, audit: current filters). They are plain `<a download>` links: a cookie session works and nothing is sent in the URL that is not a filter.

## Limits and decisions

- No build step and no inline script: CSP is unchanged. No `innerHTML` with data (a unit test scans every UI file for `innerHTML =`, `insertAdjacentHTML` and `document.write`).
- Tags are not in the `/api/servers` summary; the overview makes a second small request. Why: `api.go` is a hot file and the labels change rarely.
- Search over processes needs one request per server (cached). A hub with hundreds of servers would want a server side search route; not needed at the sizes pm2go targets.
- Not visually checked: flame graph colours in the light theme (they read variables but no profile was captured in the browser check).

## Help link

`hub/ui/help.js` adds a "Help" link to the top bar, next to the account link, for every role. It opens `pm2go-operator-guide.md` on GitHub in a new tab (`rel="noopener noreferrer"`); the tooltip names the troubleshooting runbook, which the guide links to. The URL is the constant `HELP_URL` in `help.js` (branch `main`). The docs are not embedded in the binary, so a hub without internet access shows a link that does not open; that was a deliberate choice for issue #175. `core.js` `shell()` calls `helpLink()` when it is defined. Test: `hub/uitest/help.test.js`.
