# pm2go on Windows

Issue #225. Windows hosts can be watched and reported to the hub: a real sampler, monitor-only entries (processes and Windows services that pm2go did not start), a Windows service for the daemon and agent, an installer and a release zip. Supervising `.exe` files (start, stop, restart, logs, adoption) is issue #226, described in the second half of this file. The hub does not run on Windows.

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
- **Process creation time**: `GetProcessTimes` (creation FILETIME) on a handle opened with `PROCESS_QUERY_LIMITED_INFORMATION`; a pid reused later has another creation time. `procStartTime`, `procCmdline` and `processAlive` for adoption use the same call (`daemon/procinfo_windows.go`, #226). Command line: `NtQueryInformationProcess` class 60; path: `QueryFullProcessImageName`.
- **No shelling out** for numbers (no wmic, tasklist); only `golang.org/x/sys/windows`, no new dependency.
- **Process listing is cached** per pid and creation time (path and command line are read once).
- Load averages do not exist on Windows and stay zero. Disk is the system drive; mounts are the fixed drives (`C:`).

## Installer and release

`install.ps1` (PowerShell 5.1): downloads `pm2go-<version>-windows-amd64.zip` and `SHA256SUMS`, refuses a missing entry or a mismatch, installs to `C:\Program Files\pm2go` (swap by rename, service stopped and restarted around it), adds the machine PATH without expanding existing entries, `-Startup`, `-Hub -Key -Name` (key passed to `link` on stdin), `-Version`, `-BaseUrl` (URL or local directory), `-WhatIf`. Idempotent. Hub add-server shows a one-line PowerShell command for Windows. The release job builds the zip; no session publishes or tags.

## Verification

Automated: unit tests with fake providers (any OS), real Win32 tests, a real service lifecycle (register, answer, kill and restart, unstartup) and a real `install.ps1` run in the Windows CI job, PowerShell tests under 5.1 and pwsh. **Not done by hand on a real Windows machine** (none was available): the agent connecting to a hub from the service, an other-account process, Server 2019.

# Supervising Windows executables (#226)

pm2go starts, stops, restarts and supervises `.exe` files, `.bat` and `.cmd` files and `.ps1` scripts on Windows with the same supervisor code as on Linux (restart policy, backoff, `min_uptime`, `max_restarts`, `stop_exit_codes`, `watch`, `cron_restart`, `max_memory_restart`, health checks, start order, reload). Only the operating system parts are new, behind `*_windows.go` and `*_other.go` files.

| Part | Where |
|------|-------|
| Job Object per process, tree kill, adoption into a new job | `daemon/job_windows.go` (`job_other.go` has the stubs) |
| Graceful stop (CTRL_BREAK_EVENT), helper command | `daemon/ctrlbreak_windows.go`, `cli/ctrlbreak_windows.go`, hidden command `pm2go __ctrlbreak <pid>` |
| Process attributes, stop, signals | `daemon/sys_windows.go`, `daemon/signal_windows.go` |
| Adoption by pid plus creation time, exit watch | `daemon/procinfo_windows.go`, `daemon/exitwatch_windows.go` |
| Refusal of unsupported options, script interpreters, exit code names, retry helper, tree walk | `daemon/winsup.go` (no Win32 call, tested on every OS) |
| Log rotation retries | `daemon/logfile.go` with `fsRetry` |
| Tests | `daemon/winsup_test.go` (any OS), `daemon/winsup_windows_test.go` (real Win32, Windows CI job), `cli/winhelp_test.go` |

## Start

- An `.exe` runs directly. `.bat` and `.cmd` run through `cmd.exe /d /s /c "..."` with every argument quoted by the Windows rules (a path with spaces or non-ASCII letters works). `.ps1` runs through `powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File`. A script line with spaces and no separate arguments runs through `cmd.exe`. Arguments are always passed as a list and quoted by Go (`exec.Cmd`), never joined into a shell line.
- The child gets `CREATE_NEW_PROCESS_GROUP` (its group id is its pid, the target of CTRL_BREAK_EVENT) and `CREATE_NO_WINDOW` (a console without a window, so the event can be delivered and no window opens under the service). It is created suspended, put in its Job Object and then resumed (`NtResumeProcess`), so no grandchild can start outside the job.
- stdout and stderr go straight to the log files (no pipe), as on Linux, so the child survives a daemon restart.

## Stop and tree kill

1. **Graceful**: `pm2go __ctrlbreak <pid>` runs as a short helper process. It attaches to the child's console (the daemon, often a service, has none) and sends `CTRL_BREAK_EVENT` to the child's process group. A program that handles it (Go `os.Interrupt`, Node `SIGINT`, Python `KeyboardInterrupt`) shuts down cleanly. A console program without a handler ends. A GUI program without a console ignores it. When the event cannot be delivered at all (the helper fails, or the process has no console) the tree is ended at once instead of waiting for `kill_timeout`. A Go test binary never runs as the helper (it would run its whole suite): the default helper returns nothing inside one, which means an immediate kill in tests.
2. **Forced**: after `kill_timeout`, `TerminateJobObject` ends the whole tree, grandchildren included. If a process could not join a job (it was already in a job that forbids nesting), the tree is found by walking parent ids from a process snapshot and each process is terminated.
3. `sendSignal`: `KILL` ends the tree, `TERM`, `INT`, `HUP`, `QUIT` all send the graceful CTRL_BREAK_EVENT. Other names are refused.
4. A configured stop command (`stop_command`, #232) runs before the CTRL_BREAK_EVENT and replaces it when it succeeds; the signal and the kill after `kill_timeout` stay as fallback. Details: [pm2go-stop-command.md](pm2go-stop-command.md).

## No orphans, and daemon restarts

Each job has `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, which gives two rules:

- When the daemon **dies** (crash, killed from the task manager), Windows closes its job handles and ends every supervised tree. Nothing is left running without a supervisor. The Service Control Manager restarts the service (5 s, 5 s, 30 s) and `--resurrect` starts the applications again.
- When the daemon **exits cleanly** (service stop, `daemon` interrupted, update: the same SIGINT/SIGTERM path as Linux) it first clears that flag on every job (`releaseJobs`), so the applications keep running and the next daemon adopts them. `pm2go kill` still stops all applications.
- When the main process of an app exits, its job is closed and any descendant it left behind ends with it (Linux leaves such processes running; keeping a stale grandchild that holds a port would break the restart).

## Adoption

The state file records pid, **creation time** (`GetProcessTimes`, FILETIME in decimal) and command line (`NtQueryInformationProcess`). After a restart the daemon adopts a process only when pid, creation time and command line all match; a reused pid has another creation time and is never signalled. The exit of an adopted process is observed by waiting on its process handle (no polling). The adopted process and the descendants it already has are put in a new Job Object (they stay in the old one too: nested jobs, Windows 8 and Server 2012 and later), so stop still ends its whole tree. Its exit code is unknown (-1), as on Linux.

## Exit reason

The exit code is shown as the number. A code with the high bits set is also shown as hex and, for the well-known ones, by name in the `exit_signal` field, for example `0xC0000005 (access violation)`, `0xC0000409 (stack buffer overrun)`, `0xC000013A (stopped by Ctrl+C or Ctrl+Break)`. Names live in `windowsExitNames`.

## Logs

Decision (#226): **keep copy-truncate**, add retries. It works on Windows because the log file is opened by Go (`O_APPEND` becomes `FILE_APPEND_DATA` only, with share read and write), and the child inherits that handle: the daemon can read, copy and truncate while the child writes, and the next append lands at the new end. The Linux limit stays: bytes written between the last size check and the truncate can be lost (microseconds). Rename-and-reopen was rejected: the child owns its handle (no pipe, so that it survives the daemon) and would have to reopen its files. A daemon-side copy through a pipe was rejected for the same survival reason.

What does fail on Windows is renaming or removing a rotated file that an antivirus scanner or the search indexer holds open. `fsRetry` retries the truncate, remove and rename steps of rotation on a sharing violation, lock violation or access denied, 16 tries, waiting 20 ms doubling to 500 ms (about 6 s). Other errors are not retried.

## Not supported on Windows

Refused when the app is started, as one error that names every option, for example `"api": not supported on Windows: listen (a shared listening socket needs inherited descriptors, which Windows cannot pass)`:

| Option | Why |
|--------|-----|
| `listen`, `listen_network` (shared socket) | needs inherited descriptors |
| `wait_ready` | readiness is an inherited descriptor |
| `uid`, `gid` | Linux privilege drop. Use `run_as` (below) to run as another Windows account |
| `memory_limit`, `cpu_limit`, `pids_limit` | cgroup v2. `max_memory_restart` works |
| `startup --user`, `--enable-linger`, `--delegate` | systemd user units. `startup` registers the one Windows service |

`pm2go help` on Windows no longer lists them. The dashboard has no form to set these options, and it shows limits only when the host reports them, so there was nothing to hide there.

**Run as another account** (#231) is `run_as`, a stored credential and `CreateProcessAsUser`: see [pm2go-run-as.md](pm2go-run-as.md). In short: `pm2go credential set .\svc` (elevated shell, DPAPI machine scope, directory limited to SYSTEM and Administrators), then `pm2go start app.exe --run-as .\svc`. The password is never in the config, `describe`, the hub or logs. The pm2go service (LocalSystem) can start processes as another account; a daemon run by hand from an administrator shell cannot (missing privilege).

## OTA on Windows (#233)

A Windows host updates itself from the hub (`update_apply`, rollout, auto mode) or by `pm2go update apply`, the same as Linux; design in `pm2go-ota.md`, section 9.

- The running exe is renamed, not replaced: `pm2go.exe` becomes `pm2go.exe.prev`, the verified `pm2go.exe.new.exe` becomes `pm2go.exe`. `pm2go update rollback` and the automatic rollback (third start without a healthy gate) put `.prev` back by the same rename trick.
- Restart: the daemon exits cleanly (applications keep running, `releaseJobs`), with exit code 1 under the service so the SCM recovery action starts the new binary after 5 s. The next daemon adopts the applications by pid, creation time and command line. Apps are not restarted, the hub sees the host offline for a few seconds.
- Source: the signed release of `windows/amd64` (gzip of the exe, ed25519 signature and sha256), published by the normal release pipeline. Not the zip from the GitHub release: `install.ps1` keeps that for first installs.
- Install directory: `C:\Program Files\pm2go` is writable for LocalSystem, so the service can update itself. An exe in a directory the daemon account cannot write is refused before the download.
- `install.ps1` still works and is the first install path.

## Verification

Automated in the Windows CI job (`tests on windows`): start, graceful stop, forced tree stop, restart and reload, exit code names, restart policy, `stop_exit_codes`, batch file with spaces and non-ASCII path, adoption after a (simulated) daemon exit, job close and release, creation time identity, rotation while the writer holds the file, retry under a sharing violation, and the real `pm2go __ctrlbreak` command. The shared Linux supervisor tests (`manager_test.go`, `restart_test.go`, ...) stay `!windows` because they use `sh`; the Windows file repeats the policy checks with the test binary as the application.

**Not done on a real Windows server** by the author of this change (none available): see the pull request for what was run by hand. OTA on Windows: swap of a running exe, rollback, restart error and detached start run in the Windows CI job; the full path (service restart by the SCM, adoption after it, hub rollout to a Windows host) was not run on a real Windows machine. Not covered by any test: a GUI application, an app that creates its own console, a Server 2019 host, and the daemon killed while it supervises (modelled by closing the job handle in `TestWinJobClosedEndsTheTreeAndReleaseKeepsIt`).
