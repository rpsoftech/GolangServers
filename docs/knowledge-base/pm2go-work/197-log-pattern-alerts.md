# #197: pm2go alerts: rules that match log text patterns

Status: done, merged (PR #205)
Branch: feat/log-pattern-alerts
PR: (see GitHub)
Issue: https://github.com/rpsoftech/GolangServers/issues/197
Size: M | Lane: hub backend and UI | Needs first: none
Hot files: hub/alerts.go (fields, validation, compile, dispatch: additive), hub/ui/page-alerts.js

## Decisions

- 2026-12-01: new rule type `log_pattern` in new file `alerts_logpattern.go`, same JSON shape as other rules. Why: config export (#196) writes rules generically.
- 2026-12-01: read the ring with a per-(rule, server, process) cursor and a per-rule token bucket (2000 lines/s). Why: cost follows the log rate, not the window; a rule cannot slow the hub.
- 2026-12-01: no migration. Why: rules are JSON in `alert_rules`.
- 2026-12-01: new `maskSecrets` for the sample line. Why: no log redaction existed.

## Log

- 2026-12-01: implemented, tests and docs written.

## Handoff

No migration used. Doc: `pm2go-log-pattern-alerts.md`.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #197 log text alert rules: done when the PR merges.
