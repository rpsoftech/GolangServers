# #103: Go SDK: custom metrics, actions, error reports

Status: in review
Branch: feat/go-sdk
PR: https://github.com/rpsoftech/GolangServers/pull/120
Issue: https://github.com/rpsoftech/GolangServers/issues/103
Size: L | Lane: sdk+hub | Needs first: #89, #90
Hot files: `common/proto.go`, `agent/agent.go`, `hub/*`, new `sdk/`

> The session working on #103 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: protocol, limits and the handler registry for new message types are in `pm2go-sdk-protocol.md` (read it before adding tracing or profiling messages to the SDK socket). Why: #104 and #105 reuse this transport.
- 2026-11-29: SDK socket `$PMGO_HOME/sdk.sock` (0600), env `PMGO_SDK_SOCKET`; `Manager.ServeSDK(path)` / `CloseSDK()`; `sdkServer.handle(type, burst, perSec, fn)` registers a message type. Daemon started in `daemon.Run` after `Adopt`, before `Resurrect`. Why: adopted apps reconnect and must find their process.
- 2026-11-29: migration 6 adds `custom_metrics` and `issues.stack`, `issues.source`. Versions 3 to 5 are reserved for #96, #100 and #101 and merge before this PR. Why: reserved by the coordinator.
- 2026-11-29: `Registry.Call(server, cmd, wait)` returns the full `CommandResult`; `Registry.Command` wraps it. New agent message `MsgAppError`; `Command` got `Name`, `Args`, `Instance`, `CommandResult` got `Result`; `ProcessInfo` got `Custom`, `CustomTypes`, `Actions`. Why: action calls and error reports need them.
- 2026-11-29: audit action `action.call` (viewer-visible rows are admin-only as before). `pm2go-accounts.md` was not edited (shared file, no appended rows); the new routes `GET /api/servers/{name}/custom` (viewer) and `POST /api/servers/{name}/action` (operator) and the `action.call` audit action are documented in `pm2go-sdk.md`. Why: avoid merge conflicts; the coordinator may fold them into the accounts doc.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: implemented SDK (`sdk/`), daemon SDK server, agent and hub plumbing, `custom_metric` alert rule, dashboard chart grid and Actions card, Issues stack toggle, example app, docs. Checked in the browser on macOS against a local hub with the example app: chart grid (gauge, counter, meter, histogram, runtime), actions with and without arguments, error report and `/panic` in Issues with stack, alert rule form and a real firing alert, daemon restart (same pid, metrics and actions returned). Not run on Linux hardware (the CI Linux job covers `SO_PEERCRED`).


## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- [x] SDK for custom app metrics and custom actions (PM2 Plus custom metrics / actions) (#103)
