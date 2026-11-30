# pm2go Prometheus metrics (hub and daemon)

Issue #134. Both the hub and the daemon can be scraped by Prometheus. The text exposition format is written by hand (`common/promtext.go`), so there is no new dependency and `go.mod` is unchanged. Files: `common/promtext.go` (writer), `common/promparse.go` (strict reference parser used by the tests), `hub/metrics.go` (collector), `hub/metrics_stats.go` (atomic counters and the HTTP middleware), `hub/api_metrics.go` (route, auth, extra listener), `daemon/metrics.go`.

## Hub

`GET /metrics`, content type `text/plain; version=0.0.4`.

Access, never unauthenticated on the public listener:

- **Normal listener**: `Authorization: Bearer pm2go_...` with an API token. No token gives 401. A browser session cookie gives 403 (a scraper is not a browser). The endpoint is read-only, so any token whose effective role is at least `viewer` works; create the scraper token with `role_cap` `viewer` on a viewer user. There is no separate `metrics` scope: adding one needs a schema change (`api_tokens.role_cap` has a CHECK constraint) and the issue promised no migration. Revisit when a migration is free.
- **Separate listener**: `config.json` key `metrics_listen`, for example `127.0.0.1:9109`. It serves `/metrics` only (every other path is 404). A loopback address needs no token. A non-loopback address (`0.0.0.0:9109`, `:9109`, a LAN IP) is refused at start-up unless `metrics_listen_force` is `true`; a forced listener still requires the API token.

Families (all prefixed `pm2go_`):

| Area | Metrics |
| --- | --- |
| build | `build_info{version,channel,go}` |
| agents | `agents_connected`, `servers_known`, `server_up{server}`, `server_last_seen_age_seconds`, `server_snapshot_lag_seconds`, host `server_cpu_percent`, `server_memory_used_percent`, `server_disk_used_percent`, `server_load1` |
| processes | `processes{server,status}`, `process_instances`, `process_cpu_percent`, `process_memory_bytes`, `process_restarts_total`, `process_unhealthy_instances` (labels `server`, `process` only; instances of one app are summed) |
| alerts | `alerts_firing{level}`, `alerts_pending{level}`, `alert_rules`, `alert_evaluation_duration_seconds_{count,sum,last,max}` |
| notifications | `notifications_total{kind,result}` (ok, failed, dropped, suppressed), `notification_queue_depth` |
| ingest | `log_lines_written_total`, `log_lines_dropped_total{reason}` (rate_limited, queue_full), `log_write_errors_total`, `log_queue_depth`, `log_queue_capacity`, `log_db_bytes`, `hub_db_bytes`, `events_written_total`, `sqlite_write_duration_seconds_{count,sum,last,max}` (metrics persist transaction), `table_rows{table}` |
| http | `http_requests_total{route,code}`, `http_request_duration_seconds` histogram (`route` is the mux pattern such as `GET /api/servers/{name}`, never the raw path; `code` is the class `2xx`..), `websocket_clients{kind}` (agent, logs) |
| self | `scrape_duration_seconds`, `metrics_dropped_series{kind}` |

Rules that keep it safe and cheap:

- **Bounded labels.** Process series are keyed by server and process name only. At most 2000 (server, process) pairs are reported per scrape; the rest are counted in `metrics_dropped_series{kind="process"}` and still counted in `processes{status}`. Route labels come from the fixed mux pattern set (`unmatched` for 404s). Notification `kind` is one of the fixed channel kinds. Names, secrets, tokens, URLs and log text never become labels or values.
- **Escaping.** Label values escape `\`, `"` and newline; invalid UTF-8 is replaced. Tests round-trip a process called `a"b\c<newline>d`.
- **No hot-path locks.** The collector reads atomics and one copy of the host table (`Registry.States`, a few microseconds under the registry lock). Counters are `atomic.Int64`; the route table is a `sync.Map`. Table row counts (`COUNT(*)` is slow on big tables) refresh in the background at most once a minute, so the series is missing until the first refresh finishes.
- **Alert evaluation time** is measured by `runEvaluate` in `hub/metrics_stats.go` (the same loop as `Engine.Run` plus a timer), so `hub/alerts.go` is untouched.

### Measurement

`go test -run xxx -bench Scrape50 -benchmem ./servers/pm2go/hub` (Apple M-series laptop, 50 agents with 20 processes each = 1000 processes): about 1.9 ms and 1.4 MB per scrape, 13k allocations. `TestScrapeUnder100msAndRegistryLockShort` fails when the same scrape takes over 100 ms or when copying the host table takes over 5 ms (generous limits for slow CI; the laptop figures are far below: the copy takes tens of microseconds).

## Daemon

Off by default. `pm2go daemon --metrics-listen 127.0.0.1:9110` or `--metrics-listen unix:/run/pm2go-metrics.sock` (socket mode 0600). The endpoint has no authentication, so only loopback addresses and unix sockets are accepted; anything else makes `pm2go daemon` exit with an error. A failed bind is logged and the daemon runs without metrics.

Families: `pm2go_daemon_build_info`, host (`host_cpu_percent`, `host_cpu_count`, `host_memory_{total,used}_bytes`, `host_disk_{total,used}_bytes`, `host_load{window}`, `host_uptime_seconds`), mounts, interfaces, fds, threads and IO (see `pm2go-host-metrics.md`), per instance (`process_up`, `process_status{status}`, `process_cpu_percent`, `process_memory_bytes`, `process_uptime_seconds`, `process_restarts_total`, `process_healthy` when the app has a health check and the state is known; labels `process`, `instance`), and SDK custom metrics as `pm2go_app_<sanitised name>{process,instance}`. Only gauges are exported (counters, meters and histograms have their own semantics). Names are sanitised to `[a-zA-Z0-9_:]`; caps: 500 instances per scrape, 50 custom gauges per instance, 1000 in total. Dropped series are counted in `pm2go_metrics_dropped_series`.

## Operating

Example files in `servers/pm2go/deploy/`: `prometheus.example.yml` (scrape config), `pm2go-alerts.example.yml` (Prometheus rules), `grafana/pm2go.json` (dashboard, import it and pick the data source).

Decisions and lessons:

- The encoder lives in `common/` and not in `hub/`, because the daemon uses it too and `daemon` must not import `hub`.
- Durations are exported as count, sum, last and max, not as histograms, to keep hot-path cost at four atomics. Only HTTP latency is a real histogram.
- `http_request_duration_seconds` skips the two websocket routes; they are counted in `websocket_clients`.
