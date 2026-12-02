# pm2go developer guide

Read this instead of re-reading the whole code. It is the map: what each package owns, the types that cross package borders, how to add the common kinds of change, and the rules every change follows. Behaviour and design reasons are in `pm2go.md`, deployment in `pm2go-deploy.md`, what is done or open in `pm2go-status.md`, and who is working on what in `pm2go-work-log.md`.

## Graphs for agents

Before reading code, read `docs/knowledge-base/graph/GRAPH.md` (architecture, package imports, issue dependencies, HTTP routes to handlers) and query `graph/code-graph.json` (packages, files, types, functions, calls) or `graph/knowledge-graph.json` (components, concepts, flows, issues, docs and how they relate). **Do not regenerate or commit the generated graph files in feature PRs** (they would conflict between PRs); the coordinator regenerates them after merges with `go run docs/knowledge-base/graph/gen.go`. Add new concepts or components by editing `graph/knowledge-graph.curated.json` only when the coordinator asks.

## Process model

```
CLI ──unix socket JSON-RPC──> daemon (Manager, Procs) ──hooks──> agent ──WebSocket──> hub ──> browser
                                   │                                                   └──> Telegram
                                   └── child processes (own process group, stdout/stderr are the log files; the daemon tails them)
```

- One Go module (`github.com/rpsoftech/golang-servers`), one binary `servers/pm2go`, three roles chosen by subcommand: CLI, `daemon`, `hub`.
- Linux is the production target. `daemon/sampler_other.go` is a `ps` fallback only so code runs on a Mac during development.
- Go 1.26, standard library `net/http` (not Fiber) for the hub, `gorilla/websocket`, `modernc.org/sqlite` (pure Go, `CGO_ENABLED=0` works), `robfig/cron/v3`.

## Package map and what lives where

| Package | Files | Owns |
|---------|-------|------|
| `common` | `types.go` | `AppConfig` (the per-app config, also the ecosystem and dump format), `ProcessInfo`, `Event`, `LogLine`, status constants, default getters (`MaxRestartsOrDefault`, ...) |
| | `rpc.go` | CLI-to-daemon method names and params (`Method*`, `StartParams`, `TargetParams`, `ScaleParams`) |
| | `proto.go` | agent-to-hub protocol (`Msg*` names, `Envelope`, `Hello`, `Snapshot`, `Command`, `CommandResult`), `SystemSample`, `LinkConfig` and `link.json` helpers |
| | `ecosystem.go` | ecosystem file loader (`LoadEcosystem`), `DefaultName` |
| | `paths.go` | `Home()` (`$PMGO_HOME` or `~/.pm2go`), file path helpers, `SafeName` |
| `daemon` | `proc.go` | `Proc`: one supervised process, the `loop` goroutine, restart policy, soft restarts (`requestRestart`), `Stop`, log writers, `info()` |
| | `child.go` | `child`: one OS process of a `Proc` (`spawn` with inherited fds and readiness pipe, `supervise`, overlapping `reload`) |
| | `listener.go` | shared listening sockets, one per app name (`Manager.lns`) |
| | `manager.go` | `Manager`: process table, `Start` (idempotent by name), `Stop`, `Restart`, `Reload`, `Scale`, `Delete`, `Save`, `Resurrect`, `Flush`, `RunMonitor` (sampling and memory limit), `SetHooks` |
| | `server.go` | unix socket server, `Run(Options)`, RPC `handle` switch |
| | `logfile.go` | `logTail` (follows a log file by offset, per-line callback, copy-truncate rotation with gzip, `Truncate`) |
| | `state.go`, `adopt.go` | `$PMGO_HOME/state.json` (atomic writes) and `Manager.Adopt`; `procinfo_*.go`, `exitwatch*.go` read `/proc` start time and cmdline and watch an adopted pid (pidfd on Linux); see `pm2go-daemon-restart.md` |
| | `watch.go` | polling file watcher used by `watch` |
| | `sampler_linux.go` | `/proc` sampling: `Sampler.SampleProcs`, `SampleSystem` |
| | `sys_unix.go`, `shell.go` | process group attrs, signal helpers, `detachAttr` |
| `agent` | `agent.go` | `Agent`: reads `link.json`, dials the hub, sends snapshots (2 s), events, log batches (500 ms), executes hub commands (`exec`) |
| `sdk/runtime` | `runtime.go` | stdlib-only helper for apps: inherited listener, `Ready()` |
| `cli` | `commands.go` | subcommand dispatch (`Main`), flag parsing (`parseInterspersed`), `cmdStart` (flags in `startOpts`, config built by `buildStartConfig`) and friends |
| | `client.go` | `call()` RPC client, daemon auto-spawn, injectable `dial` and `spawn` |
| | `startup.go` | systemd unit rendering, `Version` variable (set with `-ldflags -X`) |
| | `format.go`, `logs.go` | table output, `logs` tail |
| `hub` | `server.go` | `Run`: wires store, registry, engine, notifier, HTTP server, background tickers |
| | `config.go` | `config.json` (initial admin password, agent key, retention), `Home()` (`$PMGO_HUB_HOME`) |
| | `store.go` | `OpenStore` (runs migrations), settings key/value, `Prune` |
| | `migrations.go` | `migrations` list (versioned SQL or Go-func steps), `migrate`, `schema_migrations` table |
| | `registry.go` | connected agents, latest `ServerState`, log rings, crash tracking, live-log subscribers, `Command` (send command, wait result) |
| | `logstore.go`, `logmigrations.go`, `api_logs.go`, `registry_logs.go` | persistent log search in a separate `logs.db` (FTS5), batching writer with drop counters, retention, ring preload at start; see `pm2go-log-search.md` |
| | `alerts.go` | `Rule`, `Engine` (state machine, escalation, reminders), rule CRUD, history |
| | `channels.go`, `telegram.go`, `notify.go`, `silences.go`, `api_channels.go` | `Channel`, `Destination`, Telegram/Slack/webhook/email senders, `Dispatcher` (queue, rate limit, retry, results), silences and their routes (see `pm2go-alert-channels.md`) |
| | `issues.go` | error-line classification and fingerprinting |
| | `api.go`, `auth.go` | routes (each with a minimum role, `API.Handler`), handlers, login backoff, `requireRole`, agent key, `trustProxy` |
| | `users.go`, `sessions.go`, `audit.go`, `api_accounts.go` | users and argon2id hashing, server-side sessions and API tokens, audit log, account/user/token/audit handlers (see `pm2go-accounts.md`) |
| | `ui/` | `index.html`, `style.css` and plain scripts (`core.js`, `charts.js`, `login.js`, `proc-table.js`, `page-*.js`, `app.js` boot), embedded with `go:embed ui` |
| `deploy` | Dockerfile, compose, Caddy files | see `pm2go-deploy.md` |

