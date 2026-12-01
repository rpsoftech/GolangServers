# pm2go hub: export and import of the configuration

Issue #196. Code: `servers/pm2go/hub/config_xfer.go` (export, plan, apply), `config_xfer_parse.go` (JSON and YAML reading, line numbers), `config_xfer_secrets.go` (placeholders, sealed block), `config_xfer_cmd.go` (CLI), `api_config.go` (routes), `ui/config-xfer.js` (Settings page). Tests: `hub/config_xfer_test.go`, `hub/uitest/config-xfer.test.js`. No migration, no new dependency.

Use case: staging and production hubs share one rule set. Export on one hub, check and import on the other.

## What is in the file

One document, JSON or YAML (import tells them apart; a file that starts with `{` is JSON):

| Key | Content | Identity on import |
|-----|---------|--------------------|
| `format` | always `pm2go-config` | |
| `version` | `1`. A newer version is refused ("update this hub first"); a missing one too | |
| `exported_at`, `hub` | information only, ignored on import | |
| `rules` | alert rules, the `Rule` struct without `id` | `name` (must be unique in the file) |
| `channels` | alert channels with their ids, secrets as placeholders | `id` (rules refer to channels by id, so ids are kept) |
| `silences` | silences that have not ended | matchers plus start and end |
| `labels` | server group and tags (`server`, `group`, `tags`) | `server` |
| `settings` | a fixed list, see below | the key |
| `sealed` | the sealed secrets, only when a passphrase was given | |

A section that is absent from the file is not touched by an import. A section that is present but empty removes everything in it in replace mode.

**Rules are generic.** Export writes the `Rule` struct as it is (zero values left out) and import decodes into the same struct, strictly, then runs `Rule.Validate`. There is no list of rule types in the export code, so a rule type or field added later (the `log_pattern` rule type of #197 is covered and tested; new fields) is carried without a change here. A hub that does not know a field or type reports it as an error with its line instead of dropping it.

**Settings in the file** (`settingSpecs` in `config_xfer.go`): `host_metrics`, `log_retention`, `alert_workflow`, `telegram_bot`, `status_page` (public status page, no secrets), `oidc` (the client secret is a placeholder), `ops` (only `heartbeat_interval` and `heartbeat_when`; `hub_name` and `heartbeat_url` belong to one hub and are never exported or overwritten; a file that holds them is an error), `backup_schedule`, `backup_keep_hours`, `backup_max_age`. Not exported: the backup heartbeat URL, the legacy agent key switch, accounts, sessions, agent keys, API tokens, history, logs. To carry another setting, add a `settingSpec` (strict type, optional check, its secret fields).

## Secrets

Never in clear in an export. Secret fields (`bot_token`, `url`, `secret`, `smtp_password` of a channel, `client_secret` of `oidc`) hold the text `<secret>`. Two ways to bring the values over:

1. **Sealed.** Export with a passphrase (at least 8 characters): the values go into the `sealed` block, AES-256-GCM with a key from PBKDF2-HMAC-SHA256 (300000 rounds, random salt, rounds stored in the block, capped at 5 million on import). Import with the same passphrase restores them. A wrong passphrase is an error and changes nothing.
2. **Typed again.** Without a passphrase, import fills a placeholder from the secrets given with the import, else keeps the value this hub already has for the same channel, else fails and lists the missing keys (`channels/<id>/<field>`, `settings/oidc/client_secret`). The dashboard shows an input for each missing key; the CLI takes `--secret KEY=VALUE`, `--secrets-file` or `--ask`.

Order when filling a placeholder: given with the import, then sealed, then this hub's own value. A real value in a hand-edited file is accepted (admins only) and is stored sealed like any secret setting. The audit log and the plan never hold secret values (the plan lists field names only).

The passphrase protects the file only as much as it is strong: keep it apart from the file.

## Import: validate, dry run, apply

1. The whole file is read and every problem is collected before anything is decided: syntax (JSON and YAML, with the line), unknown fields at any level, wrong types, `Rule.Validate` and `Destination.Validate` messages, duplicate names or ids, rules that name a channel that is neither in the file nor on the hub, labels, silences, settings checks. Each error has a **path** (`rules[3].level`, `settings.host_metrics.interval_s`) and the **line** of that path (the nearest parent when the exact node is not found).
2. The plan lists adds, updates (with the names of the fields that differ, never values) and removes, plus counts of unchanged items. `dry_run` stops here. Silences that already ended are skipped with a warning.
3. Apply runs **one SQLite transaction** for rules, channels, settings, silences and labels. Any failure rolls back everything. After the commit the running hub reloads the rules (state of changed rules is dropped, like an edit in the dashboard), the channel list and the log retention. Imports are serialised.

Modes: `merge` (default) adds and updates and never removes. `replace` also removes rules, channels, silences and labels of the present sections that the file does not list.

An existing channel cannot change its kind. Channel ids and rule names are the keys, so renaming a rule in the file is an add plus (in replace mode) a remove.

## Access, audit, CLI

- Routes, admin only (also with an admin API token): `POST /api/config/export` (body `{format, passphrase}`; POST so the passphrase is not in a URL or access log) and `POST /api/config/import` (body `{data, mode, dry_run, passphrase, secrets}`). A file with problems answers 200 with the list in `errors` and `applied: false`.
- Audit: `config.export` (detail says placeholders or sealed), `config.import` and `config.import.preview` (dry run), with the counts per section, or the first error. Never secret values.
- CLI on the hub home of this machine: `pm2go hub export [--out FILE] [--format json|yaml] [--include-secrets --passphrase-file F]` and `pm2go hub import FILE [--dry-run] [--mode merge|replace] [--passphrase-file F] [--secret KEY=VALUE] [--secrets-file F] [--ask]`. Export is read only and works while the hub runs. A real import writes the database file, so it refuses while a hub runs there (same check as `restore`); use `--dry-run`, or import from the dashboard into the running hub. The CLI audit user is `cli`.
- Dashboard: Settings, "Export and import" (admins): export button with format and passphrase, import with a file chooser, "Check file" (dry run, diff), "Apply".

## Decisions

- One generic rule format instead of a per-type schema, so rule types added by other work are covered. Strictness comes from the struct (unknown field = error), not from a list.
- Rule identity is the name, channel identity the id: rules point at channel ids, and keeping ids makes a round trip exact.
- Local settings (hub name, heartbeat URL) are never overwritten: a staging file must not rename production or point its dead man's switch somewhere else.
- No new dependency: YAML uses the module already in `go.mod` (`go.yaml.in/yaml/v3`), PBKDF2 is a short function on the standard library.
- Not done: partial import (choose sections in the dashboard; remove a section from the file instead), importing users and agent keys, a CLI mode against a running hub over HTTP.
