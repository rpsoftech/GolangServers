# #96: Deployment tracking (git revision, deploy markers)

Status: done
Branch: feat/deployment-tracking
PR: https://github.com/rpsoftech/GolangServers/pull/118
Issue: https://github.com/rpsoftech/GolangServers/issues/96
Size: M | Lane: daemon+hub | Needs first: #89, #90
Hot files: `common/types.go`, `hub/registry.go`, UI charts

> The session working on #96 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: hub migration version 3 creates `deployments` and `deploy_baseline`. Why: reserved version; the baseline table keeps the last seen revision across hub restarts so a deploy during hub downtime is still detected.
- 2026-11-29: `ProcessInfo.Git *GitInfo` (`json:"git,omitempty"`) is new in `common/types.go`; `GitInfo` and `SanitizeRemote` live in new `common/gitinfo.go`. Why: keep the hot file edit to one field. The SDK and other sessions can ignore it.
- 2026-11-29: the hub sanitizes `Git` of every snapshot again on ingest (`cleanGit`). Why: agents are not trusted to strip credentials.
- 2026-11-29: a deployment also writes an `events` row of type `deploy`. Why: the issue asks for an alert-history style event and the server page already lists events. Log/event consumers must tolerate that type.
- 2026-11-29: new route `GET /api/deployments` is viewer (added to `routeMatrix`). Alert rule type `deployment` uses `window_s` as "stays active" time (default 60 s); the alert channels session (#100) only needs to treat it like any other rule.
- 2026-11-29: dirty ignores untracked files. Why: logs and build output next to the code would make every app dirty.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: implemented daemon collection, hub detection, API, alert rule, UI (chips, marks, lists). Verified: unit tests (temp git repos, fake snapshots, role matrix, fake-clock alert), manual run in the browser with a real hub, daemon and agent: two commits plus restarts gave two deployments, chips, 10 markers (2 on each of 5 host charts) and the lists; remote credentials were stripped.
- Docs: `docs/knowledge-base/pm2go-deployments.md`.
- CI: fixed a pre-existing race in `cli` `TestEndToEnd` (asserted `online` right after `start`, which returns while launching); it now polls up to 30 s. Both workflows green on the PR.


## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- `pm2go-status.md`: tick deployment tracking (#96) with git revision chips, deployments table, chart markers and the `deployment` alert rule.
