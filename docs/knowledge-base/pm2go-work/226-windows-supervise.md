# #226: supervise and control Windows executables

Status: PR open
Branch: feat/windows-supervise
PR: (see the pull request list for this branch)
Issue: https://github.com/rpsoftech/GolangServers/issues/226
Size: large | Lane: daemon, cli | Needs first: #225 (merged)
Hot files: daemon/proc.go, daemon/child.go, daemon/manager.go, daemon/adopt.go, daemon/server.go, cli/commands.go (small additive edits)

Behaviour doc: [pm2go-windows.md](../pm2go-windows.md), second half.

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-12-15: one Job Object per supervised process with KILL_ON_JOB_CLOSE; the child starts suspended, joins the job, then resumes. Why: no grandchild can escape, and a dead daemon leaves no orphans.
- 2026-12-15: a clean daemon exit clears KILL_ON_JOB_CLOSE (`releaseJobs`) so applications keep running for the next daemon; a crash keeps the flag and ends the trees. Why: the issue wants both "adopt after restart" and "no orphans after the daemon is killed".
- 2026-12-15: graceful stop is CTRL_BREAK_EVENT sent by a helper (`pm2go __ctrlbreak <pid>`) that attaches to the child's console. Why: the daemon or service has no console, and a process can send console events only through one it is attached to. The child runs with CREATE_NO_WINDOW.
- 2026-12-15: no configured stop command. Why: new field in `common.AppConfig` (hot file, all components); CTRL_BREAK plus kill_timeout covers console programs. Follow-up.
- 2026-12-15: log rotation stays copy-truncate with `fsRetry` on rename, remove and truncate. Why: Go opens log files with append-only access and shared write, so truncate works under the child's handle; rename-and-reopen would need the child to reopen, and a daemon-side pipe would not survive a daemon restart.
- 2026-12-15: adoption identity is pid plus creation time (FILETIME) plus command line; exit is observed by waiting on the process handle; adopted processes join a new job. Why: Windows equivalent of the Linux start-time check.
- 2026-12-15: `listen`, `wait_ready`, `uid`/`gid`, cgroup limits are refused at start on Windows with one error naming every option; `startup --user` is refused; help hides them. Why: they cannot work (inherited descriptors, uid drop, cgroups, systemd).
- 2026-12-15: run as another account is not implemented. Why: needs a stored credential and `CreateProcessAsUser` design; follow-up.
- 2026-12-15: OTA stays Linux only; `install.ps1` is the Windows update path. Why: the running exe cannot be replaced; rename-and-restart is a follow-up.
- 2026-12-15: the Linux supervisor tests stay `!windows`; Windows has its own tests using the test binary as the application. Why: those tests use `sh` and Unix signals.

## Log

- 2026-12-15: claimed the issue, read the docs and the daemon code, branch `feat/windows-supervise` from `main`.
- 2026-12-15: implemented on a Mac without a Windows machine; Windows code checked with `GOOS=windows go vet` and run only in the Windows CI job.

## Handoff

Follow-ups: stop command field, run as another Windows account, rename-and-restart OTA, port the Unix supervisor tests that use `sh` to the helper binary.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #226 Windows supervision (start, stop, tree kill, logs, adoption), except run-as-user and the stop command.
