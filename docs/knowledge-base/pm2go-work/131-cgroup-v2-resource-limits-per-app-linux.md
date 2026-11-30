# #131: Cgroup v2 resource limits per app (Linux)

Status: in review
Branch: feat/cgroup-limits
PR: https://github.com/rpsoftech/GolangServers/pull/177
Issue: https://github.com/rpsoftech/GolangServers/issues/131
Size: M | Lane: daemon | Needs first: #129 (merge order)
Hot files: `daemon/child.go`, `cli/startup.go`

> The session working on #131 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: implemented. Verified on macOS: fake-root unit and integration tests with `-race`, `go vet` for linux, windows and darwin (CGO off), `gofmt`. Not verified: any real cgroup v2 host (the gated test `TestRealCgroupOOMKill` was written but not run), `CLONE_INTO_CGROUP` spawn, systemd delegation, and the dashboard rows in a browser.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
