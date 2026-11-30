# pm2go hub: logs, request ids, config check, secrets and heartbeat

Issue #142. Shared helpers live in `utility/ops/` (no `go.mod` change, imported only by `servers/pm2go`). Practice list: `engineering-practices.md`.

## Shared packages (`utility/ops/`)

| Package | What it does |
|---------|--------------|
| `requestid` | Middleware. Reuses an inbound `X-Request-Id` when it is 8 to 64 characters of `A-Za-z0-9._-`, else generates 16 hex characters. Puts it in the context and on the response. `FromResponse(w)` lets error helpers read it without the request. |
| `jsonlog` | `log/slog` JSON (or text) logger. Redacts the value of attributes named `password`, `token`, `secret`, `key`, `authorization`, `cookie` (also `api_key`, `x-secret`, ...). `LevelFromEnv`. `AccessLog` middleware: one line per request with `method`, `route` (the matched pattern such as `GET /api/servers/{name}`, `unmatched` for no match, never the raw path), `status`, `duration_ms`, `bytes`, `request_id`, `client_ip`, `user` when known. Never the body, query string or headers. `GET /healthz` is logged at debug only. A WebSocket upgrade is logged once, at the upgrade, with status 101. |
| `heartbeat` | Dead man's switch client. GET (or POST) a push URL every `interval` plus up to 10 % random jitter, with a timeout, only while a health function says ok. Errors and logs contain the host only: path, query and token are scrubbed. `Status()` never contains the URL. Injectable clock for tests. |
| `envcheck` | Collects configuration problems (`Required`, `ListenAddr`, `URL`, `ReadableFile`, `IntRange`, `DurationRange`, `Pair`) and returns all of them in one error. |

## Hub logging

* Every line is JSON on stderr. `--log-format text` (or `PMGO_LOG_FORMAT=text`) gives readable lines for development. `--log-level debug|info|warn|error` or `PMGO_LOG_LEVEL`. Invalid values stop the start.
* `log/slog` is the default logger and the standard `log` package is routed through it, so older `log.Printf` lines are JSON too.
* Chain: request id, access log, security headers, router. The access log reads the route pattern from the same `*http.Request` the router sees: do not copy the request with `WithContext` between the access log and the mux. Authentication reports the user with `jsonlog.SetUser`.
* API errors: `{"error": "...", "request_id": "..."}` with the same id as the `X-Request-Id` header and the access log line. `httpErr` is the only error writer in the hub. The UI shows `message (request ID)` in error toasts.
* Secrets: never log request bodies or query strings. Audit entries for the ops settings name the changed fields, never values. Tests use sentinel values.

## Fail fast configuration

`pm2go hub --check-config` validates and exits 0 (`configuration ok`) or 1 with every problem listed, and changes no file. The normal start runs the same check and refuses to start with the same list.

Checked: `config.json` is valid JSON with known keys only (a typo such as `lisen` is an error; `trust_proxy` is rejected with a hint, it is only read from `--trust-proxy` / `PMGO_TRUST_PROXY`), listen address, numeric ranges (`retention_days`, `log_*`, `profile_*`), `public_url`, TLS cert/key pair complete, readable and a valid pair, `acme_domain` is a plain host name, the ACME HTTP-01 listener is on port 80, `acme_http` without TLS, trust proxy with a non-loopback listener (set `PMGO_TRUST_PROXY_ACK=1` to say a firewall or container network lets only the proxy reach it; the image and compose files do), log level and format, the secret key (malformed, missing or wrong for the database, `pm2go-secrets.md`), and the settings stored in `hub.db` (read only): alert channels (`Destination.Validate`), heartbeat URLs, interval and mode.

## Secrets off command lines

* `pm2go link --key-file FILE` or `--key-stdin`. `--key KEY` still works but prints a warning on stderr that it is visible in `ps`. A key file readable by other users prints a `chmod 600` warning (Unix). Giving more than one source is an error.
* The Agent keys page and Settings show `umask 077; echo 'KEY' > ~/.pm2go-agent-key` and `pm2go link --hub URL --key-file ~/.pm2go-agent-key`.
* `pm2go start --env KEY=VALUE` has `--env-file FILE` as the file form (existing). No other flag takes a secret: `update` and `deploy` use the stored link or SSH keys.
* `cli/secrets_test.go` parses the CLI source and fails when a flag named like a secret (`key`, `token`, `secret`, `password`, `pass`) has no `-file` or `-stdin` twin and is not on the reviewed list.

## Dead man's switch

Hub settings (Settings page, "Operations", admin; API `GET`/`PUT /api/settings/ops`):

| Setting | Meaning |
|---------|---------|
| `heartbeat_url` | Push URL of an outside monitor. Write-only: the API returns `heartbeat_url_set` and the host only. `clear_heartbeat_url: true` removes it. |
| `heartbeat_interval` | Seconds, 5 to 3600, default 60. |
| `heartbeat_when` | `healthy` (default) or `always`. |
| `hub_name` | See below. |

`PMGO_HEARTBEAT_URL` and `PMGO_HUB_NAME` fill values that are not set in the dashboard (compose passes them from `.env`).

Healthy means: the database answers, all migrations are applied, agents that are connected deliver metrics (some metric in the last 3 minutes), the alert engine evaluated in the last minute, and the log store had no write error since the last check. When not healthy the ping is skipped and the reason is shown on the Settings page (the monitor raises the alarm when pings stop). The Settings page shows last ok, last error and the skip reason.

Uptime Kuma: create a monitor of type "Push" on a different server, set the heartbeat interval a little above `heartbeat_interval` (for example 90 s for 60 s), copy the push URL into `heartbeat_url`. For backups create a second Push monitor with an interval of a little over the backup period and put its URL into the backup settings (`heartbeat_backup_url`, pinged after each verified backup, see `pm2go-backup.md`); it is separate from `heartbeat_url`.

## Alert polish

* `hub_name` (default: host name) is put in front of every notification: `[staging] CRITICAL Disk almost full` in plain text, email subject and Slack, bold in Telegram, a `hub` field in the webhook JSON.
* `pm2go hub test-alert [--level info|warning|critical] [--channel ID]` sends a test message through the real channel code to every enabled destination (or one) and prints `ok` or `FAILED` per destination; it exits 1 when one failed. Minimum levels and quiet hours do not apply to a test. The dashboard "Send test" button uses the same function (`Dispatcher.testDest`).
