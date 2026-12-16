# pm2go knowledge base

Internal process manager modelled on PM2, plus a web dashboard modelled on PM2 Plus. Go, Linux in production (Windows hosts are monitored and run the daemon and agent as a service, see `pm2go-windows.md`), internal use only (no billing, no tiers, single tenant). Feature research is in `pm2-go-feature-analysis.md`, deployment (Docker, Caddy, systemd) in `pm2go-deploy.md`, and the done/pending checklist in `pm2go-status.md`.

One binary, `servers/pm2go`, runs in three roles:

- **CLI**: `pm2go start|stop|restart|reload|delete|reset|scale|ls|describe|logs|flush|save|resurrect|link|unlink|startup|kill|version|update|ecosystem|init|sendSignal|env|trigger|serve|report` (the last seven are PM2 parity commands, see `pm2go-cli.md`).
- **Daemon** (`pm2go daemon`, auto-spawned by the CLI, or run by systemd with `--resurrect`): supervises processes and hosts the agent.
- **Hub** (`pm2go hub`): web dashboard, API, alert engine, Telegram notifier. One hub serves many hosts.

```
 host A: pm2go daemon + agent ──ws──┐
 host B: pm2go daemon + agent ──ws──┼──> hub (SQLite) ──> browser dashboard
 host C: pm2go daemon + agent ──ws──┘          └──> Telegram Bot API
```

Agents dial out to the hub (no inbound port on hosts). The hub never connects to hosts. While the hub is unreachable the agent keeps the newest 500 process events and replays them, with their original timestamps, right after the next hello, so a crash during a short network gap still alerts.

## Code map (`servers/pm2go`)

