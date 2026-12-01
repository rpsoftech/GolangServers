# #198: Public read-only status page

Status: done, merged (PR #206)
Branch: feat/public-status-page
PR: (see PR list)
Issue: https://github.com/rpsoftech/GolangServers/issues/198
Size: M | Lane: hub backend and ui | Needs first: none
Hot files: hub/api.go (struct fields, one route line), hub/ui/index.html (one script tag), hub/ui/page-settings.js (one line)

## Decisions

- 2026-12-01: Settings stored as one JSON value in the `settings` table, migration 17 not used. Why: no per-row queries needed, and the config export can take the key as it is.
- 2026-12-01: Uptime from the `events` table, no new storage. Why: issue says use existing stored data.
- 2026-12-01: Own rate limiter and own CSP, frames denied. Why: public path outside `/api/`, see pm2go-status-page.md.
- 2026-12-01: No separate listener. Why: optional in the issue; a reverse proxy can expose only `/status`.

## Log

See the PR for what was run.

## Handoff

For #196 (config export): the settings key is `status_page` (type `StatusPageSettings`).

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #198 done once the PR merges.
