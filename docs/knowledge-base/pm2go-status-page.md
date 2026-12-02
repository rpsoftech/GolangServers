# pm2go hub: public read-only status page

Issue #198. Code: `servers/pm2go/hub/statuspage.go` (backend), `hub/statusui/` (the public files), `hub/ui/status-page.js` (admin settings card). Tests: `hub/statuspage_test.go`, `hub/uitest/status-page.test.js`.

## What it is

A page at `/status` on the hub, no login, no cookie. **Off by default**: while it is off every `/status...` path answers `404`. The admin opts in each process or server group on Settings, "Public status page", and picks the public name of each.

The public sees, per item, only: the public name, `up`, `down` or `unknown` (no data), uptime percent over the last 30 days, and the time of the last incident. Plus an optional page title and an optional manual incident message (text the admin typed, shown on top). No logs, hostnames, paths, ids, metrics, tags or version numbers.

## Routes

| Route | Answer |
|---|---|
| `GET /status` | static HTML (`statusui/index.html`) |
| `GET /status/status.js`, `/status/status.css` | static files, no inline code |
| `GET /status/data.json` | the payload below |
| `GET /api/settings/status-page` | admin: read the settings |
| `PUT /api/settings/status-page` | admin: write them (audit action `settings.status_page`, counts only) |

Payload (fixed shape, built only from the `statusItem` type): `{title, incident?, overall (ok|degraded|unknown), updated_at, window_days, items:[{name, status, uptime_pct|null, last_incident|null}]}`. `uptime_pct` is rounded down to 2 decimals so 99.999 never shows as 100. Times are unix seconds.

## Settings

Stored in the `settings` table under key `status_page` (JSON `StatusPageSettings`, no table and no migration: hub migration 17 was reserved for this issue and stays unused). Items are `{kind: "process", server, name, label}` or `{kind: "group", group, label}`. `server`, `name` and `group` select what is measured and are never published; only `label` is. Limits: 50 items, title 80 characters on one line, label 60, incident message 500 characters. Duplicates are refused. A group means the server groups of #137: all processes on the servers in that group.

The settings are plain JSON in the settings table so the config export (#196) can include them as they are (generic key/value format).

## Uptime and status

- **Source**: the `events` table (types `online`, `exit`, `errored`, `stopped`), nothing new is stored. The calculation (`computeUptime`) replays events over the last 30 days; the newest event before the window gives the state at its start.
- A process is up while at least one instance is up; an item (a group) is up while all its known processes are. Time before the first event is unknown and not counted; no events at all gives `null`, never 100 %.
- A manual stop counts as downtime but is not an *incident*. The last incident is the last up-to-down change that was not manual.
- **Current status** comes from the live registry: `down` when the server is offline or any selected process is not `online`, `unknown` when the process is not in the snapshot. The stored events cannot see an agent that was offline, so downtime from an offline agent is not in the percentage (known limit).
- Retention: events are pruned with the hub retention (`retention_days` in config.json); the percentage covers what is kept.

## Load, rate limit, cache

- The payload is built at most once per 15 s (`statusCacheTTL`) and shared by all visitors; saving the settings drops the cache. Visitors never reach the database.
- Own rate limit per client address (`clientIP`, so `PMGO_TRUST_PROXY` rules apply): default 60 requests per minute, burst 20, answer `429` with `Retry-After`. `PMGO_STATUS_RATE_LIMIT=<n per minute>` changes it, `off` disables it. It is **not** switched off by `PMGO_RATE_LIMIT=off` and not part of the `/api/` buckets (the path is outside `/api/`).
- The page refreshes every 30 s and costs one `data.json` request.

## Headers and the CSP decision

Public responses override the hub-wide headers: `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'none'; font-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'` (stricter than the dashboard: no inline styles either), `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Resource-Policy: same-origin`, `Cache-Control: public, max-age=15`. No `Set-Cookie`, and incoming cookies are ignored: the handlers never read the session.

**Framing decision**: `X-Frame-Options: DENY` and `frame-ancestors 'none'` stay. The page cannot be embedded in other sites. Reason: embedding is not needed for a status page link, and denying it removes clickjacking and data-scraping-by-iframe questions. If embedding is wanted later, change `statusCSP` and the `X-Frame-Options` line together and add a test.

The page writes everything with `textContent`, so an admin-typed title, label or incident message cannot inject markup.

## Not done

An optional separate listener (own port) was not built: use the reverse proxy to expose only `/status` and `/status/` (and keep `/api/` private) if the dashboard must not be public. Everything under `/status` is the full public surface.

## Tests

- Uptime maths with fixed times: crash, manual stop, unknown prefix, two instances, groups, no data.
- Privacy test (`TestStatusPayloadLeaksNothing`): a hub with a private host name, process name, group, paths, pid, log line and tags; the HTML, JS, CSS and JSON must contain none of them, and the JSON keys must be exactly the allowed ones.
- Headers, no cookie, no inline script or style in the page, `404` when off, cache TTL and rate limit with a fake clock, settings validation and the admin API.
