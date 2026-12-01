# #175: Dashboard Help link to the runbook and operator guide

Status: in review
Branch: feat/dashboard-help-link
PR: (see below)
Issue: https://github.com/rpsoftech/GolangServers/issues/175
Size: S | Lane: ui | Needs first: none
Hot files: hub/ui/help.js, hub/ui/index.html, hub/ui/core.js

## Decisions

- 2026-12-01: Constant GitHub URL, docs not embedded. Why: decided with the coordinator; keeps the binary small.
- 2026-12-01: One new line in `core.js` `shell()` (guarded by `typeof helpLink`) to place the link. Why: the top bar is built there.

## Log

Checked in the built-in browser on a fresh hub: desktop and 375 px, light and dark; link visible for the admin role, href, target and rel read back from the DOM. Not clicked through to GitHub (the page is on the integration branch, not yet on main).

## Handoff

None.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #175 done once the PR merges.
