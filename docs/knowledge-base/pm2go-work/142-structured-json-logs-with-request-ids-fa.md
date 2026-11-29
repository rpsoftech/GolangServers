# #142: Structured JSON logs with request ids, fail-fast config, secrets off command lines, heartbeat (dead man switch), alert polish

Status: in review
Branch: feat/hub-ops-logging
PR: https://github.com/rpsoftech/GolangServers/pull/158
Issue: https://github.com/rpsoftech/GolangServers/issues/142
Size: L | Lane: hub | Needs first: #132 (merge order)
Hot files: `hub/server.go`, `hub/api.go`, `hub/config.go`, `cli/commands.go` (link)

> The session working on #142 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: `httpErr` now writes JSON `{"error","request_id"}`; every `http.Error` in the hub was replaced by it. Why: one error shape with the request id. New hub handlers must call `httpErr`, not `http.Error`.
- 2026-11-30: the backup ping stays with #133: its setting `heartbeat_backup_url` (backup settings) is the only backup monitor URL; #142 has no second one. Why: two settings with one name would clash.
- 2026-11-30: for #130: `Engine.LastTick()` is fed by one line in `Engine.Evaluate` (`alerts.go`). Alert messages carry `Message.Hub`.
- 2026-11-30: unknown keys in `config.json` are now an error (`LoadConfig` and `--check-config`). New config fields must be added to `Config` with a json tag, or the hub refuses to start with them.
- 2026-11-30: trust proxy with a non-loopback listener needs `PMGO_TRUST_PROXY_ACK=1` (set in the Dockerfile). Why: the check must not break the container image, where Caddy is the only client.
- 2026-11-30: no settings-table migration: the ops settings are one JSON value under the settings key `ops`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: claimed. New shared packages `utility/ops/{requestid,jsonlog,heartbeat,envcheck}`; hub wiring in `hub/logging.go`, `configcheck.go`, `ops_settings.go`, `heartbeat.go`, `api_ops.go`, `testalert.go`; CLI `link --key-file/--key-stdin` in `cli/secrets.go`. Behaviour doc: `pm2go-ops-logging.md`.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
