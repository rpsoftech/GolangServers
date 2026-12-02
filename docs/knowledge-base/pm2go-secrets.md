# pm2go hub: stored secrets are encrypted at rest

Issue #163. Code: `servers/pm2go/hub/secretbox.go` (cipher, key lookup, key check, migration helper, rotation), `secret_cmd.go` (`rotate-secret-key`), hooks in `store.go` (`GetSetting`, `PutSetting`, `OpenStore`), `restore.go`, `configcheck.go`. Migration 15 (`secret_meta`). Tests: `hub/secretbox_test.go`.

## What is encrypted

Whole values of these rows of the `settings` table (the list is `secretSettings` in `secretbox.go`):

| Setting key | Holds |
|-------------|-------|
| `channels` | alert destinations: Telegram bot token, Slack and webhook URLs, webhook signing secret, SMTP password |
| `ops` | heartbeat URL (it carries a token) |
| `heartbeat_backup_url` | backup heartbeat URL |
| `oidc` | single sign-on settings including the client secret (`pm2go-sso.md`) |

Everything goes through `Store.GetSetting` and `Store.PutSetting`, so alert code and the settings pages did not change. To add a secret setting later, add its key to `secretSettings`; existing plain values are sealed at the next start.

Not covered, by design: `config.json` (admin bootstrap password, legacy agent key, session secret; it is a 0600 file in the hub home, and the first two are only bootstrap values), password and agent key hashes (already one-way hashes), process logs and profiles. The OIDC client secret (#135) lives in the sealed `oidc` setting.

## Format

Stored text: `enc:v1:` + base64url (no padding) of `nonce(12) | ciphertext+tag`. AES-256-GCM from the standard library, random nonce per write, the setting key is the additional data, so a value cannot be moved to another setting. A plain JSON value never starts with `e`, so the two are told apart without a flag. A plain value in a secret setting is still read (it only exists between an upgrade and the first start with a key).

## The key

32 random bytes written as 64 hex characters or base64. Make one with `openssl rand -hex 32`. Looked up in this order:

1. `PMGO_SECRET_KEY` (the key itself).
2. `PMGO_SECRET_KEY_FILE` (path of a file that holds it; a Docker or Kubernetes secret). A named file that cannot be read is an error, never a silent fallback.
3. `<hub home>/secret.key`.

A malformed key is a configuration problem: `pm2go hub --check-config` and the start report it. `--check-config` also reports a missing or wrong key for an existing database.

**Key check.** Migration 15 creates `secret_meta`, one row with a known text sealed with the key. At every start the hub opens it with the key it found. No key for a database that has the row: the hub refuses to start (`no key was found ... Set PMGO_SECRET_KEY ...`). Wrong key: refuses (`does not match this hub database (wrong key)`). It never starts with secrets it cannot read.

**Migration of existing values.** A migration has no access to the key, so `OpenStore` seals plain secret settings right after the migrations ran (one transaction, idempotent, also when migration 4 or an older backup produced plain values).

## Decision: first run without a key

The first-run flow must stay usable (`docker compose up`, container smoke tests, `agent key:` and `initial admin password` lines unchanged). So when there is no key anywhere and no `secret_meta` row, the hub **generates a key and writes `<home>/secret.key` with mode 0600** (created exclusively, never overwritten) and logs a loud `WARNING`: a hub backup does not contain this file, copy it apart from the backups. Requiring an explicit opt-in was rejected because it breaks the one-command start for the common single-host case; operators who want the key outside the data volume set `PMGO_SECRET_KEY` or `PMGO_SECRET_KEY_FILE` before the first start (then no file is created).

What this protects: a copied `hub.db`, a copied backup archive, a leaked database dump. What it does not: an attacker who reads the whole data directory (database and key file together) or the process environment. Keep the key off the volume that is backed up when that matters.

## Backups

The archive (#133) holds `hub.db` with sealed values and never the key file (`secret.key` is not in the archive list). So:

- Restore needs the key. `hub restore` checks the staged `hub.db` before touching anything: no key found gives `cannot restore: secret key: this hub database holds encrypted secrets but no key was found. ...`, a different key gives `... (wrong key)`, and the target stays as it was.
- Restoring into a fresh home: put the key in `PMGO_SECRET_KEY`, `PMGO_SECRET_KEY_FILE` or copy it to `<home>/secret.key` first.
- Restoring over an existing home keeps that home's `secret.key` in place (it is not moved to `before-restore`).
- The backup command prints the reminder to keep the key apart from the archives.
- A backup made before a rotation needs the old key. Keep the `secret.key.previous-<time>` file as long as such backups matter.

## Key rotation

```sh
pm2go hub rotate-secret-key [--new-key-file FILE]
```

Stop the hub first (same running check as `restore`). Needs the current key. Steps, in this order so a crash never loses secrets: write the new key to a side file (mode 0600, exclusive), re-encrypt every secret setting and the key check in one transaction, then move the side file into place. Key from a file: the old file becomes `secret.key.previous-<UTC time>`, the new one takes its name. Key from `PMGO_SECRET_KEY`: the new key is written to `<home>/secret.key.new` (or `--new-key-file`); set the variable to its content and start. The key is never printed. A wrong current key refuses and changes nothing. The audit log gets `secrets.rotate` with the count only.

If the process dies after the transaction but before the rename, the database holds the new key and `secret.key.new` holds it too: rename it over `secret.key`.

## The API never returns secrets

Unchanged rule, now tested for the new places too (`TestAPIOutputHoldsNoSecret`: channel tokens, URLs, signing secret, SMTP password, both heartbeat URLs; scanned over channels, ops, info, backups, audit, history, deliveries, rules, silences, users and agent keys for an admin and a viewer, plus a check that the stored rows are sealed). `TestSecretsNeverAppearInResponsesAuditOrLogs` (channels) still covers delivery errors and logs.

## Tests

Round trip, wrong key, tampered and moved values, key formats, secrets sealed in the database file, first run creates a 0600 key file and survives restart, missing, wrong and malformed key refuse with a clear error, `PMGO_SECRET_KEY_FILE`, migration of plain values, rotation (key file and environment), backup then restore with the key, restore without or with a wrong key, key file kept by restore, `--check-config` problems. The suite runs with a fixed `PMGO_SECRET_KEY` (`TestMain`) so no test home gets a key file; tests of the file path unset it.

## Not done

- `config.json` secrets are not encrypted (see above).
- No envelope scheme or external KMS: one key, rotated by command.
- Archive encryption (`--encrypt`) is still open (#133 notes).
