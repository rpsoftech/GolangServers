# pm2go on Windows

Issue #225. Windows hosts can be watched and reported to the hub: a real sampler, monitor-only entries (processes and Windows services that pm2go did not start), a Windows service for the daemon and agent, an installer and a release zip. Supervising `.exe` files (start, stop, restart) is issue #226 and builds on the decisions below. The hub does not run on Windows.

## Parts

| Part | Where |
|------|-------|
| Sampler (CPU, memory, volumes, interfaces, per process CPU, working set, handles, threads, IO) | `daemon/sampler_win.go` (maths, any OS, tested with a fake provider), `daemon/winapi_windows.go` (Win32 calls), `daemon/sampler_windows.go` |
| Monitor-only entries | `common/monitor.go` (fields, validation), `daemon/monitoronly.go`, `daemon/monitor_list_*.go`, `hub/monitor_only.go` |
| Windows service, `startup`, `unstartup`, `startup status` | `cli/winservice.go`, `cli/winservice_windows.go` |
| Installer | `packaging/install.ps1`, tests `packaging/tests/install.tests.ps1` |
| Release zip | `packaging/build.sh` (zip from `dist/pm2go-windows-amd64.exe`), `pm2go.yml` release job |
| Hub | `GET /install.ps1`, `os: windows` in `POST /api/servers/add`, OS badge (`ui/host-os.js`) |

## Monitor-only entries

`monitor_only: true` plus `match` (all set fields must match): `exe` (file name), `path` (full path), `cmdline` (regexp), `pid_file`. Or `monitor_service: <name>` (Windows only, read through the Service Control Manager with query rights only). CLI: `pm2go start --monitor-only --name x --match-exe app.exe` (also `--match-path`, `--match-cmdline`, `--match-pid-file`, `--monitor-service`). Works on Linux and macOS too.

- No supervise loop. Each sample tick lists processes once and finds each entry again. A failed listing never marks an online entry gone.
- Online: status `online`, real pid, uptime from the process start time. Not found, or service not running: status `errored`, `monitor_detail` says why (shown as "offline"). So `proc_status` alerts fire and resolve unchanged. A pid change, or a return with another pid, counts as a restart and emits a non-manual `exit`/`crash` event, so `restart_loop` and CPU and memory rules work too.
- `stop`, `restart`, `reload`, `scale` are refused by the daemon and the hub; `all` skips these entries. `delete` is refused by the hub and allowed on the host (it only stops watching). Supervision options (instances, watch, listen, limits, uid ...) are rejected on such entries.
- Several matches: the lowest pid, or the pid seen last time.

## Decisions (needed by #226)

- **RPC transport: AF_UNIX socket**, same as Linux (`%ProgramData%\pm2go\rpc.sock`). Go supports it on Windows 10 1803 and Server 2019 or later. `TestWinUnixSocketRoundTrip` proves it in the Windows CI job; if it ever fails there, switch to a loopback port with a token. Access is by the directory ACL (SYSTEM and Administrators), so the CLI needs an elevated shell.
- **State and logs**: `%ProgramData%\pm2go` (`common.Home()`), `PMGO_HOME` overrides. `pm2go startup` locks the default directory down with a protected ACL. In service mode stdout and stderr go to `pm2go.log` there.
- **Service**: name `pm2go` (`PM2GO_SERVICE_NAME` overrides, used by CI), account LocalSystem, start automatic, runs `pm2go.exe daemon --resurrect` (daemon and agent in one process), restart on failure after 5 s, 5 s, 30 s (also for exits with an error code); `pm2go kill` exits 0 and stays stopped. Needs an elevated shell, says so otherwise. LocalSystem can read process times of other accounts with `PROCESS_QUERY_LIMITED_INFORMATION`.
- **Process creation time**: `GetProcessTimes` (creation FILETIME) on a handle opened with `PROCESS_QUERY_LIMITED_INFORMATION`; a pid reused later has another creation time. `procStartTime` and `processAlive` for adoption are still stubs (`daemon/procinfo_windows.go`): #226 should implement them from the same call. Command line: `NtQueryInformationProcess` class 60; path: `QueryFullProcessImageName`.
- **No shelling out** for numbers (no wmic, tasklist); only `golang.org/x/sys/windows`, no new dependency.
- **Process listing is cached** per pid and creation time (path and command line are read once).
- Load averages do not exist on Windows and stay zero. Disk is the system drive; mounts are the fixed drives (`C:`).

## Installer and release

`install.ps1` (PowerShell 5.1): downloads `pm2go-<version>-windows-amd64.zip` and `SHA256SUMS`, refuses a missing entry or a mismatch, installs to `C:\Program Files\pm2go` (swap by rename, service stopped and restarted around it), adds the machine PATH without expanding existing entries, `-Startup`, `-Hub -Key -Name` (key passed to `link` on stdin), `-Version`, `-BaseUrl` (URL or local directory), `-WhatIf`. Idempotent. Hub add-server shows a one-line PowerShell command for Windows. The release job builds the zip; no session publishes or tags.

## Verification

Automated: unit tests with fake providers (any OS), real Win32 tests, a real service lifecycle (register, answer, kill and restart, unstartup) and a real `install.ps1` run in the Windows CI job, PowerShell tests under 5.1 and pwsh. **Not done by hand on a real Windows machine** (none was available): the agent connecting to a hub from the service, an other-account process, Server 2019.
