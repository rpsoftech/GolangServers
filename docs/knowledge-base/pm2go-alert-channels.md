# pm2go alert channels, silences and quiet hours

Issue #100. Code: `hub/channels.go` (`Message`, `Channel`, `Destination`, Slack, webhook, email senders, `QuietHours`), `hub/telegram.go` (Telegram sender, `FormatAlert`), `hub/notify.go` (`Dispatcher`, delivery records, migration of the old setting), `hub/silences.go`, `hub/api_channels.go` (routes), `hub/alerts.go` (engine uses both), migration 4 in `hub/migrations.go`, UI `ui/page-channels.js`, `ui/silences.js`, `ui/page-alerts.js`. Tests: `hub/channels_test.go`, plus the fake-clock engine tests in `hub/hub_test.go`.

## Channels

A **destination** is one configured channel instance: `{id, kind, name, enabled, min_level, quiet_hours?, ...kind fields}`. The list is stored as JSON in the `settings` table, key `channels`. `Channel.Send(ctx, Message)` formats and delivers one `Message{State, Level, Rule, Server, Process, Detail, Time}` (state `firing`, `resolved` or `test`).

| Kind | Fields | Delivery |
|------|--------|----------|
| `telegram` | `chat_id`, `bot_token` (secret) | Bot API `sendMessage`, HTML text from `FormatAlert` |
| `slack` | `url` (secret) | Incoming webhook, `mrkdwn` section block plus plain `text` fallback, `& < >` escaped |
| `webhook` | `url` (secret), `secret` (secret, optional) | JSON POST: `state, level, rule, server, process, detail, time` (RFC 3339), `time_ms`. With a secret, header `X-Pm2go-Signature: sha256=<hex HMAC-SHA256 of the raw body>` |
| `email` | `smtp_host`, `smtp_port`, `smtp_security` (`starttls` default 587, `tls` 465, `none` 25), `smtp_user`, `smtp_password` (secret), `from`, `to[]` | `net/smtp`, multipart plain and HTML, subject `[CRITICAL] rule - server/process` (`[RESOLVED]`, `[TEST]`), CR and LF stripped from the subject. PLAIN auth is refused by the Go client on a non-TLS connection to a non-local host |

A Telegram bot with several chats is now one destination per chat (each carries the token).

**Secrets are write-only.** The API returns `bot_token_set`, `url_set` (plus `url_host`), `secret_set`, `smtp_password_set`. On update a blank secret keeps the stored one; `clear_secret: true` removes the webhook signing secret; an empty `smtp_user` drops the SMTP password. Delivery errors are built without the request URL and with every secret (token, URL, URL path, signing secret, SMTP password) replaced by `***`, so neither the API, the audit log, the history nor the process log hold a secret (tested in `TestSecretsNeverAppearInResponsesAuditOrLogs`). Secrets are stored unencrypted in the hub database, like the Telegram token before.

## Routing

A rule has `destinations` (channel ids) and the old `chats` (Telegram chat ids). Both empty: every enabled destination. Otherwise the union: the listed ids plus Telegram destinations whose `chat_id` is in `chats`. Then each destination applies its own `min_level` (silently skipped below it) and quiet hours. Ids that no longer exist are ignored; deleting a channel does not edit rules. The rule editor ticks a channel for old rules that named its chat id and, on save, moves those chat ids into `destinations` (chat ids no channel covers are kept, so a rule never widens).

## Dispatcher

One queue and one worker per destination (a slow or failing channel never delays another; the worker exits when its queue is empty). Up to 256 messages queue per destination, then the message is dropped and recorded as `dropped`.

- **Rate limit**: minimum gap between two sends to one destination: Telegram 1.1 s, Slack 1 s, others none. The first message after a quiet period is not delayed.
- **Retries**: up to 4 attempts. Retried: network errors, HTTP 5xx and 429, SMTP 4xx and connection errors. Not retried: other 4xx, SMTP 5xx (bad login, rejected recipient). Backoff 2 s, 4 s, 8 s, or the `Retry-After` / Telegram `retry_after` the remote asked for. Timeouts: 10 s HTTP client, 15 s per attempt.
- **Results**: table `alert_deliveries(ts, history_id, destination_id, destination, kind, status, attempts, error)`, status `ok`, `failed`, `suppressed` (quiet hours) or `dropped`. `alert_history.notified` is now the **count of successful deliveries** for that row (old rows hold 0 or 1), `alert_history.notify_error` the last failure (`destination: message`), `alert_history.silenced` 1 when a silence held the transition. `GET /api/alerts/history` returns `notified` (bool), `notified_count`, `notify_error`, `silenced`; `GET /api/alerts/deliveries?history_id=&limit=` returns the rows; `GET /api/channels` shows each channel's `last_delivery`.
- **Test**: `POST /api/channels/{id}/test` sends one message right now, ignoring the queue, minimum level and quiet hours, and answers 502 with the (redacted) error if it fails. It is recorded like any delivery.

## Silences (maintenance windows)

Table `silences(ts_start, ts_end, matcher_server, matcher_process, matcher_rule, matcher_level, comment, created_by, created_at)`. A matcher is an exact value; empty or `*` matches everything (a silence with no matcher pauses all alerts). `matcher_rule` is the rule name. At most 90 days. Create with `ts_end` or `duration_s` (from `ts_start`, default now), so a silence can be scheduled.

While a silence matches, the engine still runs the state machine and `Active` shows the alert, but sends nothing: the first firing is written to the history once with `silenced=1` and left unsent; reminders are skipped; a resolved message is skipped when a silence matches at resolve time. When the silence ends (or is deleted) and the alert still fires and was never sent, the next engine pass sends it (prefixed "silence ended, still firing") and attaches the delivery to the same history row. An alert that resolved during the silence sends nothing. `DELETE /api/silences/{id}` removes the row (the audit log keeps who and what).

UI: Alerts page has a Silences list, a "Silence alerts" button and a "Silence" button on each active alert (prefilled, 1 hour); every page shows a banner while a silence is in effect (`silences.js` wraps `shell()`).

## Quiet hours

Per destination: `{tz, start "22:00", end "07:00", min_level}`. `tz` is an IANA name (the binary embeds `time/tzdata`, so it works on minimal images); `start > end` wraps midnight; start equal to end is rejected. Inside the window a message below `min_level` (default `critical`) is **not queued** and a `suppressed` delivery is recorded. The window is evaluated at the message time (`Message.Time`, the engine's clock).

## Migration

Migration 4 (`schemaV4`, `migrateTelegramToChannels`): adds the history columns, `silences` and `alert_deliveries`, and turns the `telegram` setting into destinations `telegram-<chat id>` (one per chat, same name, minimum level and token; `enabled` only when the old setting was enabled and had a token). The old `telegram` setting is left in place and never read again. Rules are not rewritten: `Rule.Chats` keeps matching by chat id. Nothing happens when `channels` already exists. Migration 3 is reserved for #96.

## API changes

Removed: `GET`/`PUT /api/settings/telegram`, `POST /api/settings/telegram/test` (use `/api/channels`). Added: see `pm2go-accounts.md` for roles. Audit actions: `channel.create|update|delete|test`, `silence.create|delete` (details hold names, kinds and flags, never secrets).

## Not done

- Email and Slack formatting is plain (no per-level colours, no links back to the dashboard).
- No digest or grouping: every alert is one message per destination.
- Secrets are not encrypted at rest (see `pm2go-assessment.md`).
- Quiet-hour and silence changes do not retroactively cancel messages already queued.
