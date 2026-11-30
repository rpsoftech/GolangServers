# pm2go hub backup and restore

Issue #133. Code: `servers/pm2go/hub/backup.go` (archive), `restore.go`, `backup_sched.go` (schedule, history, retention ladder, retry), `backup_alerts.go`, `api_backup.go`, `backup_cmd.go` (command line), `ui/backup.js` (Settings section). Practices behind it: `engineering-practices.md`, section Backups.

## What is in an archive

One `.tar.gz`, first entry `MANIFEST.json`, then:

| Path | Content |
|------|---------|
| `hub.db` | snapshot of the main SQLite database (`VACUUM INTO`) |
| `logs.db` | snapshot of the log database (left out with `--no-logs`) |
| `config.json` | admin bootstrap password, agent key, session secret, retention |
| `profiles/*` | stored pprof files (left out with `--no-profiles`) |
| `acme/*` | TLS certificate cache, when used |

`MANIFEST.json`: `format_version` (1), `created_at`, `pm2go_version`, `schemas` (highest applied migration per database) and `files` (path, size, sha256 of each).

Why `VACUUM INTO`: a plain copy of a SQLite database in WAL mode misses what is still in the `-wal` file and can be torn by a write during the copy. `VACUUM INTO` runs in one read transaction, so the snapshot is consistent while the hub keeps writing (WAL readers do not block the writer). It works through the pure-Go driver, no new dependency. Temporary snapshots are written next to the archive (not in `/tmp`, which is a 16 MB tmpfs in the hardened container).

The archive is written under a `.part` name, mode 0600, fsynced and renamed. Every backup is read back and verified (all checksums) before it counts as good.

**The archive holds secrets**: session secret, argon2id password hashes, alert channel tokens (encrypted with the hub secret key, which is not in the archive: `pm2go-secrets.md`), agent key hashes. Treat it like the database. The command prints a warning. Encryption (`--encrypt`, age-style) is not done: it needs a dependency decision (`go.mod` change releases every component). Encrypt archives outside pm2go (for example `age` or `gpg`) until then. A second bucket and incremental copies of `logs.db` and `profiles/` are also later.

## Command line

```sh
pm2go hub backup [--out FILE] [--no-logs] [--no-profiles]
pm2go hub restore FILE [--force]
```

`backup` works while the hub runs. Default file: `<hub home>/backups/pm2go-hub-<UTC time>-cli.tar.gz`, recorded in `backup_runs` (kind `cli`) and so shown in the dashboard and pruned by the ladder. A custom `--out` is not recorded unless the run fails.

`restore` order, nothing in the home directory changes before step 4:

1. Read the whole archive into a staging directory beside the home (`<home>.restore-<random>`; inside the home when its parent is not writable). Manifest first: format version must be 1, paths must be known top-level names without `..`, schema versions must not be newer than the binary supports, the hub must have a `hub.db` and `config.json`. Every file must be present with the listed size and sha256, nothing extra, gzip checksum valid. `PRAGMA integrity_check` runs on each database.
1b. When `hub.db` holds encrypted secrets, the key (`PMGO_SECRET_KEY`, `PMGO_SECRET_KEY_FILE` or `<home>/secret.key`) must be present and must match, otherwise restore stops with a clear error and changes nothing. The key file of the old home stays in the home after a restore.
2. Refuse when a hub appears to use the home: `hub.pid` updated in the last 90 s (the hub rewrites it every 30 s and removes it at a clean stop) or a listener on the address in the home's `config.json`. **`--force` never overrides this.** Stop the hub (after a crash wait 90 s or remove `hub.pid` once you checked).
3. Refuse when the home already holds a `hub.db` unless `--force`. `--force` only means "replace existing data".
4. Move the old home to `<home>.before-restore-<UTC time>` and rename the staging directory to the home. `backups/` is carried over into the new home. When the home cannot be renamed (a Docker volume mount point) the old files move into `<home>/before-restore-<time>/` and the new ones are renamed in one by one.

A tampered archive (changed byte, missing or extra file, wrong manifest version, newer schema) fails in step 1.

Docker (the image entrypoint is `pm2go hub`):

```sh
docker compose stop hub
docker compose run --rm --no-deps hub restore /data/backups/<file>.tar.gz --force
docker compose start hub
```

## Dashboard

Settings, section Backups (admin): last good backup and its age, a stale banner, the last runs with size and a Download link, "Back up now", and the schedule form. Routes (all admin; creating and changing need a browser session, not an API token):

