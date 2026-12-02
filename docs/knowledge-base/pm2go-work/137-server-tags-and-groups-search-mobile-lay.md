# #137: Server tags and groups, search, mobile layout, light theme, CSV export

Status: done
Branch: feat/dashboard-ux
PR: https://github.com/rpsoftech/GolangServers/pull/191
Issue: https://github.com/rpsoftech/GolangServers/issues/137
Size: L | Lane: hub UI | Needs first: #136 (merge order, migration 13)
Hot files: `hub/ui/*` (CSS and most pages)

> The session working on #137 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: migration 13 `server_labels` (group and comma-joined tags per server); routes `GET /api/tags`, `PUT`/`DELETE /api/servers/{name}/tags` in `hub/api_tags.go`. Why: issue 137.
- 2026-11-30: CSV export is `?format=csv` on the existing routes through `csvOr(json, csv)` in `api.go` (inside the role wrapper), handlers in `hub/api_export.go`, helpers in `hub/csv.go`. Other sessions adding an export reuse `csvStream` and `csvText`. Why: same filters and roles as the page data, few lines in the hot file.
- 2026-11-30: new UI scripts `theme.js` (loaded in head), `search.js`, `tags.js`; all colours are CSS variables in `style.css` (light palette is written twice, a test keeps both equal; a test fails on new colour literals). Chart code uses `C.blue` etc. (getters) and `cssVar()`. New pages: use variables only, and add text colour pairs to `uitest/dashboard.test.js`. Why: theme switch and contrast checks.
- 2026-11-30: header collapses below 1180 px (menu button). `shell()` in `core.js` builds the header, so pages need no change.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: backend, UI and docs written (`pm2go-dashboard-ux.md`). Browser check on a local hub with 6 fake agents: widths 360, 375, 768, 1440; light and dark; every nav page plus server, process and account pages had no horizontal page scroll; search, `/` `?` `t` keys, tag edit with validation, overview filter in the URL hash, alerts tag filter and all CSV links worked. Not checked: flame graph in light theme (no profile captured), the hub over HTTPS.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
