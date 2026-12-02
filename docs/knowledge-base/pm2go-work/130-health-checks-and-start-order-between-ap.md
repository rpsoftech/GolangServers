# #130: Health checks and start order between apps

Status: done
Branch: feat/health-checks
PR: https://github.com/rpsoftech/GolangServers/pull/157
Issue: https://github.com/rpsoftech/GolangServers/issues/130
Size: L | Lane: daemon+hub | Needs first: #129 (merge order)
Hot files: `daemon/proc.go`, `common/types.go`, `hub/alerts.go`

> The session working on #130 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: `depends_on` is enforced by a gate at the start of `Proc.loop` (not by the callers). Why: one place covers start, resurrect, boot, restart and reload; the callers only sort for stable ids and for the stop order.
- 2026-11-30: graph and cycle detection live in `common/health.go` (`StartOrder`), not `daemon/`. Why: the ecosystem loader and the CLI need the cycle error at load time and `common` cannot import `daemon`.
- 2026-11-30: no hub schema change and no new wire message: `Health` and `HealthDetail` ride in `ProcessInfo` inside the existing snapshot; the event type `health` reuses the events table.
- 2026-11-30: check fields are milliseconds (`interval`, `timeout`, `start_period`, `restart_window`, dependency `timeout`), like `kill_timeout`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: implemented daemon, common, hub alert and UI, tests; doc `pm2go-health.md`.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #130 health checks per app, `depends_on` start order, hub `proc_unhealthy` alert and health column
