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
- 2026-11-29: the hub force/other-channel/rollback/policy/rollout routes are admin; check and plain apply are operator. Why: issue spec.
- 2026-11-29: `hub.Version` (set by the CLI) is the hub's own version; `PMGO_UPDATE_KV_URL` and `PMGO_UPDATE_CA_FILE` configure the hub's latest-version lookups.
- 2026-11-29: `daemon.otaOverride` (link-time `-X`) lets a test build run the update path off Linux; release builds never set it.
- 2026-11-29: migration version 9 is reserved (7 tracing #104, 8 profiling #105). This PR merges after both.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: design note `pm2go-ota.md` committed first. Updater extended compatibly (HTTPS-only option, size caps, `Fetch`, `LatestFor`, `TestingSetPublicKey`, fake source package `utility/updater/updatertest`). Daemon update engine, agent commands, hub inventory, rollouts (migration 9), alerts, API, dashboard done.
- Verified by hand on macOS with a real hub, two daemons and agents, a fake signed TLS release source and the browser: chips, Updates page, staged rollout (canary, soak, batch), per-host rollback, same child pids across update and rollback, audit rows. Not verified: a real systemd unit, Linux arm64.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Issue #122 acceptance list (all boxes) once the PR merges.
- pm2go-status.md: tick "over-the-air updates" if such a line exists; add `pm2go-ota.md` to the docs list.
