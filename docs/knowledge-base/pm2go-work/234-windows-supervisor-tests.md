# #234: port the Unix supervisor tests to Windows

Status: PR open
Branch: test/windows-supervisor
PR: (see the pull request list for this branch)
Issue: https://github.com/rpsoftech/GolangServers/issues/234
Size: medium | Lane: daemon tests | Needs first: #226 (merged)
Hot files: none (test files and docs only)

Behaviour doc: [pm2go-windows.md](../pm2go-windows.md), section "Supervisor tests on Windows (#234)".

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-12-15: one shared helper application, the script app (the test binary run as `-c <script>`), interpreting a small subset of sh. Why: the issue asks for one helper instead of `sh` or `ping.exe`, and most Unix tests only need exit, sleep, echo and a few loops, so they run unchanged on both systems.
- 2026-12-15: Unix keeps the real `sh`; `PMGO_TEST_SCRIPTAPP=1` runs the script app on Unix. Why: Linux CI stays as it was, and a new script can be checked on a Unix machine before the Windows job runs it.
- 2026-12-15: tests that cannot run on Windows move to `*_unix_test.go` with a recorded reason in `pm2go-windows.md`; OTA tests stay as they are. Why: #233 owns the OTA files.
- 2026-12-15: the process detected by `-c` with `PMGO_NAME` set. Why: no extra environment variable is needed, and Env overrides in a test config cannot remove it.

## Log

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none)
