# #136: Alert acknowledge, runbook links, flapping detection

Status: in progress
Branch: feat/alert-ack-flapping
PR:
Issue: https://github.com/rpsoftech/GolangServers/issues/136
Size: M | Lane: hub | Needs first: none (migration 12 optional)
Hot files: `hub/alerts.go`, Alerts page

> The session working on #136 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: No migration. Hub migration version 12 is unused by this issue. Why: alert state lives in memory and is rebuilt on restart; the trail is `alert_history` rows (`acked`, `unacked`, `flapping`) and the audit log.
- 2026-11-30: Un-ack is `POST /api/alerts/{key}/unack`, not `DELETE .../ack`. Why: the Go router rejects the overlap with `DELETE /api/alerts/rules/{id}`.
- 2026-11-30: `Message` has new states `acknowledged` and `flapping` and fields `Runbook`, `Description`; `Engine.Ack(key, by, note, forS)` is the hook for the Telegram button (#169). Telegram quick actions are not in this change.
- 2026-11-30: New rule fields `description`, `runbook_url`, `flap_count`, `flap_window_s`, `flap_notify_critical`, all optional. Dashboard scripts: new `alert-ack.js` (one `<script>` line in `index.html`).

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: Implemented ack, runbook links, flapping, API, UI, tests, doc `pm2go-alert-ack.md`. Checked in the built-in browser against a local hub with a temp data dir and a scripted fake agent: Alerts page (ack dialog, acked row with note, runbook link, Un-ack button), server page alert block, rule editor fields.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