| Route | Purpose |
|-------|---------|
| `GET /api/backups` | runs, settings, last good backup, stale flag |
| `POST /api/backups` | make a backup now (kind `manual`) |
| `PUT /api/backups/settings` | schedule, keep hours, max age, heartbeat URL |
| `GET /api/backups/{id}/download` | the archive; only files directly inside `<home>/backups` are served |

Archives live in `<home>/backups`, never in the web root (the UI is embedded). Create, settings change and download are written to the audit log. The heartbeat URL is checked with `heartbeat.Validate` (absolute http or https URL with a host), same as the ops settings, and is never returned by the API (`heartbeat_set` only) and never logged.

## Schedule, retention, run history

Settings (table `settings`, edited in the dashboard):

| Key | Default | Meaning |
|-----|---------|---------|
| `backup_schedule` | empty (off) | `daily HH:MM` (hub local time) or `every <duration>` (5 min to 168 h) |
| `backup_keep_hours` | 24 | keep every backup of the last N hours |
| `backup_max_age` | 36h | stale after this long without a good backup (at least 1 h) |
| `heartbeat_backup_url` | empty | GET after a verified backup, never after a failed one |
| `backup_schedule_since` | set automatically | reference time for staleness while no backup succeeded yet |

**Retention ladder** (`ladderKeep`, pure function, tested with fixed times): every backup of the last `backup_keep_hours`, the newest of each UTC day for 7 days, of each ISO week for 5 weeks, of each month for 12 months, of each year forever. The newest good backup is never deleted. Pruned runs stay in the history with status `pruned`; failed rows older than a year are removed.

**Run history**: table `backup_runs` (migration 14): `id, started_at, finished_at, kind (scheduled, catchup, manual, cli), status (running, ok, failed, gave_up, pruned), bytes, files, error, path, sha256`. A run left `running` by a crash is marked failed at the next start.

**Retry**: a failed scheduled run is retried after 1, 2, 4 and 8 minutes (each with ±20 % jitter), five tries in all. The fifth failure marks the run `gave_up`, writes a `backup_failed` event and the next scheduled run starts clean.

**Catch-up**: 30 s after start, with a schedule set, a stale hub makes a `catchup` run at once.

**Staleness**: when the last good backup (or, before the first one, the time the schedule was set) is older than `backup_max_age`, the hub writes a `backup_stale` event once per stale period and the dashboard shows a banner.

**Alerts**: two rule types, same state machine as every rule, hub wide (the server and process fields are ignored, the target is `hub`): `backup_stale` (threshold in hours, 0 means the setting) and `backup_failed` (the newest run gave up; clears with the next good run). Add them under Alerts, they are not seeded into existing installs. `backup_stale` is silent while no schedule is set and no good backup exists.

**Heartbeat**: `heartbeat_backup_url` is called with a plain GET (10 s timeout) after the archive is verified. #142 (`utility/ops/heartbeat`) is not merged yet; switch `httpPing` to it when it is.

## Design decisions

- Scheduler is a `Step(now)` function driven every 15 s, so tests use a fake clock and never sleep.
- One backup at a time (`TryLock`), also across scheduled and manual runs.
- `hub.pid` plus a port probe instead of a file lock: portable (no build tags), and works for a restore from a container that cannot see the hub's process table.
- The command line records runs in `hub.db` through `OpenStore`, which is safe while the hub runs (WAL, busy timeout) and refuses a database newer than the binary.

## Tests (`hub/backup_test.go`)

Concurrent writer then restore (every earlier row present, integrity check ok), tampering matrix (changed byte, stale checksum, missing, extra, `..` path, wrong format, newer schema, not an archive; existing data untouched, no leftovers), refusals (existing data, listener, fresh pid file), restore when the home cannot be renamed and when its parent is read only, retention ladder, scheduler with fake clock (rotation, heartbeat only after success, backoff, give up, event, catch-up, stale event), alert rules, settings validation, download only from `<home>/backups` and admin only (role matrix), and the round trip through a real hub instance (users, rule, deployment, log line, profile, backup through the API, wipe, restore, start, read it back over HTTP). The round trip runs in the normal `go test` of the hub package, so it runs on every PR touching the hub.

## Restore rehearsal on real infrastructure

Belongs to #106. Steps to rehearse on a clean host: take a backup of the production hub (`docker compose exec -T hub pm2go hub backup`), copy the archive off the host, on a second machine run `PMGO_HUB_HOME=/tmp/rehearsal pm2go hub restore FILE` (a fresh home needs no `--force`; the config's listen address is not probed because the home has none yet), start `PMGO_HUB_HOME=/tmp/rehearsal pm2go hub --listen 127.0.0.1:18080`, sign in with a restored user and check servers, rules, logs and profiles. Record date and result in `pm2go-work/106-*.md`.
