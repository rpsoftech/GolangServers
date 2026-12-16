# pm2go: over-the-air updates

Status: implemented (issue #122). This note is the design, the operating guide and the review artifact.

pm2go uses the repository's existing signed OTA system (`utility/updater`) and release pipeline (`utility/deploy`, `.github/workflows/release.yml`, see `release-pipeline.md`). There is no second update mechanism. A host updates itself from the release source; the hub only coordinates (it tells a host "update to version V on channel C", it never sends a binary, a URL, a path or a command).

## 1. Publishing

- `pm2go` is a release component: `updater.PM2GoProjectName = "pm2go"` in `utility/updater/project.keys.go`, an entry in `utility/deploy/components.go` (package `./servers/pm2go`, binary `pm2go`, targets `linux/amd64`, `linux/arm64` and `windows/amd64`, #233).
- Platforms: Linux updates by exec in place (or exit under systemd), Windows by rename and service restart (section 9). macOS is a development target and the update commands refuse there ("supported on Linux and Windows only"). Windows is `windows/amd64` only (the release zip has no arm64 build). One release has one version number for all targets; each host fetches the key of its own `os_arch`.
- KV key: `<ENV>_pm2go_<os>_<arch>`, value `{version, url, sha256, signature}`, signed with the project ed25519 key over `SignedMessage(kvKey, version, sha256)`. Channels are `PRODUCTION`, `STAGING`, `DEVELOP` (`BuildEnv`).
- Version number: `utility/deploy` builds with `-X main.version=<N> -X ...updater.BuildEnv=<ENV>`. `servers/pm2go/main.go` gets `var version string` and copies it into `cli.Version` when it is set. So `pm2go version`, `common.Hello.Version` and the KV version are the same number. A build without ldflags has `Version "dev"` (number 0) and an empty channel.
- Dev and manual builds (`BuildEnv == ""`) never update. `pm2go version` and `pm2go update status` say so.
- The tag workflow `pm2go.yml` (GitHub release with binaries and `SHA256SUMS`, built with `-X cli.Version=<tag>`) stays for manual installs and for the hub image. Those binaries have no channel, so they do not self-update; the same source produces both, the ldflags differ. To put a host on the OTA path, install a binary that came from the pipeline (see section 8).
- First push to `main`: `release.yml` runs `utility/deploy affected`, which includes `pm2go` whenever a file of `servers/pm2go/...` or its dependencies changed. The first push of the integration branch therefore releases `pm2go` to **STAGING** (the next number after the highest published, 1 for a new key) for linux/amd64 and linux/arm64, together with every other component whose packages changed (`utility/updater` changes affect `whatsapp-server`, `mysql_backup`, `mysql_backup_exe` and `soham-whatsapp-client` too, see the PR). PRODUCTION is never automatic.

## 2. Changes to `utility/updater` (compatible)

Other components call `SelfUpdate`, `UpdateFile`, `RunDaemon` and `Latest` and keep working unchanged. Additions, all optional fields or new functions:

| Addition | Purpose |
|----------|---------|
| `Config.HTTPClient` | tests inject a client that trusts a test TLS server; default `http.DefaultClient` |
| `Config.RequireHTTPS` | when true, `KVBaseURL`, the release URL and every redirect must be `https` |
| `Config.MaxDownloadBytes`, `Config.MaxBinaryBytes` | cap the compressed download and the unpacked binary (defaults 256 MiB and 512 MiB; applied always) |
| `Config.BeforeDownload(contentLength)` | pm2go uses it for the free disk check |
| `LatestFor(ctx, cfg, os, arch, current)` | same as `Latest` for another platform (the hub asks for the platforms of its hosts) |
| `Fetch(ctx, cfg, rel, dst)` | download, sha256, unpack to `dst` (mode 0755) **without** swapping; `installRelease` is built from it |
| `TestingSetPublicKey(pub)` | tests only: replaces the trusted key, returns a restore func. There is no production path to it: the key is a constant, and `update.json` cannot change it |

Verification order in `Latest` is unchanged: signature over `(kvKey, version, sha256)` first, then download, then sha256 of the downloaded bytes. `Fetch` refuses a release that was not verified: it takes the verified `KVResponse` from `Latest` and re-checks the signature itself (cheap, ed25519), so no caller can skip it.

## 3. Host side

### Commands

- `pm2go version [--json]`: version, channel, commit (from `debug.ReadBuildInfo` when built inside a git checkout), os/arch. `--json` is what the install self-test parses.
- `pm2go update check [--channel C]`: ask the release source, print current, latest, whether newer. Needs no daemon.
- `pm2go update apply [--channel C] [--version N] [--force]`: install the latest release. With a running daemon the daemon does it (RPC) and restarts itself; without one it installs the binary and says "takes effect when the daemon starts". `--version` must equal the latest on that channel (the source only publishes one version per key); `--force` allows an equal or lower version and a channel change.
- `pm2go update rollback`: restore `pm2go.prev`.
- `pm2go update status`: version, channel, mode, window, state, last result, pending update, history.
- `pm2go update policy [--mode off|notify|auto] [--channel C] [--window HH:MM-HH:MM] [--min-interval 1h]`: edit `update.json`.

None of them accepts a URL or a path. The release source is `updater.Config.KVBaseURL` (default `updater.DefaultKVBaseURL`), optionally overridden in `~/.pm2go/update.json` for a private mirror (must be `https://`, optional `ca_file` for a private CA like `link --hub-ca`). A mirror cannot serve an arbitrary binary: every release must carry a valid project signature.

### Install procedure (daemon/update.go)

Every step can fail; a failure leaves the running binary and `pm2go.prev` untouched.

1. Preconditions: build has a channel; mode allows it (`off` refuses remote and automatic applies, a local `--force` CLI call still works); no other update in progress (mutex plus state file); the binary's directory is writable (create and remove a probe file there) and has free space (statfs, at least 3x the compressed size plus a margin); version is higher than the running one unless forced.
2. `updater.Latest` (signature verified before anything is downloaded), then `updater.Fetch` into `<dir>/pm2go.new` (same filesystem, so the final rename is atomic): size caps, HTTPS only, hash check, unpack, `chmod 0755`.
3. Self-test of `pm2go.new` (runs only after step 2 verified it): `pm2go.new version --json` must print the expected version, and `pm2go.new daemon --check` must exit 0 (loads config, state file, link and update files, opens no socket, starts nothing). Fixed arguments, 15 s timeout, same environment (`PMGO_HOME`). Failure: delete `pm2go.new`, state `failed`, error recorded, no swap.
4. Keep the current binary: `link(pm2go, pm2go.prev)` or copy when linking fails (a hard link keeps the old inode, so the running daemon is untouched). An older `pm2go.prev` is replaced atomically.
5. Write `~/.pm2go/update-pending.json` `{from, to, channel, started_at, attempts: 0}` (fsync, atomic).
6. `rename(pm2go.new, pm2go)` (atomic).
7. Restart (below). On an error before step 6 the pending file is removed again.

Writing `update-pending.json` before the rename means a crash between 5 and 6 leaves a pending file with the old binary still in place; the next start sees `to != running version` and drops it as stale.

### Restart without stopping applications

The daemon already survives its own death: children have the log files as stdout and stderr, own process groups, the state file holds pid, start time and command line, and the next daemon adopts them (`pm2go-daemon-restart.md`). The update reuses exactly that:

1. The daemon runs its normal shutdown path (`persistNow`, close the SDK socket, stop the agent, remove the RPC socket and pid file) with the flag "applications keep running", the same path as `SIGTERM`.
2. Default (also under systemd): `syscall.Exec(<install path>, os.Args, os.Environ())`. Same pid, so the children stay children of this pid, the new image adopts them, and a service manager sees no restart (the unit keeps its main pid, `KillMode` does not matter for the update). The install path is remembered at daemon start (after the rename `os.Executable()` would say "(deleted)").
3. `PMGO_SUPERVISED=1` (opt-in for supervisors that want the process to exit): the daemon exits 0 instead and the supervisor starts the binary at the install path (`Restart=always` for systemd). In this mode a unit with `KillMode=control-group` would restart the applications, so `pm2go update apply` reads `/etc/systemd/system/pm2go-daemon.service` and refuses until `pm2go startup` regenerates it (`KillMode=process`, #99). Systemd is deliberately not auto-detected (`INVOCATION_ID` is inherited by anything a service spawns, so it says nothing about who restarts this daemon).
4. Because exec keeps the process as parent of the adopted children, the adopt exit watcher reaps an adopted child after it exits (`wait4(WNOHANG)`, ignoring ECHILD) so no zombie is left; when the supervisor mode exits the daemon they are reparented and reaped by init.
5. Non-Linux: no exec path; the install is refused earlier (see section 1).

### Health gate and automatic rollback

`update-pending.json` is committed (deleted) by the new daemon only when all hold: the state file is loaded, adoption finished, the RPC socket is serving and, **if a hub is linked**, the agent has connected and sent its hello. With no hub configured it commits after `commit_delay` (default 20 s) of uptime. With a hub configured that stays unreachable it commits after `hub_wait` (default 10 min) anyway, because the binary is demonstrably alive and a hub outage must not roll a host back; the hub side of a rollout still fails such a host (it did not come back).

At the very start of `pm2go daemon` (before it opens anything):

- pending present and `to == running version`: `attempts++` (written first, before anything risky). If the stored `attempts` was already `>= 2`, this binary has started twice without reaching the gate: **auto rollback**: `rename(pm2go.prev, pm2go)`, state `rolled_back` with reason, remember the bad version in `update-state.json` (`blocked_version`, so `auto` mode does not install it again), then re-exec the restored binary. It reports `update_failed` to the hub after it connects (state `rolled_back`, error text).
- pending present and `to != running version` and `from == running version`: the rename never happened or was undone; drop the pending file.
- no `pm2go.prev` to restore: state `failed`, keep running (a broken update with no way back is reported loudly).

A binary that cannot even start is caught earlier by the pre-swap self-test. A binary that passes the self-test but crashes in `daemon` after the exec is restarted by systemd (`Restart=always`, RestartSec 3), counts attempts and is rolled back on the third start. Without a supervisor nothing restarts a crashed daemon; the next `pm2go` CLI call auto-spawns it (which runs the same check) and the hub shows the host offline; this is the documented reason to run the daemon under systemd (`pm2go startup`).

### Update policy (`~/.pm2go/update.json`)

```json
{"mode": "notify", "channel": "", "window": "", "min_interval": "1h", "kv_base_url": "", "ca_file": ""}
```

- `mode`: `off` (never check, never apply remotely), `notify` (default: check every `min_interval`, report only), `auto` (apply a newer release inside `window`).
- `channel`: empty means the build's own `BuildEnv`; otherwise one of `PRODUCTION`, `STAGING`, `DEVELOP`. A host on a channel other than its build's needs `--force` once (version numbers of channels are independent, so an apply may look like a downgrade).
- `window`: `HH:MM-HH:MM` local time, may wrap midnight (`22:00-02:00`); empty means always. Only applies to `auto`; manual and hub-initiated applies ignore it.
- `min_interval`: Go duration, at least 5 minutes, default 1 h.
- A missing or corrupt file means defaults (`notify`). The file is written 0600 atomically. Unknown fields are ignored.
- `auto` never applies a `blocked_version` (one that was rolled back) and never applies when the previous update is still pending.

### Downgrade protection

Install only when `release.Version > running`. Exceptions: `update rollback` (restores `pm2go.prev`), and `--force` locally or `force: true` from the hub (admin only, audited).

### Permissions and install location

The daemon updates the file it runs from. If its directory is not writable by the daemon user (the usual `/usr/local/bin` owned by root) the update fails before downloading with: `cannot write to /usr/local/bin: run "sudo chown <user> /usr/local/bin/pm2go /usr/local/bin" ... or install pm2go under ~/.local/bin`. Recommended for self-updating hosts: `~/.local/bin/pm2go` owned by the daemon's user, with `pm2go startup` run from there (the unit's `ExecStart` is that path). A root-owned install can use a sudoers rule for `pm2go update apply` and run it from a timer; the daemon's own auto mode needs a writable directory.

## 4. Fleet control: agent, protocol, hub

### Protocol (additive, `common/proto.go`)

- `MsgUpdateStatus = "update_status"` (agent to hub) carrying `UpdateStatus{version, channel, os, arch, mode, window, state, error, available, checked_at, pending, from, finished_at, history[]}`. `state` is `idle|downloading|installing|restarting|failed|rolled_back`. The agent sends it after the hello, on every change and every 60 s. `Hello` gains `arch` and `protocol` (the wire protocol version, #164; compatibility rule in `pm2go-protocol.md`: the hub accepts every agent, an agent protocol below `MinAgentProtocol` gets a "protocol outdated" badge and an info alert `protocol_old`, so a staged rollout with mixed builds is normal and never blocks a connection).
- Commands through the existing command channel: `update_check`, `update_apply{version, channel, force}`, `update_rollback`, `update_policy{policy}`. `Command` gains `version`, `channel`, `force`, `policy`. The agent validates: channel in the fixed list, version a positive integer, policy fields validated like the file. No string from the hub is ever used as a path, URL or argument of an exec.
- The command result for `update_apply` returns as soon as the download and swap are done and the restart is scheduled (the connection then drops and comes back). The hub tracks the outcome through the host's reconnect and its status, not through the result.

### Hub

- **Version inventory**: `ServerState.Update` holds the last `UpdateStatus` of each host; `hello.version` is what the host reported at connect. The servers list shows version, a skew badge ("protocol outdated" or "agent newer than hub") and an "update available" chip (host version below the latest on its channel in the hub cache, or the host's own `available`).
- **Latest-version cache** (`hub/updates.go`): every 15 min (and on `POST /api/updates/refresh`) the hub asks the same release source for each distinct `(channel, os, arch)` of its known hosts via `updater.LatestFor` (signature verified); the result is kept in memory with the time the hub first saw that version. The hub never downloads a binary.
- **Roles**: view = viewer; check and apply on one host = operator; force, channel change, policy, rollback and every rollout action = admin. Each update action writes an audit row (`update.check|apply|rollback|policy|rollout.start|rollout.abort`) with host, from and to version and the outcome. No tokens, URLs from the host or paths are written; error text from the host is clipped to 300 characters and passed through the same secret scrub as other audit details.
- **Staged rollout** (`hub/rollout.go`): see section 5.
- **Alerts** (`hub/alerts.go`, one new `case` each): rule type `agent_outdated` (`threshold` = days: the host runs a version below the latest on its channel, and the hub has known that latest version for at least that many days) and rule type `update_failed` (the host reported `failed` or `rolled_back` within `window_s`, default 24 h; resolves when the host reports a successful state). Both use the existing state machine and notification channels (#100).
- **Dashboard**: servers list chip; the server page gets an Updates card (version, channel, mode, window, Check, Update, Rollback, last result and history); a new Updates page (fleet table, latest per channel, rollout form and progress). The hub version (`hub.Version`, set by the CLI) is shown on the Updates page.
- **The hub itself** is not self-updating: container deployments update by pulling the image (`pm2go-deploy.md`, "Updating the hub").

### Schema (migration 9)

```sql
CREATE TABLE rollouts (
  id INTEGER PRIMARY KEY AUTOINCREMENT, version INTEGER NOT NULL, channel TEXT NOT NULL,
  state TEXT NOT NULL,            -- running, done, aborted
  phase TEXT NOT NULL,            -- canary, soak, batch
  canary TEXT NOT NULL, batch_pct INTEGER NOT NULL, soak_s INTEGER NOT NULL,
  batch_idx INTEGER NOT NULL DEFAULT 0, phase_since INTEGER NOT NULL,
  created_by TEXT NOT NULL, created_at INTEGER NOT NULL, finished_at INTEGER, error TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX rollouts_one_running ON rollouts(state) WHERE state='running';
CREATE TABLE rollout_hosts (
  rollout_id INTEGER NOT NULL, host TEXT NOT NULL, batch INTEGER NOT NULL,
  state TEXT NOT NULL,            -- waiting, sent, updated, failed, skipped
  from_version TEXT NOT NULL DEFAULT '', sent_at INTEGER, done_at INTEGER, error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (rollout_id, host));
```

Migration 7 (tracing) and 8 (profiling) are taken by other sessions; the runner is set based, this one is version 9.

## 5. Staged rollout

Input (admin): version, channel, canary host (default: the first online eligible host by name), `batch_percent` (default 25), `soak_s` (default 300), optional host list (default every online host below the target version).

Eligibility: online, host mode is not `off`, host version below the target, same OS/arch the release exists for. Hosts that are offline, `off` or already current are recorded as `skipped` with the reason.

State machine, advanced by `Rollout.Step(now)` (called every 5 s by the hub and directly by tests with a fake clock and fake agents):

1. `canary`: send `update_apply` to the canary. The host is **updated** when its `UpdateStatus` shows `version == target`, state `idle` and `pending == false` (committed), and it is connected. It is **failed** when it reports `failed` or `rolled_back`, when the command returns an error, or when it has not come back within `restart_timeout` (10 min).
2. `soak`: the canary must stay connected and not report a failure for `soak_s` seconds; a disconnect or a version change during the soak is a failure.
3. `batch k`: the remaining hosts sorted by name, in batches of `ceil(pct% of eligible)`, at least one. All hosts of a batch get the command, the batch is complete when all are updated; the next batch starts then (no soak between batches, but the same failure rules).
4. First failure at any point: the rollout becomes `aborted`, no further host receives a command, hosts not yet sent stay untouched (`waiting`), hosts already updated stay on the new version (rolling them back is a separate admin action per host). The failure is audited and `update_failed` alerts fire from the host's own report.

Persistence: every transition writes `rollouts` and `rollout_hosts`. After a hub restart `Rollouts.Resume()` loads the running rollout and calls `Step` again; the decision uses persisted states plus what hosts report now, and `update_apply` on a host that is already at the target version is a no-op success, so a command lost in the crash is re-sent safely. Only one rollout can run (partial unique index and an API check).

## 6. Security checklist (acceptance blockers)

| Requirement | How |
|-------------|-----|
| Signature before anything runs | `Latest` verifies, `Fetch` re-verifies, the self-test runs on `pm2go.new` only after `Fetch` returned. Tests: bad signature, signature for another key or platform, hash mismatch, truncated download, none of them reaches the self-test or the swap. |
| No hub or CLI input reaches downloader or exec | The only inputs are an integer version and a channel from a fixed list (`PRODUCTION|STAGING|DEVELOP`). URL and CA file come from the host's own `update.json`, which the hub cannot write (policy from the hub changes `mode`, `channel`, `window`, `min_interval` only). Exec arguments are constants. Tests assert that unknown channels, versions, and extra JSON fields are rejected, and that policy updates keep `kv_base_url` and `ca_file`. |
| HTTPS only, size cap, timeout, free disk | `RequireHTTPS` (also for redirects), `MaxDownloadBytes`, `MaxBinaryBytes`, the existing 10 min download timeout, statfs check. |
| No secrets in status, errors, audit | `UpdateStatus` has no URLs with credentials: errors are scrubbed (URL query and userinfo removed, paths clipped to the file name) and clipped to 300 characters; the audit detail is built from ints and fixed words. |
| Rollback and failure paths tested | Helper binary tests: self-test failure, crash after swap, manual rollback, no `.prev` available, unwritable directory, lower version, rollout abort. |
| Replay of an old signed release | The signature binds key, version and hash; the version must also be higher than the running one; `blocked_version` stops a rolled back release from being re-installed by `auto`. |

Residual risk, stated plainly: the project signing key is the root of trust. Whoever holds it can ship a binary to every host that follows the channel. The hub cannot, and a compromised KV or file server cannot (hash and signature).

## 7. Files

New: `cli/update.go`, `cli/version.go`, `daemon/update.go`, `daemon/update_unix.go`, `daemon/update_other.go`, `hub/updates.go`, `hub/rollout.go`, `hub/api_updates.go`, `hub/ui/page-updates.js`, tests next to each. Small additive edits: `common/proto.go`, `common/paths.go`, `common/rpc.go`, `agent/agent.go`, `daemon/server.go`, `hub/api.go`, `hub/alerts.go`, `hub/migrations.go`, `hub/registry.go`, `hub/ui/index.html`, `hub/ui/page-overview.js` (chip), `hub/ui/page-server.js` (card), `cli/commands.go`, `main.go`, `utility/deploy/components.go`, `utility/updater/*.go`.

## 8. Operating it

### Install locations and permissions

| Install | Self-updating? | Notes |
|---------|----------------|-------|
| `~/.local/bin/pm2go`, owned by the daemon user, `pm2go startup daemon` run from there | yes | recommended |
| `/usr/local/bin/pm2go` owned by root | no (clear error before any download) | `sudo chown <user> /usr/local/bin/pm2go /usr/local/bin`, or move the binary; or run `sudo pm2go update apply` from a timer |
| binary from a GitHub release or `go build` | no (no release channel) | one-time move onto the path: `pm2go update apply --channel STAGING --force` (a person at the CLI only, never the hub) |

The updater writes `pm2go.new`, `pm2go.prev` and probe files in the binary's directory, so the directory itself must be writable. `pm2go update status` shows `binary writable`.

### Files in `~/.pm2go` (or `$PMGO_HOME`)

| File | Content |
|------|---------|
| `update.json` | policy (`mode`, `channel`, `window`, `min_interval`) and, host-only, `kv_base_url` and `ca_file` for a private mirror; 0600 |
| `update-pending.json` | an installed update that has not passed the health gate: `{from, to, channel, started_at, attempts}` |
| `update-state.json` | last check, newest version seen, last failure or rollback, blocked version, history (10 entries) |

### Typical commands

```bash
pm2go version
pm2go update status
pm2go update check
pm2go update apply                       # installs the newest signed release, restarts the daemon, apps keep running
pm2go update rollback                    # back to pm2go.prev
pm2go update policy --mode auto --window 02:00-05:00 --min-interval 1h
```

From the dashboard: server page, Updates card (Check now, Update, Roll back, Policy); Updates page for the fleet and staged rollouts. Only one rollout runs at a time; the first failure aborts it.

### Environment variables

| Variable | Where | Meaning |
|----------|-------|---------|
| `PMGO_UPDATE_KV_URL` | hub | release source the hub asks for the newest version (default: the repository's KV server); `https://` only |
| `PMGO_UPDATE_CA_FILE` | hub | extra CA for a private mirror |
| `PMGO_SUPERVISED=1` | daemon | a supervisor restarts the daemon when it exits; an update then exits instead of exec'ing in place (default: exec in place, which also works under systemd) |

### Troubleshooting

| Symptom | Cause and fix |
|---------|---------------|
| `cannot write to <dir>` | the directory is not writable for the daemon user, see install locations |
| `this is a development build` | the binary has no channel; see install locations |
| `... KillMode=control-group` | only with `PMGO_SUPERVISED=1`: old unit, run `sudo pm2go startup daemon`, then retry |
| `rejecting ...: release signature does not verify` | the source serves a release that was not signed with the project key (wrong channel, tampered file, or a mirror that re-signs); nothing was installed |
| `hash mismatch` or `truncated download` | the file server returned other bytes than were published; retry later; nothing was installed |
| `self-test of the new binary failed` | the new build cannot start on this host (wrong libc, architecture, broken config file); the old binary keeps running; the error names the failing check |
| state `rolled_back` and `blocked_version` set | the new version started twice without becoming healthy and was undone; `auto` will not install it again; fix the cause, publish a newer version, or force it with `pm2go update apply --force` |
| state `restarting` for long, host offline in the dashboard | no supervisor restarted the daemon; run `pm2go ping` (spawns it and runs the recovery check) or start `pm2go daemon`; run the daemon under systemd |
| "previous update has not been confirmed yet" | the new daemon has not passed the health gate yet (up to 20 s without a hub, until the hub connection with one) |
| host shows "no update status" | agent older than this feature: update it by hand once |

### What was not verified

The restart path was exercised on macOS (exec and supervisor-style restart with real children, same pids) and by the Linux CI run of the same tests. It has not been run under a real systemd unit or on a Linux arm64 machine; `pm2go-deploy.md` verification for issue #106 should include one update with a real unit.

## 9. Windows (#233)

Windows hosts use the same signed release source, the same commands, the same health gate and the same hub rollout. Only the swap and the restart differ, because a running `pm2go.exe` cannot be overwritten or deleted but can be renamed. Details and the service side are in `pm2go-windows.md`, section "OTA on Windows".

- **Source and verification**: the signed KV release of key `<ENV>_pm2go_windows_amd64` (gzip of `pm2go.exe`), not the GitHub release zip. Verification is the existing chain: ed25519 signature over `(key, version, sha256)`, then the sha256 of the download, size caps, HTTPS only. That is stronger than `SHA256SUMS` (a checksum file from the same server proves no origin) and keeps one update mechanism. `install.ps1` stays the first install and the manual path and keeps using the release zip with `SHA256SUMS`.
- **Swap** (`daemon/update_swap.go`, `swapByRename`): stage as `pm2go.exe.new.exe` (the name must end in `.exe` for the self-test), self-test it, write the pending file, rename `pm2go.exe` to `pm2go.exe.prev`, rename the staged file to `pm2go.exe`. A failure of the second rename puts the first back. Rollback (`restoreByRename`): rename the current exe to `pm2go.exe.old`, rename `.prev` over `pm2go.exe`, try to delete `.old` (it fails while that image still runs; the next swap or start deletes it).
- **Restart**: the daemon shuts down the normal way (clean exit path, `releaseJobs` clears KILL_ON_JOB_CLOSE on every job object, state is saved), so the applications keep running and the next daemon adopts them. As a Windows service it then ends with `ErrServiceRestart`, exit code 1; the recovery action of the service (restart after 5 s) starts the new binary. Started from a console (not as a service) it starts a detached copy of itself. Rollback and the automatic rollback after `maxPendingAttempts` use the same path.
- **Not on Windows**: `PMGO_SUPERVISED` and the systemd `KillMode` check do not exist; free space comes from `GetDiskFreeSpaceEx`.
- **Hub**: the latest-version cache and `update_apply` are already per `(channel, os, arch)`; a rollout also skips a host whose platform is known to stop below the target version ("no v9 release for windows/amd64").
- **Tests**: swap and restore by rename on every OS (`daemon/update_swap_test.go`); real rename of a running exe, rollback, service restart error, detached start and free space in the Windows CI job (`daemon/winota_windows_test.go`); hub per-platform tests in `hub/updates_test.go`.
