# #195: pm2go dashboard: add-server dialog with a one-line agent install command

Status: done, merged (PR #207)
Branch: feat/add-server-install
PR: (set when opened)
Issue: https://github.com/rpsoftech/GolangServers/issues/195
Size: M | Lane: hub UI and backend | Needs first: #132, #167 (merged)
Hot files: hub/api.go (one line), hub/ui/index.html (one line), hub/ui/page-overview.js (header button), hub/accounts_test.go (role matrix row)

## Decisions

- 2026-12-01: embed a copy of packaging/install.sh in the hub with a sync test. Why: go:embed cannot reach ../packaging and moving the file would touch CI paths.
- 2026-12-01: no migration (keys reuse migration 10). Why: nothing new to store.
- 2026-12-01: the hub does not serve the binary; the script downloads the GitHub release. Why: a hub is not always the same OS and arch as its hosts.

## Log

- 2026-12-01: route, script flags, dialog, tests, docs done; checked in the browser and end to end with a fake release.

## Handoff

Coordinator: no migration used. Docs: new pm2go-add-server.md, README index row, small additions to operator guide, deploy guide, packaging, agent keys, lessons.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #195 add-server dialog with one-line install command.
