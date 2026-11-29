# pm2go: process options (run as another user, env files, merged logs, log timestamps)

Status: implemented (issue #129).

## Decisions

### merge_logs: one tailer per file, lines attributed to the app

Since #99 each `Proc` owns two `logTail`s that follow the files its child writes. With `merge_logs` all instances share `<name>-out.log` and `<name>-error.log`, so three tailers on one file would report every line three times. The same duplicate already exists today when `out_file` or `error_file` is set with `instances > 1`.

Chosen: **one tailer per file path, shared by reference count** (a table in the `Manager`, keyed by the cleaned path).

- The first `Proc` that needs a path creates the tailer, the others take a reference, the last one to release closes it. Rotation therefore also happens once per file, not once per instance.
- A line in a shared file cannot be attributed to an instance (the children write straight to the file, there is no pipe, that is the point of #99). Lines of a shared file are reported with `Instance = -1` and the `ID` of the lowest live instance that holds the file. The hub and dashboard already key logs by name, so nothing else changes.
- Rejected: keeping per-instance files and merging only at read time. It needs an ordering rule across files (there is no timestamp in the files), and it does not give the "one file to `tail -f`" that people ask `merge_logs` for.
- Rejected: one tailer per instance with de-duplication by content. Two instances can legitimately print the same line.
- The shared tailer's attribution flag is fixed when it is created (`merge_logs`, or an explicit `out_file` with several instances), so the attribution does not flip when instances are scaled.
- Default stays per instance (`<name>-<n>-out.log`). Writes from several processes to one `O_APPEND` file are atomic per `write` call on Linux for regular files, so a line written in one call is never split; a very long line written in several calls can interleave with another instance. This is the same trade-off PM2 has.

### Log timestamps: display only, no forwarder process

Children write to the files directly, so a prefix cannot be added at write time without putting a pipe (a forwarder) between the child and the file. Options:

1. A tiny forwarder per app (child -> pipe -> forwarder -> file). It must survive daemon restarts and be adopted too, it adds a process and a pipe that can fill or break, a forwarder crash loses the child's output or kills it with SIGPIPE, and it undoes the #99 guarantee that the file is written by the app itself.
2. Stamp only when lines are displayed: the daemon's log stream (dashboard, hub, `LogLine.TS`) and `pm2go logs --timestamps`.

Chosen: **option 2**. It is simple and cannot lose or reorder output. Consequences, stated plainly:

- The files stay byte-identical whether `time` is on or off (the acceptance criterion): pm2go never writes into them.
- The stamp is the time the line was **read**, not the time the app wrote it. The tailer polls every 200 ms, so the difference is small, but after a daemon restart lines written while the daemon was down are not replayed to the dashboard (see `pm2go-daemon-restart.md`), and lines shown by `pm2go logs` from the file history have no time at all.
- Apps that need exact times in the files must log them themselves.

`time: true` selects the default format `2006-01-02 15:04:05`; `log_date_format` sets another Go layout and implies `time`. In `pm2go logs` the stamp is shown for live lines (with `--follow`, the default) when the app has `time` on or `--timestamps` is given; history lines get a blank placeholder of the same width, because their time is unknown. The dashboard always shows the read time of each live line, so it needs no change.

### Run as another user

- `uid` and `gid` take a name or a number (JSON/YAML string or number). Unset means the daemon's own user (old behaviour). Only `gid` set keeps the daemon's user and changes the group.
- Linux only, in `daemon/cred_linux.go` (`syscall.Credential`, supplementary groups of the user via `os/user`). Other platforms build `daemon/cred_other.go`, which returns "running as another user is not supported on <GOOS>". `GOOS=windows` and `GOOS=darwin` still compile and vet.
- Checked when the app is started (`Manager.Start`, so also `ecosystem` files and `--resurrect`): not root (`euid != 0`), unknown user or group and unsupported platform are errors returned to the caller. Never silently ignored.
- `os/user` with `CGO_ENABLED=0` reads `/etc/passwd` and `/etc/group` directly; nss-only users (LDAP, sssd) are not visible then. Documented limit; numeric `uid` always works.
- The child also gets `HOME`, `USER` and `LOGNAME` of that user unless `env`, `env_file` set them.
- Files the daemon creates for the child (log files) are chowned to the user so the user can read and truncate them. The descriptors are opened by the daemon and handed to the child, so writing never depends on the ownership.
- Credentials survive daemon restarts and adoption: an adopted child already runs as the user; when it is respawned, the credential is resolved again from `uid`/`gid` that are part of `AppConfig` in `state.json`.
- The running user is reported in `ProcessInfo.User` (shown on the dashboard).

### env_file

- `env_file` is a path or a list of paths (relative paths are relative to `cwd`). Files are read on **every spawn**, so a restart picks up edits.
- Precedence, later wins: daemon environment (CLI environment of the `start` call) < `env_file` (in list order) < `env` of the config < `HOME`/`USER`/`LOGNAME` defaults (only when the key is not set by the previous layers) < `PMGO_*` and the socket variables. This also changes today's order, where `env` could override `PMGO_*`; the `PMGO_*` values are now final.
- Syntax: `KEY=value`, optional `export ` prefix, `#` comments (whole line, or after whitespace for unquoted values), single quotes (literal), double quotes (`\n \r \t \" \\ \$` escapes), empty values, blank lines. No variable expansion, no multi-line values. An invalid line is an error with file and line number.
- A missing or unreadable file is a start error: the process status shows it (`ProcessInfo.Error`, cleared by the next successful start) and the restart policy applies. A world-writable file is loaded with a warning on stderr.
- Secrets in the file are not stored in the dump or `state.json`: only the path is.

## Where it lives

| Part | Code |
|------|------|
| Fields, `IDRef`, `LogStamp`, `ProcessInfo.User` and `.Error` | `common/types.go` (`env_file` is not an `env_<profile>` block, so a profile cannot be named `file`) |
| `.env` parser, file loading | `daemon/envfile.go` |
| uid/gid resolution, fake-able lookups, chown | `daemon/cred.go`; apply: `cred_linux.go`, refusal: `cred_other.go` |
| Shared tailers | `daemon/logshare.go` (`Manager.tails`) |
| Environment, credentials in `buildCmd`, `Error` in status | `daemon/proc.go` |
| Start flags, `logs --timestamps` | `cli/commands.go`, `cli/logs.go` |
| Dashboard rows "Run as" and "Last start error" | `hub/ui/page-process.js` |

## Tests

`daemon/envfile_test.go` (parser table, loading, warnings), `daemon/procopts_test.go` (fake credential layer, errors for non-root and unknown users, env precedence, restart picks up edits, missing file in status, merge_logs with 3 instances, shared `out_file`, files unchanged with `time` on, credential in adopted config, one real uid/gid test that skips unless Linux and root), `common/procopts_test.go` (JSON and YAML ecosystem keys, old configs and dumps), `cli/unit_test.go` (flags, stamps).

## Known limits

- A numeric `uid` with no user database entry runs with that uid and gid, but `HOME`, `USER` and `LOGNAME` stay those of the daemon.
- `merge_logs` lines cannot name their instance; concurrent long lines written in several `write` calls can interleave.
- Stamps are read times, not write times.
- `Resurrect` stops at the first app that fails validation (existing behaviour); a root-only app fails when the daemon is no longer root.
