# #225: Windows monitoring, service and installer

Status: PR open
Branch: feat/windows-monitoring
PR: (not opened yet)
Issue: https://github.com/rpsoftech/GolangServers/issues/225
Size: large | Lane: daemon, cli, packaging, hub UI | Needs first: none
Hot files: common/types.go, daemon/proc.go, daemon/manager.go, daemon/adopt.go, cli/commands.go, cli/format.go, hub/api.go (small additive edits)

Behaviour doc: [pm2go-windows.md](../pm2go-windows.md). Issue #226 (supervising Windows executables) waits for this PR: its inputs are in the Decisions below and in that doc.

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-12-09: RPC on Windows stays an AF_UNIX socket in %ProgramData%\pm2go. Why: same code path as Linux; proven by TestWinUnixSocketRoundTrip in the Windows CI job.
- 2026-12-09: process creation time is read with GetProcessTimes (PROCESS_QUERY_LIMITED_INFORMATION); procStartTime/processAlive stubs are left for #226. Why: adoption needs supervision, which is #226.
- 2026-12-09: service name pm2go, LocalSystem, automatic, restart on failure, `daemon --resurrect`; state and logs in %ProgramData%\pm2go. Why: one machine-wide directory for the service and admin shells.
- 2026-12-09: an offline monitor-only entry has status errored. Why: proc_status and restart_loop alerts then apply unchanged.
- 2026-12-09: no manual check on a real Windows machine (none available); CI Windows job runs real Win32, service and installer tests.

## Log

- 2026-12-09: claimed the issue, read the docs and stubs, branch `feat/windows-monitoring` from `main`.

## Handoff

(for #226 and the reviewer, written at the end)

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
