# pm2go PM2 parity CLI commands

Commands that PM2 users expect. Code: `servers/pm2go/cli/ecosystem_cmd.go`, `misc_cmds.go`, `serve.go`; daemon side `daemon/signal*.go`, `daemon/extra_rpc.go`; RPC types in `common/rpc.go`; masking helper `common/envmask.go`. Tests: `cli/parity_unit_test.go`, `cli/parity_e2e_test.go`, `daemon/extra_rpc_test.go`.

All process commands take the same targets as `stop` and `restart`: numeric id, name, namespace or `all`. An unknown target fails with `process or namespace "x" not found`.

## ecosystem (alias init)

`pm2go ecosystem [--yaml] [--force]` writes `ecosystem.json` (or `ecosystem.yaml`) into the current directory with the common fields: `name`, `script`, `args`, `instances`, `namespace`, `env`, `env_production`, restart policy (`autorestart`, `max_restarts`, `min_uptime`, `restart_delay`, `max_memory_restart`), `watch`, `ignore_watch`, `cron_restart`, `wait_ready`, `listen`, `listen_timeout`. An existing file is never overwritten unless `--force` is given (the json and yaml names are separate files). JSON has no comments, so only the YAML sample is commented. Both samples load without warnings (`TestEcosystemSamplesLoad`). Start with `pm2go start ecosystem.json --env-profile production`.

## reset

`pm2go reset <target>` sets the restart and unstable restart counters shown by `ls` to 0 and prints the table. It changes the displayed counters only. The supervisor's count of consecutive unstable runs, which drives `max_restarts`, is not touched, so a process that is crash looping keeps its backoff.

## sendSignal

`pm2go sendSignal <SIGNAL> <target>` sends one signal to the process of every running target, not to its process group (`stop` and `restart` signal the group). Names are case insensitive with or without `SIG`: `HUP INT QUIT USR1 USR2 TERM KILL CONT STOP WINCH`. Numbers 1 to 31 are accepted, 0 and everything else are refused. Output, one line per process: `sent SIGUSR1 to web (id 0, pid 42)` or `skipped web (id 1): not running`. The command fails (exit 1) when no target is running: `web is not running` for a single process, `no process matching "x" is running` otherwise. On Windows only `KILL` does anything.

## env

`pm2go env <target> [--show-secrets]` prints the environment a child is started with, one `KEY=VALUE` per line sorted by key: the caller environment from `start`, then `PMGO_NAME`, `PMGO_ID`, `PMGO_INSTANCE_ID`, `PMGO_NAMESPACE`, `PMGO_SDK_SOCKET`, `PMGO_LISTEN`, then the config `env` (later entries win). With several processes each block starts with `# name (id N, instance M)`. Values of keys that contain `TOKEN`, `SECRET`, `PASSWORD` or `KEY` (any case) are printed as `********` unless `--show-secrets` is given; the daemon masks them, so a masked value never leaves the daemon. The daemon never logs values. Note: `daemon/extra_rpc.go` `childEnv` mirrors `Proc.buildCmd`; keep both in step.

## report

`pm2go report [--lines N]` prints a block to paste into a bug report: version, channel, commit, os/arch, kernel, Go version, home directory, daemon pid and uptime (or `not running`; the command never starts the daemon), linked hub URL and machine name (credentials and query removed, the key is never printed), process counts and a table, and the last N (default 30) lines of `pm2go.log`. Log lines are redacted: values after names containing token, secret, password, passwd or key, and bearer tokens, become `********`.

## serve

`pm2go serve <dir> [port] [--spa] [--name N] [--host ADDR]` starts a static file server as a managed app. The app is pm2go itself running the hidden subcommand `__serve --dir D --host H --port P [--spa]`, so it appears in `ls`, restarts after a crash and writes its logs like any process. Defaults: port 8080, name `static-server-<port>`, host `127.0.0.1` (use `--host 0.0.0.0` to expose it).

Rules of the server (`staticHandler`):

- Only GET and HEAD. Anything else is 405.
- Any `..` segment, a backslash or a NUL byte is 400. A percent-encoded `..` is decoded once by the HTTP layer and then rejected the same way; a double encoded one is just a file name that does not exist.
- Files are opened through `os.Root`, so a symbolic link inside the directory cannot lead outside of it.
- Dotfiles and dot directories are never served or listed (404), except `.well-known`.
- Directories are never listed: `dir/` serves `dir/index.html` or answers 404. `dir` without the slash redirects.
- `--spa`: a path that does not exist (or a directory without index) is answered with the root `index.html` and status 200. Dotfiles and traversal stay refused.

## trigger