| Path | Role |
|------|------|
| `main.go`, `cli/` | commands, daemon spawn, systemd unit generation (`startup.go`), log tail |
| `common/` | `AppConfig`, `ProcessInfo`, `Event`, `LogLine`, RPC + agent protocol types, ecosystem loader, paths |
| `daemon/proc.go` | one supervised process: restart policy, soft restarts, graceful stop |
| `daemon/manager.go` | process table, instances, scale, rolling reload, monitor loop, save/resurrect |
| `daemon/logfile.go` | size-rotating log file with per-line hook |
| `daemon/watch.go` | polling file watcher for `watch` |
| `daemon/sampler_linux.go` | CPU/RSS per process group and host metrics from `/proc` |
| `daemon/sampler_windows.go`, `winapi_windows.go`, `sampler_win.go` | the same numbers on Windows from Win32 calls; `monitoronly.go` tracks apps pm2go did not start (#225) |
| `daemon/sampler_other.go` | `ps`-based fallback so the code runs on a dev laptop; not for production |
| `daemon/server.go` | unix socket RPC (`~/.pm2go/rpc.sock`, mode 0600) |
| `agent/` | outbound WebSocket to the hub: snapshots, events, log batches, command execution |
| `hub/store.go`, `hub/migrations.go` | SQLite store; versioned schema migrations tracked in `schema_migrations` (metrics, events, issues, alert rules and history, settings) |
| `hub/registry.go` | connected agents, latest snapshots, per-process log rings, crash tracking, live log fan-out |
| `hub/alerts.go` | rule model, evaluation state machine, escalation, reminders |
| `hub/alert_ack.go`, `hub/flap.go`, `hub/alert_msg.go`, `hub/api_ack.go` | acknowledge, flapping detection, runbook links (`pm2go-alert-ack.md`) |
| `hub/alerts_logpattern.go` | alert rules that match log text (`pm2go-log-pattern-alerts.md`) |
| `hub/channels.go`, `hub/telegram.go`, `hub/notify.go`, `hub/silences.go` | alert channels (Telegram, Slack, webhook, email), dispatcher with queue, rate limit and retry, silences; see `pm2go-alert-channels.md` |
| `hub/issues.go` | error-line fingerprinting and grouping |
| `hub/api.go`, `hub/auth.go` | HTTP API, session cookie auth, agent key check |
| `hub/ui/` | static dashboard (vanilla JS, no build step), embedded in the binary |

## Supervisor behaviour

- **Restart policy** matches PM2: a run shorter than `min_uptime` (default 1000 ms) is unstable. `max_restarts` (default 16) counts consecutive unstable runs, then status is `errored`. Stable runs reset the count. `exp_backoff_restart_delay` doubles per consecutive unstable run, capped at 15 s; otherwise `restart_delay`. `stop_exit_codes` end supervision.
- **Stop**: SIGTERM to the process group, SIGKILL after `kill_timeout` (default 1600 ms). Each child has its own process group. With `stop_command` the command runs first and the signal is only the fallback: [pm2go-stop-command.md](pm2go-stop-command.md).
- **Resource limits** (`memory_limit`, `cpu_limit`, `pids_limit`) put an app into a cgroup v2 leaf on Linux, see `pm2go-cgroups.md`. A start with limits fails when cgroup v2 is unusable.
- **Soft restarts** (`watch`, `cron_restart`, `max_memory_restart`, and a failing `health_check` with `action: restart`, see `pm2go-health.md`) kill and restart at once, count in `restarts`, never count as unstable, and are reported with their own reason.
- **Instances**: `instances: N` runs N processes under one name (`PMGO_INSTANCE_ID` 0..N-1). `scale` changes the count live. `reload` restarts one instance at a time and waits for each to stay up for `min_uptime` (or to signal ready with `wait_ready`). To share one port between instances see **Shared socket and `wait_ready`**.
- **Logs**: children write straight to their log files (`O_APPEND`, no pipe). The daemon follows the files (200 ms polling, by offset) and sends every new line to the agent hook, and rotates by copy-truncate (default 10 MB, keep 5 gzip files, `log_max_size` -1 turns rotation off; lines written during the copy can be lost). Instances that share one file (`merge_logs`, or one `out_file` for several instances) share one tailer, so each line is reported once, attributed to the app with instance -1. **Consequence**: children do not depend on the daemon; see `pm2go-daemon-restart.md` for adoption, the state file and the systemd unit (`KillMode=process`).
- **Metrics**: every 2 s the monitor reads `/proc` and sums CPU and RSS over each child's process group, plus host CPU, memory, load, disk (`/`), network (non-loopback) and uptime.
- **Start with an existing name** updates its config and restarts, so re-applying an ecosystem file is idempotent. Ecosystem files are JSON or YAML (`.json`, `.yaml`, `.yml`; an unknown extension is tried as JSON, then YAML) with one schema: `{"apps":[...]}`, `env_<profile>`, `--env-profile`, `--only`. YAML is parsed into generic data and re-marshalled to JSON, so both formats share one decoder (`common/ecosystem_yaml.go`); scalar `env` values such as `PORT: 3000` become strings. Unknown keys (for example `max_restart`) print `warning:` lines from the CLI and fail the start only with `--strict`; invalid YAML errors name the file and line. Before anything starts, every app of the file is validated and every problem is listed, see `pm2go-cli.md` (start validation).
- **`ignore_watch` patterns** (`daemon/glob.go`) are relative to `cwd`: `*` matches within one path segment, `**` matches across directories, a leading `/` anchors to `cwd`, a trailing `/` matches directories only, a pattern with an inner `/` (`a/b/c`) is anchored to `cwd`, and a bare name (`*.swp`, `cache`) matches at any depth. A match on a directory ignores everything below it. `.git`, `node_modules` and `.pm2go` are always ignored.
- **Environment**: the caller's environment is sent with each start request and never saved in the dump file. Children also get `PMGO_NAME`, `PMGO_ID`, `PMGO_INSTANCE_ID`, `PMGO_NAMESPACE`.

## Process options (`uid`/`gid`, `env_file`, `merge_logs`, `time`)

- **Config**: `uid`, `gid` (name or number), `env_file` (path or list), `merge_logs`, `time`, `log_date_format`. CLI: `--uid`, `--gid`, `--env-file` (repeatable), `--merge-logs`, `--time`, `--log-date-format`; `logs --timestamps`. Without them nothing changes. Details and reasons: `pm2go-process-options.md`.
- **Environment order**, later wins: daemon environment, `env_file`, `env`, user defaults (`HOME`, `USER`, `LOGNAME`), `PMGO_*`.
- **Timestamps** are display only (dashboard stream, `pm2go logs`); the log files are never changed.

## Shared socket and `wait_ready`

Cluster-style port sharing without Node. Linux and macOS (unix platforms) only.

- **Config**: `listen` (`":8080"`, `"127.0.0.1:9000"` or `"unix:/run/app.sock"`), `listen_network` (`tcp` default, `tcp4`, `tcp6`, `unix`), `wait_ready` (bool), `listen_timeout` (ms, default 8000). CLI: `--listen`, `--wait-ready`, `--listen-timeout`. Without them nothing changes.
- **Socket**: the daemon opens the listener once per app name (a bind error fails `start`) and passes it to every instance as inherited fd 3 (systemd socket activation convention): `LISTEN_FDS=1`, `LISTEN_FDNAMES=<name>`, plus `PMGO_LISTEN=<addr>`. `LISTEN_PID` is not set (the pid is unknown before the fork); `sdk/runtime` ignores it when absent. The daemon closes the socket on `delete` and when `scale` removes the last instance; a stopped app keeps it, so connections queue until the next start. Changing `listen` and re-running `start` swaps the socket; running children keep the old one until they restart.
- **Readiness**: with `wait_ready` the child gets a pipe write end as fd `PMGO_READY_FD` (3 without `listen`, 4 with it) and must write `ready\n` once. The status is `launching` until then. After `listen_timeout` the child is stopped (SIGTERM, then SIGKILL after `kill_timeout`), the run counts as unstable (also when it exits before signalling ready, however long it ran) and the normal restart policy applies. Event reason `ready_timeout`.
- **Reload**: with `listen` the new instance starts next to the old one, `reload` waits for ready (or `min_uptime` without `wait_ready`), then sends SIGTERM to the old one and waits up to `kill_timeout` before the next instance. If the new instance does not become ready, the old one keeps running and `reload` returns an error. Without `listen` the order stays stop, start, wait (for ready when `wait_ready`).
- **Apps must drain**: on SIGTERM stop accepting, finish in-flight requests, exit. Because the daemon holds the socket, queued connections wait for the next instance instead of being refused. A connection accepted at the instant of the signal can still be lost if the server exits before it registers it, so close the listener, wait a short moment and then call `Shutdown` (see the example).
- **Helper** `github.com/rpsoftech/golang-servers/servers/pm2go/sdk/runtime` (standard library only): `Listener()` (inherited listener, else `:$PORT` or `:8080`), `ListenerOn(network, addr)`, `Inherited()`, `Ready()`. Outside pm2go they fall back to a normal listener and `Ready` does nothing.

```go
ln, err := runtime.ListenerOn("tcp", ":8080") // shared socket under pm2go
if err != nil { log.Fatal(err) }
srv := &http.Server{Handler: mux}
go srv.Serve(ln)
runtime.Ready() // after init: reload and start wait for this
sig := make(chan os.Signal, 1)
signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
<-sig
ln.Close()                          // stop accepting
time.Sleep(200 * time.Millisecond)  // let a just-accepted connection register
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()
srv.Shutdown(ctx)                   // drain in-flight requests
```

Start it with `pm2go start ./app --name web --instances 3 --listen :8080 --wait-ready`.

## Hub

- **Run**: `pm2go hub --listen :8080`. First run creates `~/.pm2go-hub/config.json` (override with `PMGO_HUB_HOME`) with a random initial admin password, and prints it once with a first per-host agent key (`agent key:`). `pm2go hub --show-keys` prints the admin password again (agent keys are hashed and cannot be shown again). The first start creates the user `admin` from that password; `pm2go hub --reset-admin` sets a new one if it is lost. `pm2go startup hub` installs a systemd unit.
- **Connect a host**: `pm2go link --hub http://hub:8080 --key-file <file with the agent key> --name <machine>` (`--key-stdin` reads the key from standard input; `--key KEY` still works but prints a warning because `ps` shows it). The dashboard (Agent keys, Settings) creates a key per host and shows this command. Details: `pm2go-agent-keys.md`. Logs, request ids, `pm2go hub --check-config`, heartbeat and `pm2go hub test-alert`: `pm2go-ops-logging.md`. `pm2go unlink` disconnects. Use TLS for anything beyond a trusted network: a reverse proxy, or the hub's own `--tls-cert/--tls-key` or `--acme-domain` (see `pm2go-deploy.md`). Agents accept `https://`; `--hub-ca FILE` trusts a private CA.
- **Auth**: local user accounts with roles (viewer, operator, admin); login sets a random 7-day server-side session cookie (`SameSite=Strict`, `HttpOnly`); failed logins back off per IP and per IP+username. API scripts send `Authorization: Bearer pm2go_...` with a per-user API token. Agents authenticate with a per-host agent key. Browser WebSockets check the Origin. Every sign-in, command and settings, rule, user and token change is written to an audit log. Details, the route-to-role table and the password policy: `pm2go-accounts.md`.
- **Dashboard pages**: Servers overview with firing alerts, server detail (CPU, memory, load, disk, network charts, process table with restart / reload / stop / delete, recent events), process detail (per-process charts, config, live logs, scale, flush), Issues, Logs, Alerts (active with acknowledge, flapping, silences, rules editor, history), Channels (Telegram, Slack, webhook, email), Agent keys, Settings (link command, hub name and heartbeat, backups), Updates (versions, update chips, staged rollout), Users and Audit (admins), Account (password, API tokens). Controls a role cannot use are hidden; the server enforces roles regardless.
- **Schema**: the hub database is versioned. On start the hub applies pending migrations in order, each in one transaction. A database from before versioning is adopted as version 1. A database with a newer version than the binary knows is refused with an error (no downgrade).
- **Data**: metrics stored every 10 s per host and per process in SQLite, bucketed down to about 240 points per chart. Events, alert history and metrics are pruned after `retention_days` (default 7). The live viewer and `log_errors` rules read an in-memory ring of 5000 lines per process; every line is also stored in `logs.db` for search and survives hub restarts (see `pm2go-log-search.md`).
- **Issues**: any log line matching `error|fatal|panic|exception|traceback|uncaught|unhandled|segfault` is fingerprinted (timestamps, numbers, hex ids and quoted values removed) and grouped with a count, first and last seen, and a status (open, resolved, ignored). A resolved issue reopens when it recurs.
- **Remote commands** allowed from the dashboard: restart, reload, stop, delete, flush, scale, start, save. Operators and admins may run them (delete: admin only) and each is audited with the user and IP. Update commands (check, apply, rollback, policy, rollouts) go through their own routes with their own roles and are described in `pm2go-ota.md`.

## Alerts, channels and silences

- A **rule** has a level (`info`, `warning`, `critical`), a type, a scope (server and process, empty = all) and type-specific limits. Types: `system_cpu`, `system_memory`, `system_disk`, `system_load`, `proc_cpu`, `proc_memory`, `proc_status` (a process is `errored`), `proc_unhealthy` (a `health_check` fails, see `pm2go-health.md`), `restart_loop` (N crashes or `wait_ready` timeouts in a window), `log_errors` (N matching lines in a window, optional regex and stream), `server_offline`, `agent_outdated` (host runs an older pm2go than the newest release for N days) and `update_failed` (an update failed or was rolled back).
- **Sustained resource alerts**: a metric rule only fires after the condition holds continuously for `duration_s`. A brief spike resets the timer. With `repeat_s` the alert reminds you every N seconds while still firing ("still firing after 1h 5m").
- **Multiple levels**: create several rules of one type with rising thresholds, for example CPU > 80% for 5 min (warning) and CPU > 95% for 2 min (critical). While the higher level fires for the same target, the lower one stays quiet; if the higher clears first, the lower one then notifies.
- **Resolve**: the condition must be false for 10 s before the alert resolves. With `notify_resolved` and only if a firing message was sent, a "RESOLVED" message follows.
- **Defaults** are seeded on first run: process errored, restart loop (3 and 10 per 5 min), process CPU (80% / 95%), host memory (85% / 95%), host CPU, disk (85% / 95%), server offline (60 s), error burst (10 lines/min) and flood (100 lines/min). Edit or delete them in the dashboard.
- **Channels, silences, quiet hours**: alerts go to channels (Telegram, Slack incoming webhook, signed generic webhook, SMTP email) created under Channels, each with a minimum level and optional quiet hours; a rule can name channels. Maintenance silences pause notifications while alerts are still tracked. Secrets are write-only. Details: `pm2go-alert-channels.md`.
- **Acknowledge, runbook links, flapping**: an operator acknowledges a firing alert (reminders stop, it still resolves), rules carry a `description` and an `https://` `runbook_url` appended to messages, and a rule that fires and resolves more than 4 times in 30 minutes is held as flapping (one message, critical rules remind hourly). Details: `pm2go-alert-ack.md`.

## Testing

`go test -race ./servers/pm2go/...`. Daemon tests use `sh`. Hub tests run the alert engine on a fake clock against a fake Telegram server and drive the HTTP API with a real WebSocket agent. Manual end-to-end check: start `pm2go hub`, `pm2go link` a daemon, start a noisy script and a crashing script, and watch the dashboard. Set `PMGO_HOME` to a short path (unix socket limit).

## Not built yet

The full checklist is in `pm2go-status.md`. Summary:

- ssh `deploy`.
- Transaction tracing, CPU and heap profiling from the dashboard, deployment tracking (git revision per process), custom app metrics and actions SDK.
- Multi-user accounts, SSO, other alert channels (email, Slack, webhook).
- (done, #99) Daemon restart without stopping children: see `pm2go-daemon-restart.md`.
