# pm2go alerts: rules that match log text

Issue #197. Code: `hub/alerts_logpattern.go` (rule type, matcher, budget, masking), small hooks in `hub/alerts.go` (fields, validation, compile, dispatch), rule editor in `hub/ui/page-alerts.js`. Tests: `hub/alerts_logpattern_test.go`, `hub/uitest/pages.test.js`.

## What it does

Rule type `log_pattern` fires when log lines that contain a text, or match a regular expression, show up `count` times within `window_s`. Example: "connection refused" 5 times in 120 s. It uses the same engine as every other rule: levels, `duration_s` (sustained time), `repeat_s` reminders, resolved messages, silences, acknowledge, flapping, runbook link and channels. It reads the in-memory log ring (5000 lines per process, preloaded from `logs.db` after a restart, see `pm2go-log-search.md`), never the database, so it cannot slow ingest or search.

## Rule fields

Same JSON shape as every rule (also what config export writes). New optional fields are omitted when empty:

| Field | Meaning |
|-------|---------|
| `type` | `log_pattern` |
| `pattern` | the text or expression, required, at most 500 characters |
| `match_mode` | `contains` (default, plain text) or `regex` (RE2) |
| `ignore_case` | compare without regard to case (regex: adds `(?i)`) |
| `scope` | `process` (default, one alert per process), `namespace` (all processes of a namespace counted together, process label `namespace:<name>`), `host` (all processes of the server together, empty process label) |
| `count`, `window_s` | at least `count` matching lines within the last `window_s` seconds (`count` up to 100000, window up to 86400) |
| `duration_s` | the condition must hold this long before the alert fires |
| `stream` | `out`, `err` or empty for both |
| `server`, `process` | filters as for other rules; `process` narrows every scope |

## Safety

- **RE2 only.** Go's `regexp` runs in linear time, so a hostile or careless pattern cannot blow up. Backreferences and lookaround are rejected with a clear message. Pattern length limit 500 characters; only the first 4 KB of a line is tested.
- **Budget per rule.** A token bucket per rule allows 2000 line tests per second in all its targets together (burst: 2 seconds). Each line is tested once: the engine keeps a read position per (rule, server, process) in the ring and only reads lines newer than it, so cost follows the log rate, not the window size. Lines beyond the budget are skipped for good and the alert detail says so ("N lines were not checked: the rule reached its limit of 2000 lines per second"). Many rules do not share a budget, but each is bounded; a rule that matches nothing still costs only its tests.
- **Validation.** `Rule.Validate` returns clear errors (pattern required or too long, not a valid regular expression with RE2 note, unknown `match_mode` or `scope`, count/window out of range). The dashboard checks the same things before sending; the hub is the authority.
- **Sample line.** The alert detail shows the last matching line, cut to 200 bytes, control characters turned into spaces, and masked with `maskSecrets`: `key=value` pairs with a secret-like key (password, token, secret, api key, authorization, cookie, session id), bearer or basic tokens, passwords inside URLs and any 32-character run of letters, digits, `_` or `-`. There was no log redaction in the hub before this (the existing `redactAll` removes known channel secrets from errors), so this is new and best effort: apps should not log secrets (see `pm2go-log-search.md`). The same detail goes to history and channels.

## Behaviour notes

- Alert state is per target (`rule|server|label`). When the window slides past the last match the alert resolves after the usual 10 s.
- A rule that is edited starts from a clean read position; a deleted or idle rule's position is dropped after an hour.
- After a hub restart the ring is preloaded from `logs.db`, so lines from before the restart that are still inside the window count once.
- Offline hosts are not evaluated (the offline rule covers them), as for other process rules.
- No new migration: rules are stored as JSON in `alert_rules`.

## Tests

Fake log streams are written into the ring with the fake engine clock (`env.feed`, no sleeping): sustained time, reminder, resolved, silence (history row kept, nothing sent), no double counting of lines with equal timestamps, regex with ignore case and stream filter, scopes, budget exhaustion and refill, masking and sample length, validation table, a nested-quantifier regex that would hang a backtracking engine, rule JSON shape and reload.

## Not done

- No "test this pattern against recent lines" button.
- Host and namespace scope count lines of processes that are in the latest snapshot only.
- Matching is on the ring, so a window longer than the ring holds (5000 lines per process) sees only the newest 5000 lines of a very chatty process.
