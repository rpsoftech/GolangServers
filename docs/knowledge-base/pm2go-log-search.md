# pm2go hub: persistent log storage and search

Issue #101. Code: `hub/logstore.go` (store, writer, search, retention), `hub/logmigrations.go` (schema), `hub/api_logs.go` (HTTP), `hub/registry_logs.go` (ring preload), `hub/ui/page-logs.js` (Logs page). Tests: `hub/logstore_test.go`, `hub/logapi_test.go`, matrix entries in `hub/accounts_test.go`.

## Summary

Every log line an agent sends is copied into a SQLite database, `logs.db`, next to `hub.db`, and can be searched by server, process, time range, text and stream. The in-memory ring (5000 lines per process) stays: the live viewer and `log_errors` alert rules still read it, so they never wait on the database.

## Decisions

- **Separate file `<hub home>/logs.db`, not `hub.db`.** `hub.db` has one connection (`SetMaxOpenConns(1)`), so log inserts and searches would queue behind metric writes and alert queries and the reverse. A separate file also lets WAL, size limit and vacuum be tuned on their own, and "drop all logs" is `rm logs.db*` with the hub stopped. Cost: two files to back up, and the retention setting lives in `hub.db` (`settings` key `log_retention`) so that dropping `logs.db` does not lose it. `logs.db` has its own small migration list (`logMigrations`, own `schema_migrations` table), so its version numbers are independent of `hub.db`'s (migration 5 in `hub.db` was reserved for this issue and is not used).
- **FTS5 is available** in the bundled `modernc.org/sqlite` build (checked, including the `trigram` tokenizer), so there is no `LIKE` fallback. The index is `logs_fts` (external content on `logs`, kept in sync by triggers) with the **trigram** tokenizer: case-insensitive substring search (`timeo` finds `timeout`), no stemming. A trigram index cannot match fewer than 3 characters, so search terms shorter than 3 characters are checked with `instr(lower(line), ?)` on the other filtered rows instead. The index costs about 3 times the text size on disk.
- **Search is newest first with an id cursor.** Ids grow with insert order, `before_id` is stable while new lines arrive (offset paging is not). Time range filters on the agent's timestamp (`ts`).
- **Text query is never SQL and never an FTS expression.** `q` is split into words and `"quoted phrases"` (at most 8 terms, 500 characters); every term of 3 or more characters becomes one FTS5 string (`"` doubled), joined with `AND`, bound as one parameter. Inside an FTS5 string `NEAR(`, `AND`, `*`, `^`, `column:` and so on are plain text. All other filters are bound parameters. Tested with quotes, `%`, `_`, `*`, `NEAR(`, `OR`, SQL fragments and NUL bytes, in the store and through HTTP.
- **Issues link to their lines.** The writer stores `err` (1 when `IsErrorLine` matches) and `fp` (the issue fingerprint, `Fingerprint(line)`, only for error lines), so `fp=` returns exactly the lines of one issue. Computing both in the writer keeps the ingest path cheap. Issue rows that existed before this feature have no stored lines.
- **Logs can contain secrets** printed by the apps (tokens, passwords in URLs, personal data). Anyone with the `viewer` role can search them. Keep the retention short, do not log secrets, and note that deleting the database file is the only way to be sure nothing is left.

## Ingest

`Registry.OnLogs` keeps the ring, issue grouping and live subscribers as before and also calls `LogStore.Enqueue`, which never blocks:

1. **Per-process rate limit**: token bucket per `server|process`, default 500 lines/s with a burst of 2 seconds (`log_rate_per_sec` in `config.json`). Lines above it are dropped.
2. **Bounded queue** of 20000 lines. A full queue drops the new lines.
3. One **writer goroutine** commits a transaction every 500 ms or 1000 lines, with a prepared insert. Lines longer than 8 KB are cut on a rune boundary and end with ` …[truncated]`.