`pm2go trigger <app> <action> [json args] [--instance N]` calls an action the app registered through the SDK (`pm2go-sdk-protocol.md`), the same path as the dashboard. Args must be a JSON object. The result is printed as indented JSON, or `ok` when the action returns nothing. Errors (`unknown action "x"`, the app's own error text, `the app is not connected to pm2go ...`, timeout) go to stderr with exit code 1.

## RPC

| Method | Params | Result |
|--------|--------|--------|
| `reset` | `TargetParams` | `[]ProcessInfo` |
| `signal` | `SignalParams{target, signal}` | `[]SignalResult` |
| `env` | `EnvParams{target, show_secrets}` | `[]EnvResult` |
| `report` | none | `ReportInfo{pid, uptime_ms}` |
| `trigger` | `TriggerParams{target, instance, action, args}` | the action result as JSON |

Dispatch is in `daemon/extra_rpc.go` (`handleExtra`, called at the end of `server.handle`).

## start: validate first, all or nothing

Code: `common/validate.go` (rules), `cli/start_batch.go` (`--dry-run`, `--strict`, batch call), `daemon/batch.go` (`start_batch` RPC, rollback, resurrect report). Tests: `common/validate_test.go`, `cli/start_batch_test.go`, `daemon/batch_test.go`.

`pm2go start FILE` loads every app of the ecosystem file and validates all of them before it asks the daemon for anything. Every problem is printed with file, app name and key (`eco.json: app "two": cron_restart: ...`) and the command exits 1; no app is started. `--only` filters after validation, so an invalid app outside the filter still blocks. A single command (`pm2go start app.js`) goes through the same rules.

- `--dry-run`: validate, print what would start (`name`, `script`, `instances`, `listen`) and exit 0, or print the problems and exit 1. Needs no daemon and starts nothing.
- `--strict`: warnings count as errors. Warnings are unknown keys and `depends_on` names that are not in the file (they may already run in the daemon).
- Rules: script present and resolvable (a file relative to `cwd`, or a command in `PATH`; a shell command line is left to the shell), name present and unique, `instances` 0 to 1024 (0 means 1, negative is an error), no negative timing or count values, `cron_restart` parses, `listen` is `host:port` or `unix:path` with a port from 0 to 65535, no two apps of the file share a port or a unix socket (a wildcard host conflicts with any host), `health_check` and `depends_on` are valid and acyclic, `cwd` exists, `interpreter` and `env_file` exist, every `deploy` block passes its checks, an `env_<profile>` block exists for `--env-profile`.
- Validators are two slices in `common/validate.go`: `Validators` (look at configs only, also run by the daemon) and `HostValidators` (look at files and `PATH`, CLI only because the CLI knows the user's directory and `PATH`). New features append with `RegisterValidator` or `RegisterHostValidator` from their own file.

The CLI sends an ecosystem file as one `start_batch` request. The daemon validates the whole batch again (same `Validators`, user to run as, dependency graph together with the apps it already runs), starts the apps in dependency order, and waits until the first process of each app has either spawned or failed to spawn. If an app fails to spawn, the apps this batch created are stopped and removed, apps that existed before get their previous config back (they are restarted with it), and the error says what was undone. Apps with `depends_on` are not awaited, because they spawn only after their dependencies. Apps that are not in the batch are not touched.

`pm2go resurrect` reads the dump entry by entry. A corrupt or invalid entry is reported as a warning with its position and name (`dump entry 2 (api): ...`) and skipped; the valid entries start. The daemon at boot (`--resurrect`) logs the same lines to its log.

## Why a process ended (exit signal)

A child that a signal ends (SIGKILL from the kernel out-of-memory killer, SIGSEGV, a `kill` from outside) has exit code `-1` in Go, which says nothing on its own. The daemon now also records the signal name (`ProcessInfo.exit_signal` and `Event.exit_signal` in the JSON, `ExitSignal` in `state.json`), and `pm2go describe` prints `last exit  killed by signal: killed`. The field is empty when the process exited by itself with a code. The name comes from `os.ProcessState.String()`, so it is the same on every platform. Code: `daemon/child.go` (`exitSignal`), `daemon/proc.go`, `cli/format.go`. Test: `daemon/exitsignal_test.go`.

Lesson (December 2026, a Go app that checks for updates at start and then died after 10 s): `errored` with `last exit code -1` and no error in the logs means a signal ended the app. Run the binary by hand and read `journalctl -k | grep -i "killed process"` to tell the OOM killer from the app killing itself.

## Ready timeout shows its reason (exit note)

An app with `wait_ready` (and usually `listen`) must report ready through the pm2go SDK; pm2go opens the `listen` port itself and hands it over as descriptor 3. An ordinary app does neither: it opens its own port ("address already in use") and never signals, so pm2go stops it after `listen_timeout` (default 8000 ms). The only trace was a line in the daemon log. `ProcessInfo.exit_note` now holds the reason ("did not signal ready within N ms ... remove wait_ready and listen"), shown by `pm2go describe` (`last exit note`) and on the dashboard process page (`Last exit note`). It is kept until a run becomes ready; it is not saved in `state.json`. Test: `daemon/exitsignal_test.go` (`TestReadyTimeoutLeavesAnExitNote`).

Lesson: for an ordinary web app leave `wait_ready` and `listen` out of the config.

The exit note is cleared at the next exit that is not a ready timeout, so it never describes an older run (`TestExitNoteClearsWhenAnotherExitFollows`).
