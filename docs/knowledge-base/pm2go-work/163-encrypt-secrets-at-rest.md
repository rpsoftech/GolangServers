# #163: Encrypt stored secrets at rest

Status: in review
Branch: feat/hub-secrets-at-rest
PR: https://github.com/rpsoftech/GolangServers/pull/181
Issue: https://github.com/rpsoftech/GolangServers/issues/163
Size: M | Lane: hub | Needs first: none (next free migration)
Hot files: `hub/migrations.go`, settings read and write

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: migration 15 `secret_meta` (key check). Why: reserved for this issue.
- 2026-11-30: encryption sits in `Store.GetSetting`/`PutSetting` for keys in `secretSettings` (`channels`, `ops`, `heartbeat_backup_url`). Why: alert, ops and backup code needed no edit. #136 and others: no change needed; a new secret setting is added to `secretSettings` (#135 OIDC secrets too).
- 2026-11-30: first run without a key generates `<home>/secret.key` (0600) and logs a warning; `PMGO_SECRET_KEY` / `PMGO_SECRET_KEY_FILE` override. Why: one-command start must keep working. Details in `pm2go-secrets.md`.
- 2026-11-30: backups never contain the key; restore checks it before changing anything; restore keeps the old home's `secret.key`. Why: an archive with its key would not be encrypted.
- 2026-11-30: tests run with a fixed `PMGO_SECRET_KEY` from `TestMain` (`hub/secretbox_test.go`). Why: restore tests into fresh homes need a key without a key file. Other sessions' hub tests inherit it.
- 2026-11-30: `rotate-secret-key` command (`hub/secret_cmd.go`). Why: required by the issue.

## Log

- 2026-11-30: implemented, docs written, hub tests with `-race` pass locally.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
