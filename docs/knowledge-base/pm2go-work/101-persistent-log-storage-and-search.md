# #101: Persistent log storage and search

Status: in review
Branch: feat/hub-log-search
PR: (set when opened)
Issue: https://github.com/rpsoftech/GolangServers/issues/101
Size: L | Lane: hub | Needs first: #89, #90
Hot files: `hub/registry.go`, `hub/api.go`, UI

> The session working on #101 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: logs live in a separate file `<hub home>/logs.db` with its own migration list (`hub/logmigrations.go`, own `schema_migrations`). `hub.db` migration version 5 is NOT used by #101 (free again). Why: `hub.db` has a single connection, log writes and searches would block metrics and alerts; the file can be dropped or tuned alone.
- 2026-11-29: FTS5 with the `trigram` tokenizer works in the bundled modernc build; no LIKE fallback. Terms under 3 characters use `instr()`.
- 2026-11-29: `Registry.OnLogs` calls `LogStore.Enqueue` first (never blocks, counted drops); the ring, issues and subscribers are unchanged. `Registry` has a new field `logs` set by `AttachLogStore` (new file `hub/registry_logs.go`, also preloads rings). `API` has a new field `logdb` (the name `logs` is the handler method).
- 2026-11-29: retention defaults 3 days and 512 MB; `Config` gets `log_retention_days`, `log_max_mb`, `log_rate_per_sec` (all optional); the admin setting is stored in `hub.db` `settings` key `log_retention` and wins over `config.json`.
- 2026-11-29: new routes (api.go): `GET /api/logs/search|context|stats` viewer, `PUT /api/logs/retention` and `DELETE /api/logs` admin; audit actions `logs.retention`, `logs.delete`. All are in `routeMatrix`.
- 2026-11-29: `core.js` `route()` now ignores a `?query` part of the hash and `hashQuery()` reads it (used by `#/logs?...`). `page-issues.js` got a "Lines" column linking to `#/logs?...&fp=`.
- For #103 / #96 sessions: nothing to do. If you add log-like messages, send them as `common.LogLine` through `OnLogs` and they are stored.
- Not changed: browsers may keep an old `*.js` after a hub upgrade (static files have no cache headers). Worth a `Cache-Control: no-cache` in `secureHeaders` in a separate change.

## Log

- 2026-11-29: implemented store, writer, search, retention, API, ring preload, Logs page. Verified in a browser (pickers, range, text/phrase search with highlight, `%` and `<b>` text, errors only, load older on scroll, follow live without duplicates, context panel, hub restart keeps lines and refills the ring, admin buttons shown). Tests: store (filters, pagination of 2500 lines in 7 pages, injection strings, context, fingerprint, truncation, stalled writer with counted drops, 5k lines/s for 3 s, per-process rate limit with fake clock, age and size retention soak, delete, restart and ring preload), HTTP (search, context, stats, role split, retention and delete with audit, 503 without store) and the role matrix.
- Race detector: the SQLite build is about 20 times slower, so the 5k lines/s and soak tests shrink under `-race` (`race_on_test.go`); the whole hub package takes about 50 s with `-race`.
- Not verified: soak with the real one-minute pruner tick (tests call `Prune` directly); Windows and macOS runtime (vet only).

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Persistent log storage and search (#101) done: SQLite `logs.db` with FTS5 (trigram), batching writer with backpressure and per-process rate limit, retention by days and size, search and context API, ring preload on restart, Logs page, issue to lines links. Open follow-ups: alert rules read the ring only, no export or regex search.
- In `pm2go.md` and the dev guide "Known gaps": "Hub restart loses the live log ring" is fixed (ring is preloaded from `logs.db`); `Registry.OnLogs` still holds the registry lock while fanning out (unchanged).
