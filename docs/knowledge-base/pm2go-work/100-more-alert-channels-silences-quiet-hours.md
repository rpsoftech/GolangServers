# #100: More alert channels, silences, quiet hours

Status: in review
Branch: feat/alert-channels
PR: (see GitHub, base feat/pm2go-process-manager)
Issue: https://github.com/rpsoftech/GolangServers/issues/100
Size: L | Lane: hub | Needs first: #89, #90
Hot files: `hub/alerts.go`, `hub/telegram.go`, `hub/api.go`

> The session working on #100 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: Migration version 4 is used (3 stays reserved for #96, 5 for #101, 6 for #103). It adds `alert_history.notify_error` and `.silenced`, tables `silences` and `alert_deliveries`, and migrates the `telegram` setting to the `channels` setting.
- 2026-11-29: `Notifier` is now `Dispatcher` (`type Notifier = Dispatcher` and `NewNotifier` stay so other sessions' tests compile). `Dispatcher.Notify(Message, Route)` replaces `Notify(level, text, chatIDs)`. `Engine.record` now returns the history row id and takes a `silenced` flag; `AlertState` gained `histID` and `silRec`. `Rule` gained `Destinations []string`. `Engine.observe` and rule types are untouched.
- 2026-11-29: `PUT /api/settings/telegram`, `GET /api/settings/telegram` and `.../test` are removed. Use `/api/channels`. Why: a single Telegram setting cannot express several channel kinds; keeping both would give two sources of truth.
- 2026-11-29: `alert_history.notified` counts successful deliveries (was 0 or 1), filled in asynchronously by the dispatcher. Tests that read it right after `Evaluate` must wait for `Dispatcher.Pending() == 0` (`env.idle(t)` in `hub_test.go`).
- 2026-11-29: New route files must be added to the list read by `TestRouteMatrixCoversEveryRoute` (it now reads `api.go` and `api_channels.go`). Other sessions that add a routes file do the same.
- 2026-11-29: `silences.js` wraps the global `shell()` from `core.js` to show the silence banner on every page without editing `core.js`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: Implemented channels (Telegram, Slack, webhook with HMAC, SMTP with plain/STARTTLS/TLS), dispatcher, silences, quiet hours, migration 4, API, UI (Channels page, silences on Alerts page, banner). Tests against in-process fake Telegram, Slack and webhook servers, a fake SMTP server (plain, STARTTLS and implicit TLS), migration, silence expiry, quiet hours with time zones, a secrets-never-leak test over responses, audit and log. UI checked in the in-app browser (create webhook channel, test message with signature received, silence and banner, rule editor). Docs: `docs/knowledge-base/pm2go-alert-channels.md`.
- Not verified: real Slack, real SMTP server, real Telegram.


## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Alerts: "Telegram sender with per-chat minimum level, rate limit, retry" is now part of the dispatcher (still not tested against real Telegram).
- Any status-doc box for "more alert channels", "silences" and "quiet hours" (#100).
