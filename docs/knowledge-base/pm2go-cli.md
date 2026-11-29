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
