# pm2go alert acknowledge, runbook links and flapping detection

Issue #136. Code: `hub/alert_ack.go` (acknowledge, rule field validation, settings), `hub/flap.go` (flapping), `hub/alert_msg.go` (runbook URL validation and per-channel link formatting), `hub/api_ack.go` (routes), small hooks in `hub/alerts.go` (`apply`, `markSuppression`, `Rule`, `AlertState`), message states and formatting in `hub/channels.go` and `hub/telegram.go`. UI: `hub/ui/alert-ack.js` (row, dialog, helpers), `hub/ui/page-alerts.js`, `hub/ui/page-server.js`. Tests: `hub/alert_ack_test.go`, `hub/flap_test.go` (fake clock), `hub/uitest/pages.test.js`. Builds on [pm2go-alert-channels.md](pm2go-alert-channels.md); roles are in [pm2go-accounts.md](pm2go-accounts.md).

## Acknowledge

An operator (or admin) acknowledges a **firing** alert: "I am on it".

- `POST /api/alerts/{key}/ack` with `{"note": "...", "ack_for_s": 0}`. `key` is the `key` field of `GET /api/alerts/active` (`<rule id>|<server>|<process>`), URL-encoded. Role: operator. `ack_for_s` 0 means until the alert resolves, otherwise at most 30 days. The note is at most 500 characters. `404` when the alert is gone, `409` when it is still pending.
- `POST /api/alerts/{key}/unack` removes it (operator, `409` when it is not acknowledged). It is a POST because `DELETE /api/alerts/{key}/ack` would conflict with `DELETE /api/alerts/rules/{id}` in the Go 1.22 router.
- While acknowledged: reminders (`repeat_s`) stop, the alert stays in the Active list as firing with `acked`, `acked_by`, `ack_note`, `acked_at`, `ack_until`, and it still resolves normally (the resolved message follows the rule's `notify_resolved`). Resolving drops the acknowledgement with the alert; a later firing of the same rule is a new, unacknowledged alert.
- When `ack_for_s` runs out the acknowledgement ends and reminders resume (a reminder that is due goes out on the next pass).
- Acknowledging again updates the note and expiry; it does not repeat the channel message.
- **Channel message**: the first acknowledgement sends one "acknowledged by X: note" message to the rule's channels, through the normal dispatcher (minimum level, quiet hours) and only when the alert had been announced before. It is skipped while a silence matches, for alerts covered by a higher level and for flapping alerts. Admin switch: `PUT /api/alerts/workflow {"ack_notify": false}` (stored in the settings table, key `alert_workflow`; default on; `GET /api/alerts/workflow` for everyone signed in).
- **Trail**: audit actions `alert.ack` (target key, rule, server, note, `for_s`), `alert.unack`, `alert.workflow.update`; failed attempts are audited with `rejected: <reason>`. Alert history gets rows with state `acked` (message holds who and the note, the delivery attaches to it) and `unacked`.
- **State is in memory.** The alert state machine itself lives in memory and a hub restart rebuilds it, so the acknowledgement is not stored in a table. No migration is needed; hub migration version 12 stays unused by this feature.

## Runbook links and description

Rule fields `description` (at most 500 characters) and `runbook_url`. Both optional and omitted from the stored JSON when empty, so existing rules are untouched. Only an admin can set them (rule edits are admin).

`runbook_url` must be an absolute `http://` or `https://` URL with a host, at most 2000 characters, no credentials, no whitespace or control characters and none of `< > " ' `` ` `` (percent-encode them). `javascript:`, `data:`, `file:`, relative links and every other scheme are rejected with `400`. Every formatter validates again before it writes a link, so a bad stored value is dropped, never rendered.

| Channel | Output |
|---------|--------|
| Telegram | description line (HTML-escaped) and `<a href="...">Runbook</a>` (URL attribute-escaped) |
| Slack | description (`& < >` escaped) and `<url|Runbook>` (`|`, `<`, `>`, `&` percent-encoded in the URL) |
| Email | plain part: description and `Runbook: <url>`; HTML part: escaped description and link |
| Webhook | extra JSON fields `runbook_url` and `description`, only when set (payload unchanged otherwise) |

The dashboard shows both in the Active list and the rules table; the link opens with `rel="noopener noreferrer"` and is only built for http(s) URLs (`safeHref`).

## Flapping detection

A rule and target pair that fires and resolves **more than `flap_count` times within `flap_window_s`** is flapping. Defaults: 4 and 1800 s. `flap_count: -1` turns detection off for the rule; `0` means the default. Only completed cycles count (the resolve of an alert that fired); pending alerts that never fired do not.

- The resolve that tips the count over sends **one "flapping" message** instead of the resolved message (subject to silences and channel rules). The firing messages of all earlier cycles were sent normally, so the first firings are never lost.
- While flapping, firing and resolved messages for that pair are **held**. The alert stays in the Active list with `flapping: true`, and `GET /api/alerts/flapping` lists flapping pairs even while they are resolved at the moment. The Alerts page shows a badge and a list.
- **Critical rules** send one reminder per hour while flapping and firing ("still flapping (N cycles in 30m): ..."), unless `flap_notify_critical` is false (default on). An acknowledgement or a silence stops these reminders too.
- **Quiet exit**: after a whole window without a fire or resolve event (a long outage counts as stable) the pair stops flapping. If the alert is still firing, the held firing message goes out now ("no longer flapping, still firing: ..."), and resolved messages work again. No message is sent when it is already resolved.
- Editing or deleting the rule resets its flapping state. The flapping state is in memory, like the alert state.

## Not done

- **Telegram inline "Ack" button** (item 4 of the issue) is not part of this change. It needs the Bot API webhook route, a secret path token and the callback handling; that is issue #169. `Message` and `Engine.Ack` are the hooks it will use.
- Acknowledgement is not stored across a hub restart (the alerts are not either).
- Ack and flapping settings of the whole hub are only the `ack_notify` switch; there is no UI for per-hub flapping defaults.
