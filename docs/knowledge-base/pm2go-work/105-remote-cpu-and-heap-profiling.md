# #105: Remote CPU and heap profiling

Status: in progress
Branch: feat/remote-profiling
PR: 
Issue: https://github.com/rpsoftech/GolangServers/issues/105
Size: L | Lane: sdk+hub | Needs first: #103
Hot files: `sdk/profile.go`, hub, UI

> The session working on #105 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: SDK messages `profile_call` (daemon to app) and `profile_chunk` / `profile_error` (app to daemon) are additive, protocol `v` stays 1. They are documented in the new `pm2go-profiling.md`, not in `pm2go-sdk-protocol.md`. Why: #104 edits the protocol doc in parallel; the coordinator may fold the section in later.
- 2026-11-29: hub command `profile` uses the new `common.Command.Job` field (kind in `Name`, seconds in `Count`). Profiles are uploaded by the agent with `PUT /agent/profiles` (agent key) before the command result. Why: big bodies must not block the WebSocket.
- 2026-11-29: migration version 8 (`profiles` table). Hub config gained `profile_max_count` and `profile_max_days`. New route `PUT /agent/profiles` is outside the role matrix (agent key); my own matrix test is in `hub/profiles_test.go` because the shared `TestRouteMatrixCoversEveryRoute` only scans `api.go` and `api_channels.go`.
- 2026-11-29: go.mod gains one direct requirement, `github.com/google/pprof` (go.sum unchanged, it was already listed). A go.mod change makes the release workflow release every component on main; the PR says so.
- 2026-11-29: shared-file edits are small: `daemon/sdkserver.go` (field `prof`, field `profileWait`, one `s.registerProfile()` call after `registerBuiltins`), `sdk/sdk.go` (two `inMsg` fields and one `case`), `common/proto.go`, `agent/agent.go`, `hub/api.go` (field and one route call), `hub/server.go`, `hub/config.go`, `hub/ui/page-process.js` (one call), `hub/ui/index.html` (one script line), `hub/ui/style.css` (appended block).

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: implemented SDK handler, daemon reassembly, agent upload, hub storage, conversion, API, dashboard section. Manual check in the browser against a real hub, daemon, agent and the busy test app: CPU, heap, goroutine, mutex and block captures, progress, flamegraph zoom, search and tooltip, top table; the downloaded file under `go tool pprof -top` gave the same numbers as the dashboard (`main.burn` 6.92 s, 95.71 %). Mutex capture of an app without `SetMutexProfileFraction` failed with the hint.


## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Issue #105 acceptance criteria (CPU capture and flamegraph, heap/goroutine/mutex/block, size cap and one-at-a-time, retention, tests) are all met.
- `pm2go-status.md`: tick remote profiling / pprof items if listed.
