# #99: Restart daemon without stopping children

Status: done
Branch: feat/daemon-survive-restart
PR: #117
Issue: https://github.com/rpsoftech/GolangServers/issues/99
Size: L | Lane: daemon | Needs first: #98 (order)
Hot files: `daemon/proc.go`, `daemon/logfile.go`, `cli/startup.go`

> The session working on #99 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: implemented logs-as-files, state file, adoption, unit change. Race tests, vet, gofmt and the linux build pass on macOS. Linux-only code (`procinfo_linux.go`, `exitwatch_linux.go`: `/proc` start time, `pidfd_open`, `pidfd_getfd`) was compiled with `CGO_ENABLED=0 GOOS=linux` and vetted but not run. Gotcha: on macOS `File.Sync` is slow, so a test must wait until the state file holds the pids before it kills the daemon.


- 2026-11-29, review fixes: (1) `Proc.config()` and `Proc.name()` copy `cfg`/`env` under `p.mu`; `manager.go` (`remove`, `Reload`, `Scale`, `Save`, `resolve`, `byName`), `adopt.go` and the log hook use them, new `-race` test `TestConcurrentStartReloadScaleSaveList`. Rule: outside `proc.go` never read `p.cfg`/`p.env` directly. (2) Rotation: shift and compress run in one mutex-serialised goroutine (`logTail.gzMu`), rotation never reopens the file (copy then `Truncate`), and a failed rotation leaves the child's descriptor untouched; tests `TestFiftyRapidRotationsLoseNothing`, `TestRotationFailureKeepsLogging`.
- 2026-11-29, CI fix: root cause of `TestFiftyRapidRotationsLoseNothing` on Linux was a real ordering bug: each rotation started its own goroutine that took `gzMu`, and Go does not grant a mutex in start order, so rotation k+1 could shift and compress before rotation k (`.1.gz` held the second newest). Now `logTail` has one queue drained by a single compressor goroutine in rotation order (`enqueue`/`drain`), `waitCompressed()` waits for the queue (used by tests and `Close`) instead of polling files. Checked with `-race -count=40` at `GOMAXPROCS=1` under CPU load.
- 2026-11-29, CI fix 2: `TestDeleteAndKillStopAdoptedProcesses` failed on Linux CI: real bug. `Adopt` started the supervise loop but `p.pid` is set by the loop goroutine, so a `delete`/`stop` right after adoption saw pid 0 and the loop's early `stopping` exit returned without touching the adopted process (it kept running unsupervised). Now `adoptRecord` sets pid and status synchronously and the loop terminates a not-yet-taken adopted child when stopping. Test `TestDeleteRightAfterAdoptStillKillsTheProcess` (20 rounds).
- 2026-11-29, CI fix 3: adoption tests were flaky on Linux (`command line differs`). dash execs the last command of `sh -c`, so a command line read right after `Start` could be the old one. Now `settledCmdline` reads until two reads agree, and every state write refreshes the cmdline of a live pid whose start time still matches (also covers apps that rewrite their title). The daemon-kill test failure was not reproduced locally and was seen only before this change; CI is green after it (all 11 jobs). If it returns, the failure message now includes the daemon output with the `not adopted` reason.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- [x] daemon restart without stopping children (#99)