## Key flows

- **Start**: CLI `cmdStart` builds `AppConfig` (or loads ecosystem) -> RPC `start` -> `Manager.Start` creates or updates `Proc`s by name -> `Proc.Start` spawns `loop`.
- **Supervise**: `loop` starts the child with stdout/stderr bound to the two log files (tailed by `logTail`), waits on exit, a stop request, or a soft restart request (`watch`, `cron`, `max_memory`). Exit handling decides restart, `errored` or `stopped`, and emits `common.Event`s through the manager hook.
- **Telemetry**: `Manager.RunMonitor` samples every 2 s and caches usage in each `Proc`. The agent builds a `Snapshot` from `Manager.List()` plus `Manager.System()`.
- **Hub ingest**: `API.agentWS` reads envelopes and calls `Registry.OnSnapshot / OnEvent / OnLogs`. Snapshots are persisted every 10 s. Events go to `events`. Log lines go to a per-process ring, the issue grouper and live subscribers.
- **Alerts**: `Engine.Evaluate` runs every 2 s over `Registry.States()`, builds observations per rule, drives each (rule, server, process) state machine (pending, firing, resolved), applies level suppression, then calls `Notifier.Notify`.
- **Remote command**: browser POST `/api/servers/{name}/command` -> `Registry.Command` -> agent `exec` -> `Manager.*` -> `CommandResult` back.

## How to add common things

| Change | Steps |
|--------|-------|
| New CLI command | add a `case` in `cli.Main`, write `cmdX` in `cli/commands.go` (or a new file), update the `usage` text |
| New daemon RPC | constant in `common/rpc.go`, params struct there, case in `daemon/server.go` `handle`, a `Manager` method |
| New `AppConfig` field | add to `common/types.go` with a json tag and a default getter, use it in `daemon`, add a `start` flag in `cmdStart`, document in `pm2go.md`; keep old dump files loading (new fields must default sensibly) |
| New agent -> hub message | `Msg*` const and payload struct in `common/proto.go`, producer in `agent/agent.go` (`a.send(...)`), switch case in `hub/api.go` `agentWS`, handler in `hub/registry.go` |
| New hub -> agent command | action string handled in `agent.exec`, add to `allowedActions` in `hub/api.go` |
| New hub table or schema change | add a migration: append `{version: N+1, name: "...", sql: ...}` (and/or `fn: func(tx *sql.Tx) error` for data fixes) to `migrations` in `hub/migrations.go`. Never edit a released migration. Each runs in one transaction with its `schema_migrations` row; a failure aborts startup. A database newer than the binary is refused. Test it in `hub/store_test.go` |
| New alert rule type | const + `Validate` + `observe` in `hub/alerts.go`, `RULE_TYPES` and `describeRule` in `ui/page-alerts.js`, a test in `hub/hub_test.go` using the fake clock |
| New notification channel | implement `Channel` (`ID`, `Kind`, `Send`) in a new file (see `hub/channels.go`, `hub/telegram.go`), add its kind to `Destination` (fields, `Validate`, `view`, `build`) and to `CHANNEL_KINDS` in `ui/page-channels.js`; the dispatcher in `hub/notify.go` already queues, rate limits, retries and records results. Details: `pm2go-alert-channels.md` |
| New API route | register in `API.Handler` with `viewer(...)`, `operator(...)` or `admin(...)` (pick the lowest role that is safe), add it to `routeMatrix` in `hub/accounts_test.go` (a test fails when a route is missing), handler in `hub/api.go` (or a new file in package `hub`), then describe it in `hub/openapi.yaml` (path, `x-pm2go-role`, parameters, bodies; `TestOpenAPIMatchesRoutes` fails when spec and code differ) and regenerate the Postman collection with `go run ./servers/pm2go/hub/tools/postmangen`. Details: `pm2go-api.md` |
| New dashboard page create `ui/page-<name>.js` with an `async function page<Name>(args)` that calls `shell(href)`, then end the file with `registerPage('<name>/:arg', page<Name>)` (and `registerNav(href, label)` for a nav entry); add one `<script src="page-<name>.js">` line to `ui/index.html` before `app.js`. Scripts are classic (no modules, no build) and share one global scope, so keep helpers in `core.js`; `index.html` order sets nav order. `TestUIServesIndexAndEveryScript` fails if a script is unreferenced |