Drops are counted, never silent: `dropped_lines` (split into `dropped_rate_limited` and `dropped_queue_full`, per process in `dropped_by_process`) in `GET /api/logs/stats` and on the Logs page, a hub log line (at most one per 10 s), and a **marker line** stored in the process's own history (stream `hub`, text `[pm2go] lines dropped: 80 over the rate limit of 500 lines/s`). Dropped lines are still in the ring and the live viewer (ring and subscribers are fed before the limiter), only the stored history has the gap.

## Retention

Defaults: 3 days and 512 MB (`log_retention_days`, `log_max_mb` in `config.json`; an admin can change both on the Logs page or with `PUT /api/logs/retention`, the saved value wins over `config.json`). This is separate from `retention_days` for metrics. The pruner runs every minute and on every retention change:

- deletes lines older than the retention period, 5000 rows per statement;
- when the data is above the size limit it merges the text index (dead entries of deleted rows only leave the file after a merge), deletes the oldest rows down to 90% of the limit, merges again, runs `incremental_vacuum` (`auto_vacuum=INCREMENTAL` is set when the file is created) and truncates the WAL (`journal_size_limit` 4 MB).

The file can grow past the limit by what is ingested between two prune runs (at most 500 lines/s per process for one minute, a few MB per busy process) plus the WAL (a few MB). The soak test writes 8 to 12 times the limit (less under the race detector, where the SQLite build is about 20 times slower) and checks the database file stays below 1.5 times the limit after a prune and file plus WAL below 4 times at any point. A hub that already has a `logs.db` from a version without `auto_vacuum` keeps working but only shrinks the file by deleting it.

## HTTP API

| Route | Role | Notes |
|-------|------|-------|
| `GET /api/logs/search` | viewer | `server`, `proc`, `q`, `stream` (`out`, `err`, `hub`), `errors=1`, `fp`, `from`, `to` (unix ms), `before_id`, `limit` (default 200, max 1000). Returns `{lines, next_before_id, terms}`, newest first; `next_before_id` 0 = last page. `terms` is what the UI highlights |
| `GET /api/logs/context` | viewer | `id`, `n` (default 20, max 200): up to n lines of the same process before and after, oldest first |
| `GET /api/logs/stats` | viewer | rows, bytes, oldest line, drop counters, queue, sources (server/process pairs), retention |
| `PUT /api/logs/retention` | admin | `{days (1 to 3650), max_mb (16 to 102400)}`, audit `logs.retention` |
| `DELETE /api/logs` | admin | `server`, `proc`, `before` (unix ms), or `all=1`; with none of them it answers 400. Audit `logs.delete` with the row count |

`GET /api/logs/ws` (live) and `GET /api/servers/{name}/logs` (ring) are unchanged. Without a log store (tests) the new routes answer 503. Errors on bad parameters are 400; a search never returns a database error text.

## Restart

On start the hub opens `logs.db`, then `Registry.AttachLogStore` loads the newest 2000 stored lines of every process into its ring (marker lines are skipped), so the live viewer and `log_errors` rules are not empty. Lines that were queued but not yet written when the hub was killed (up to 500 ms) are lost; a clean stop writes them.

## Dashboard

`#/logs` ("Logs" in the nav, viewers and up): server and process pickers (from what is stored), time range (15m to 3d, all time, or custom from/to), text search with highlighted matches, stream filter, errors only, infinite scroll upward (older pages load as you reach the top), a context panel per line, "follow live" (a WebSocket for the picked server, filtered in the browser like the server filters) and "Jump to live" (resets the range, follows, scrolls down). The page keeps its filters in the hash (`#/logs?server=&proc=&q=&stream=&errors=1&range=&fp=`), so a search can be shared and the Issues page links each issue's `lines` to `fp=`. Admins also see "Retention…" and "Delete stored logs…" (scope: the picked server or process, or everything).

## Not done

- Log text alert rules (`log_pattern`, see `pm2go-log-pattern-alerts.md`) read the ring too.
- Alert rules do not fall back to `logs.db` after a restart (the preloaded ring covers it).
- No export, no regular-expression search, no saved searches.
- Search results cannot be sorted oldest first through the API (the UI reverses a page).
- A `\u0000`-heavy or binary line is stored as given.
