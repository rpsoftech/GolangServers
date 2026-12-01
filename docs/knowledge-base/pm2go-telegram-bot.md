# pm2go Telegram inline buttons (acknowledge, silence, restart)

Issue #169. Code: `hub/telegram_bot.go` (keyboards, polling, press handling, settings), `hub/api_telegram_bot.go` (settings routes), small hooks in `hub/telegram.go` (adds `reply_markup`), `hub/channels.go` (`Message.AlertKey`), `hub/notify.go` (`Dispatcher.buttons`), `hub/alerts.go` (sets the alert key on firing messages), `hub/server.go` (starts the poller). Tests: `hub/telegram_bot_test.go` (fake Bot API server, fake clock). Builds on [pm2go-alert-ack.md](pm2go-alert-ack.md) (acknowledge), [pm2go-alert-channels.md](pm2go-alert-channels.md) (channels, silences) and [pm2go-accounts.md](pm2go-accounts.md) (roles, audit).

## What the operator sees

Firing alert messages that go to the bot's Telegram channel carry one row of buttons: **Acknowledge**, **Silence 1 h** and, when the alert is about a process, **Restart**. Resolved, acknowledged and flapping messages have no buttons. After a successful press the pressed button disappears from the message and the presser sees a short pop-up answer.

## How it works

- **Long polling, no webhook.** The hub calls `getUpdates` (25 s long poll, `allowed_updates: ["callback_query"]`) with the bot token of the chosen channel. No public route, no secret path, no TLS requirement; it works behind NAT. While the bot is off the loop only re-reads the settings every 5 s. Errors back off from 2 s to 1 min and are logged once (then every 20th time), with the token removed. Do not run a webhook for the same bot: Telegram refuses `getUpdates` while a webhook is set.
- **One bot token, not a new secret.** The bot uses the `bot_token` of an existing Telegram channel (setting `destination_id`). Channel secrets are already encrypted by the secret box ([pm2go-secrets.md](pm2go-secrets.md)), so the `telegram_bot` setting holds no secret: only `enabled`, `destination_id`, `ttl_seconds` and the user mapping.
- **Keyboards are remembered in memory.** Each message gets a random 16-hex id; `callback_data` is `<id>:<a|s|r>` (18 bytes, the Telegram limit is 64). The hub stores the alert key, rule, server, process, chat and expiry under that id (at most 4096 keyboards, expired ones and then the oldest are dropped). A hub restart forgets them: older buttons answer "expired". The alert state itself is in memory too, so nothing is lost that was not lost already.
- **Offset.** Each handled update advances the `getUpdates` offset, so Telegram does not deliver it again.

## Who may press (checked in this order, every press)

1. The Telegram user id must be in the mapping (`users`: `telegram_id` to hub `username`). Unknown user: refused, audited as `telegram.denied`.
2. The mapped hub account must exist and be enabled. The **role is read from the account at every press**, so a demotion or disable takes effect at once.
3. The callback data must parse and the keyboard must be known and **not expired** (`ttl_seconds`, default 6 h, 60 s to 7 days). Expired: refused, "use the dashboard".
4. The press must come from the **chat of the bot's channel** (`chat_id`). A message forwarded elsewhere does nothing.
5. **Role per action**: acknowledge and silence need `operator`, restart needs `admin` (same as the dashboard).
6. **Replay**: every button works once per message. A second press answers "Already done." and is audited as a failure. A press that failed (for example the agent was offline) does not use the button, so it can be retried. Presses are serialised under one lock, so a double tap cannot run an action twice.

## Actions

| Button | Effect |
|--------|--------|
| Acknowledge | `Engine.Ack` with `by = "<user> (telegram)"`, note "via Telegram button", until resolved. Same channel message and history rows as the dashboard. |
| Silence 1 h | Creates a silence of one hour for the rule name, server and process of the alert (any level), created by the hub user. |
| Restart | `restart` command for the process on its server (same path as `POST /api/servers/{name}/command`). |

## Audit

Every press writes one audit row: user = hub username (empty for an unknown Telegram user), ip = `telegram`, target `<server> / <process>`, detail ends with `(telegram user <id>)`. Actions: `telegram.ack`, `telegram.silence`, `telegram.restart` (success, `failed: ...`, `replay: ...`, `expired`, `denied: requires <role>`, `press from another chat`), `telegram.denied` (unknown user, disabled account, bad data) and `telegram.bot.update` for settings changes.
Locking: `b.mu` guards `groups`, `used` and `busy` only and is never held across the agent command or a Telegram HTTP call, so `Keyboard` (alert delivery) is not stalled by a slow press. A press validates and marks the action `busy` under the lock (`claim`), runs it unlocked, then re-locks to set `used` on success or clear `busy` on failure. A second press of an action that is `busy` or `used` gets "Already done." and runs nothing. Tests: `TestBotKeyboardNotBlockedBySlowAction`, `TestBotSimultaneousPressesRunActionOnce`, `TestBotFailedActionClearsInFlightMark`.

## Settings API (admin only)

- `GET /api/telegram-bot` returns `{"enabled", "destination_id", "ttl_seconds", "users": [{"telegram_id", "username"}]}`.
- `PUT /api/telegram-bot` with the same shape. Validation: `destination_id` must be a Telegram channel, each `username` an existing hub account, `telegram_id` non-zero and unique, `ttl_seconds` 0 or 60 to 604800. Changes take effect on the next poll and the next message; no restart.
- There is no dashboard page for it yet. Find your Telegram id by sending a message to `@userinfobot` or reading `from.id` in a `getUpdates` result.

Example:

```
curl -X PUT -H "Authorization: Bearer $TOKEN" -d '{"enabled":true,"destination_id":"<channel id>","users":[{"telegram_id":123456,"username":"alice"}]}' https://hub/api/telegram-bot
```

## Tests

`hub/telegram_bot_test.go` runs a fake Bot API (`httptest`) that records every call and serves queued callback updates. It covers: keyboard only for firing messages of the bot's channel, callback data length, ack with audit and button removal, replay, role per action (viewer, operator, admin), retry after a failed restart, silence length and match, unknown and demoted or disabled users, expiry with a fake clock, press from another chat, bad data, offset confirmation, off switch, the run loop start and stop, token never in errors, settings validation, bounded memory. No test depends on real timing.

## Not done

- No dashboard page for the settings (API only).
- No webhook mode; long polling only.
- Keyboards are not stored across a hub restart (buttons of earlier messages expire).
- Telegram groups with several bots or topics are not specially handled; one channel is the bot's channel.
