# #196: export and import hub configuration

Status: done, merged (PR #208)
Branch: feat/config-export-import
PR:
Issue: https://github.com/rpsoftech/GolangServers/issues/196
Size: medium | Lane: hub backend, CLI, UI | Needs first: none
Hot files: hub/api.go (one route line), hub/server.go (one dispatch line), hub/ui/index.html and page-settings.js (one line each), README index

## Decisions

- 2026-12-01: no migration needed. Why: everything is read and written through existing tables and settings.
- 2026-12-01: rules travel as the `Rule` struct, no list of types. Why: rule types added by other issues must keep working.
- 2026-12-01: `hub_name` and heartbeat URL are not exported. Why: they belong to one hub.

## Log

- Format, plan and apply, API, CLI, Settings UI, tests and `pm2go-config-xfer.md` written.

## Handoff

- Behaviour and decisions: `docs/knowledge-base/pm2go-config-xfer.md`.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #196 export and import of the configuration: done when the PR merges. No migration used.
