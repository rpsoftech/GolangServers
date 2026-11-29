# #129: Process options (run as another user, env files, merged logs, log timestamps)

Status: in review
Branch: feat/process-options
PR: https://github.com/rpsoftech/GolangServers/pull/148
Issue: https://github.com/rpsoftech/GolangServers/issues/129
Size: M-L | Lane: daemon | Needs first: none
Hot files: `daemon/proc.go`, `daemon/child.go`, `common/types.go`

> The session working on #129 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: implemented; full suite passes with -race on macOS. The real uid/gid test skips off Linux root, so it was not run here (CI runs as non-root: skipped there too).
- One full-suite run showed a transient `fork/exec /bin/sh` failure in the daemon package while another run overlapped; a clean rerun passed.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #129 acceptance list: run as another user, env files, merge_logs, log timestamps (display only).
