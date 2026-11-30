# #169: Telegram inline buttons (acknowledge, silence, restart)

Status: done
Branch: feat/telegram-buttons
PR: https://github.com/rpsoftech/GolangServers/pull/189
Issue: https://github.com/rpsoftech/GolangServers/issues/169
Size: M | Lane: hub | Needs first: #136
Hot files: `hub/alerts.go`, new `hub/telegram_bot.go`

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: long polling (`getUpdates`), not a webhook. Why: no public route, secret path or CSRF/rate-limit exemption needed; works behind NAT.
- 2026-11-30: the bot reuses the bot token of a Telegram channel; no new secret and no migration. Why: channel secrets are already in the secret box.
- 2026-11-30: keyboards and used-button flags live in memory. Why: the alert state is in memory too; expiry after restart is the safe side.

## Log

- 2026-11-30: implemented `hub/telegram_bot.go`, settings API, fake Bot API tests, doc `pm2go-telegram-bot.md`.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #169 Telegram inline buttons: done (API-only settings, no dashboard page).
