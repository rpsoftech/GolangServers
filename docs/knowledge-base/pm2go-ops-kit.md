# pm2go ops kit

The `ops-kit/` directory holds the scripts and units that run the pm2go hub (and any other compose stack) safely on a host: update with backup and rollback, staging auto-update, a host watchdog, and the tests for all of it. Operator how-to, variables and the rehearsal on a clean machine are in `ops-kit/README.md`; this file records what is in it and why. Deployment of the hub itself: `pm2go-deploy.md`.

## Contents

| Path | Purpose |
|------|---------|
| `ops-kit/deploy/update.sh` | generic update engine (settings through `OPSKIT_*`) |
| `servers/pm2go/deploy/update.sh` | pm2go wrapper that sets the defaults (service `hub`, `PM2GO_IMAGE`, `PM2GO_IMAGE_TAG`, `/healthz`) |
| `servers/pm2go/deploy/docker-compose.hardened.yml` | hardening overlay |
| `ops-kit/systemd/` | `pm2go-hub-update.{service,timer}`, `opskit-watchdog.{service,timer}`, `install.sh` |
| `ops-kit/watchdog/` | `watchdog.sh`, `watchdog.env.example` |
| `ops-kit/tests/` | `run.sh`, `lib.sh`, `test_*.sh`, `fakes/`, `check-no-latest.sh`, `smoke-hardened.sh` |
| `.github/workflows/ops-kit.yml` | CI: shellcheck, shell tests with sh, dash and bash, no-`:latest` check, `docker compose config`, hardened smoke test |

Nothing under `ops-kit/` is imported by Go code and the paths are not in the release workflow's component list, so changing the kit does not release any component. `.github/workflows/pm2go-image.yml` also runs for `servers/pm2go/**`, which includes the deploy files, so a change to the compose files or the Dockerfile publishes a new staging image like any hub change.

## Decisions and lessons

- **Image id, not tag, is the identity.** The script compares the id of the running container's image with the id of the pulled `repo:tag`. Rollback starts the previous image by id with `up --pull never`, so it needs no registry and cannot pick up a moved tag. The compose file reads the image from `PM2GO_IMAGE` (default `ghcr.io/rpsoftech/pm2go-hub:${PM2GO_IMAGE_TAG:-production}`); the script sets that variable for the update (`repo:tag`) and for the rollback (`sha256:...`). `up` always uses `--pull never` after the explicit pull, so the verified image is the one that starts even if the tag moves in between.
- **Only the app service is touched.** `ps -q`, `pull`, `stop`, `start` and `up -d --no-deps` are all given the service name, `--no-deps` keeps compose from recreating dependencies, and the tests compare every issued docker command with an allow list. The backup uses a single `docker run --rm` on the data volume mounted read-only.
- **Backup fallback.** `pm2go hub backup` (issue #133, `pm2go-backup.md`) exists now. `OPSKIT_BACKUP_COMMAND=hub` runs it inside the running hub (no downtime, consistent) and logs the first output line. The volume snapshot stays the default while the variable is empty, and `OPSKIT_BACKUP_FALLBACK=snapshot` falls back to it when the command fails, which is what the first upgrade from an image without the command needs (without the fallback a failing command aborts the update). The snapshot fallback stops the hub (so the SQLite WAL is checkpointed and the copy is consistent), tars the volume with the old image's own `tar` (no extra image to pull), and the update is aborted, with the old hub started again, when that fails. The call is `docker compose <OPSKIT_BACKUP_COMMAND>`; `hub` is the shorthand for `exec -T <service> pm2go hub backup`; any other compose arguments still work. The tests cover the shorthand, the abort on failure and the fallback. After a schema migration the previous version cannot open the new database, so the rollback message names the backup archive to restore.
- **Quiet no-op.** Lines logged before a change is detected are held back and printed only if something changes, fails, or `-v` is given, so the 5 minute timer leaves an empty journal.
- **Lock.** `flock -n` on a file descriptor, or an atomic `mkdir` lock whose `pid` file is checked with `kill -0` (stale locks are removed). A busy lock exits 0 so the timer does not report a failure.
- **Hardened hub.** The hub writes only below `PMGO_HUB_HOME=/data` (`servers/pm2go/hub/config.go`); the image user `pm2go` owns `/data`, which a fresh named volume inherits. `/tmp` is a tmpfs for anything a library might need. The health check is redefined in the overlay (interval 10 s, start period 15 s) because the image's 30 s interval would make `up --wait` take at least 30 s. The CI smoke test greps the first-run log for `initial admin password` and `agent key:` (unchanged log lines the smoke tests depend on).
- **Secrets.** The update script parses the env file as data (never `source`s it) and prints no values. The watchdog hands the bot token and webhook URL to `curl` through `-K -` on stdin, so they are not in `ps`; tests assert that the token is absent from every `curl` argument.
- **Watchdog dedupe.** A state file keyed by problem (`disk:/`, `mem`, `container:<name>`, `health:<url>`, `docker`) with level, first and last notification time. A message is sent when the problem appears, when its level changes, after `WD_REMIND_HOURS`, and on recovery. A delivery failure leaves the state untouched so the next run retries.
- **Digest pins.** `golang:1.27-alpine`, `alpine:3.24` and `caddy:2-alpine` are pinned by the digest of the multi-arch index (read from Docker Hub, content type `application/vnd.oci.image.index.v1+json`). Dependabot needs a `docker` entry for `/servers/pm2go/deploy`; `.github/dependabot.yml` belongs to issue #144, so that entry is added there.
- **Not done on purpose.** Clock skew check (optional in the issue), Windows hosts, Podman, rolling back the database after a failed migration (restore the backup by hand).

## Verification status

Verified locally: all shell tests (`ops-kit/tests/run.sh sh|dash|bash`) and the pm2go wrapper against a fake docker. Verified in CI only (no Docker or shellcheck on the author's machine): shellcheck, `docker compose config`, the hardened container smoke test. Not verified: a real `update.sh` run against a real registry and a real rollback with a failing image (rehearse with the steps in `ops-kit/README.md`), real Telegram delivery, the systemd units on a real host.