## Rules every change follows

- **No AI tooling mentions** anywhere (commits, PRs, issues, code comments, branch names). Commits are authored by the repository owner only, no co-author trailers. Branch names are plain: `feat/<topic>`, `fix/<topic>`.
- Conventional commit titles: `feat(pm2go): ...`, `fix(pm2go): ...`, `docs(pm2go): ...`.
- UI: build DOM with the `h()` helper and `textContent`. Never use `innerHTML` with data from logs, process names or API fields. The CSP forbids inline scripts.
- Secrets never leave the hub through the API (channel tokens, URLs and passwords are shown only as `*_set` flags). Keep it that way for any new secret.
- Every hub or daemon behaviour change gets a test. Alert logic is tested with the fake clock in `hub/hub_test.go` (`setup`, `setSnapshot`, `advance`).
- Docs, without creating merge conflicts for other open PRs: put new behaviour documentation in a **new** file `docs/knowledge-base/pm2go-<topic>.md`; correct existing text in `pm2go.md` in place but never append rows or list items to shared files; record your status, decisions and notes only in your own file `docs/knowledge-base/pm2go-work/<NNN>-<slug>.md`; do not edit `pm2go-work-log.md` or `pm2go-status.md` (write the boxes to tick in your issue file, the coordinator ticks them). Details: `pm2go-work/README.md`.
- Keep the Linux production build green.

## Commands you will need

```bash
gofmt -l servers/pm2go                                   # must print nothing
go vet ./servers/pm2go/...
go test -race -count=1 ./servers/pm2go/...               # ~20 s
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /dev/null ./servers/pm2go
```

Manual end-to-end run on a laptop (use a short `PMGO_HOME`, unix socket paths are limited to about 104 bytes on macOS):

```bash
go build -o /tmp/pm2go ./servers/pm2go
export PMGO_HUB_HOME=$(mktemp -d /tmp/hub.XXXX) PMGO_HOME=$(mktemp -d /tmp/pg.XXXX)
/tmp/pm2go hub --listen 127.0.0.1:18080 &            # prints the initial admin password (user admin) and agent key
/tmp/pm2go start ./some-script.sh --name demo
/tmp/pm2go link --hub http://127.0.0.1:18080 --key <agent key> --name dev-box
# open http://127.0.0.1:18080, sign in as admin and set a new password
/tmp/pm2go kill; kill %1                              # cleanup, check "pgrep -fl pm2go" is empty
```

## Hot spots (files many changes touch)

Merge conflicts happen here, so keep edits small and in separate functions or new files where you can:

- `hub/ui/index.html` (one `<script>` line per page), `hub/api.go` (all routes), `hub/migrations.go` (append-only list), `common/types.go`, `common/proto.go`, `agent/agent.go`, `cli/commands.go`.
- Prefer adding a new file (`hub/xyz.go`, `ui/xyz.js` plus a `<script>` tag) and a one-line registration over editing the big files in many places.
- Rebase on the integration branch before opening your PR and re-run the whole test suite.

## Known gaps in the base code (fix when your issue touches them)

- `cli` tests (`cli/*_test.go`) swap the package variables `dial` and `spawn` (`client.go`) for a fake daemon; `TestEndToEnd` runs a real daemon in-process. Use `shortHome(t)` for a short `PMGO_HOME`, `capture(t, f)` for stdout. Start flags live in `startOpts` (`buildStartConfig`, `resolveStartTargets`).
- The hub UI has no automated tests (checked by hand in a browser).
- `Registry.OnLogs` holds the registry lock while fanning out to subscribers (non-blocking sends, but still a lock on the hot path).
