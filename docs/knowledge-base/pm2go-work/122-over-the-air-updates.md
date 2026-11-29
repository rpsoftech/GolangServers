# #122: Over-the-air updates for all servers

Status: in progress
Branch: feat/over-the-air-updates
PR: (not opened yet)
Issue: https://github.com/rpsoftech/GolangServers/issues/122
Size: L | Lane: daemon+hub+release | Needs first: #104, #105 (merge order only, migration 9)
Hot files: `common/proto.go`, `agent/agent.go`, `hub/api.go`, `hub/migrations.go`, `cli/commands.go`, `utility/deploy/components.go`

> The session working on #122 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: reuse `utility/updater` (signed ed25519 releases, KV + file server, channels via `BuildEnv`) and register `pm2go` in `utility/deploy/components.go` instead of building a second update system. Why: one trusted update path for every program in the repository.
- 2026-11-29: the hub only sends a version and a channel; each host fetches from its own configured update source. Why: a compromised hub must not be able to push an arbitrary binary.
- 2026-11-29: migration version 9 is reserved (7 tracing #104, 8 profiling #105). This PR merges after both.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
