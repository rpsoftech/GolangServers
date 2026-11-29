# #128: PM2 CLI parity commands (ecosystem, reset, sendSignal, env, report, serve, trigger)

Status: done
Branch: feat/cli-pm2-parity
PR: https://github.com/rpsoftech/GolangServers/pull/149
Issue: https://github.com/rpsoftech/GolangServers/issues/128
Size: M | Lane: cli+daemon | Needs first: none
Hot files: `cli/commands.go` (case lines), `daemon/server.go`

> The session working on #128 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: new RPCs `reset`, `signal`, `env`, `report`, `trigger` (params in `common/rpc.go`), dispatched by `handleExtra` in `daemon/extra_rpc.go`; `server.handle` only gained one `handleExtra` call after `handleUpdate`. Why: keep `daemon/server.go` edits to one line.
- 2026-11-30: `childEnv` in `daemon/extra_rpc.go` duplicates the env building of `Proc.buildCmd` (not edited, #129 owns `daemon/proc.go`). #129: when you change the child environment in `buildCmd` (run as user, env files), update `childEnv` too, or make `buildCmd` call it.
- 2026-11-30: the JSON ecosystem sample has no comments (JSON cannot), the YAML one has. Why: the JSON sample must load without warnings.
- 2026-11-30: `serve` never lists directories (index.html or 404), hides dotfiles except `.well-known`, uses `os.Root`. Child is `pm2go __serve ...` (hidden subcommand).
- 2026-11-30: `reset` zeroes the displayed counters only, not the supervisor's consecutive unstable count.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: all seven commands implemented with unit, e2e (real in-process daemon, real `pm2go` binary for `serve`, SDK helper app for `trigger`) and daemon tests. Behaviour doc: `pm2go-cli.md`; `pm2go.md` CLI list corrected.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- PM2 parity CLI commands (ecosystem/init, reset, sendSignal, env, report, serve, trigger) are done (#128).
