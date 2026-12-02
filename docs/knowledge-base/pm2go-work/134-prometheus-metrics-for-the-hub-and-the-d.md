# #134: Prometheus metrics for the hub and the daemon

Status: in progress
Branch: feat/prometheus-metrics
PR: (see the PR for branch feat/prometheus-metrics)
Issue: https://github.com/rpsoftech/GolangServers/issues/134
Size: M | Lane: hub+daemon | Needs first: none
Hot files: `hub/api.go`, `hub/server.go`

> The session working on #134 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: no new `metrics` token scope. `/metrics` accepts API tokens with effective role viewer or higher, refuses session cookies. Why: scope needs a schema change (`api_tokens.role_cap` CHECK) and the issue says no migration; migration numbers are contended.
- 2026-11-30: Prometheus writer and strict test parser are in `common/promtext.go` and `common/promparse.go`, not `hub/promtext.go`. Why: the daemon uses them and must not import `hub`.
- 2026-11-30: hub config keys `metrics_listen` and `metrics_listen_force`; daemon flag `--metrics-listen` (loopback or `unix:` only). Doc: `pm2go-metrics-endpoint.md` (not `pm2go-metrics.md`).
- 2026-11-30: alert evaluation is timed by `runEvaluate` in `hub/metrics_stats.go`, which replaces `engine.Run` in `hub/server.go`; `hub/alerts.go` is untouched (owned by #136 this wave).

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
