# #138: User-level systemd units (pm2go startup --user)

Status: in progress
Branch: feat/startup-user
PR: https://github.com/rpsoftech/GolangServers/pull/155
Issue: https://github.com/rpsoftech/GolangServers/issues/138
Size: S-M | Lane: cli | Needs first: none
Hot files: `cli/startup.go`

> The session working on #138 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: `startup`/`unstartup` take `--user` and `--enable-linger`; `startup status [daemon|hub] [--user]` is new. Why: issue #138. Code in `cli/startup_user.go`, behaviour doc `pm2go-user-units.md`.
- 2026-11-30: `renderUnit` keeps its signature and delegates to `renderUnitMode(..., userMode)`. Why: existing callers and tests stay unchanged.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: implemented with fake runner tests and golden units; go vet clean for windows, darwin, linux. No real Linux systemd run yet.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
