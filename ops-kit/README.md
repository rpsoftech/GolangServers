# ops-kit

Small, copyable operations kit for services that run as a Docker Compose stack on one host. First user: the pm2go hub (`servers/pm2go/deploy/`). Plain POSIX `sh`, no dependencies except `docker` with the compose plugin, `curl`, `awk` and `flock` (optional, a `mkdir` lock is used without it). Nothing here is imported by Go code, so changing it never releases a component.

| Part | File | What it does |
|------|------|--------------|
| Update script | `deploy/update.sh` | Pull, compare, back up, restart the app service only, verify health, roll back |
| Staging timer | `systemd/pm2go-hub-update.{service,timer}` | Runs the update script every 5 minutes (randomized, persistent) |
| Host watchdog | `watchdog/watchdog.sh` + `watchdog.env.example` | Disk, memory, containers, local health URLs; Telegram or JSON webhook |
| Units installer | `systemd/install.sh` | Installs or removes the units above |
| Hardened compose | `servers/pm2go/deploy/docker-compose.hardened.yml` | Overlay: read-only filesystem, no capabilities, limits, log rotation (copy and adapt) |
| Tests | `tests/` | Fake `docker`, `curl`, `df`, `free`, `flock`, `systemctl` on `PATH`; no real server needed |

Design notes and decisions: `docs/knowledge-base/pm2go-ops-kit.md`.

## Update script

```sh
ops-kit/deploy/update.sh [--dry-run] [--force] [--channel TAG] [-v]
```

For pm2go use the wrapper `servers/pm2go/deploy/update.sh` (it sets the pm2go defaults below). One run:

1. Takes a lock (`flock`, else an atomic `mkdir` lock with stale-pid detection). A second run exits 0 and does nothing.
2. Reads the image id of the running container and runs `docker compose pull --quiet <service>`.
3. Same image id: exits 0 and prints nothing (use `-v` to see why).
4. Image changed: backs up, then `docker compose up -d --no-deps --pull never --wait <service>`. Only the app service is stopped, started or recreated; other services and volumes are never touched (the tests assert the exact docker commands).
5. Probes the health URL until it answers (`OPSKIT_HEALTH_EXPECT`).
6. If the new container does not become healthy: starts the previous image again by id, probes again, reports and exits 3 (4 when the rollback failed too).

Every step prints one timestamped line. Secrets from the env file are never printed. Exit codes: 0 ok or nothing to do, 1 error before any change, 2 backup failed (nothing changed), 3 rolled back, 4 rollback failed.

**Backup.** With `OPSKIT_BACKUP_COMMAND` set, the script runs `docker compose <that command>` and aborts the update if it fails. For pm2go set `OPSKIT_BACKUP_COMMAND=hub` (shorthand for `exec -T <service> pm2go hub backup`, a consistent backup of the running hub, see `docs/knowledge-base/pm2go-backup.md`); add `OPSKIT_BACKUP_FALLBACK=snapshot` for the first upgrade from an image that does not have the command yet. Without the variable the fallback stops the app service, tars the data volume with `docker run --rm --entrypoint tar` using the old image, starts nothing else, and keeps the newest `OPSKIT_BACKUP_KEEP` archives in `OPSKIT_BACKUP_DIR`. If the backup fails the old service is started again and nothing is updated. Restore: stop the service, extract the archive into the volume, start it. `OPSKIT_BACKUP=none` disables the backup (not recommended).

### Variables

Set them in the environment or in the compose `.env` (`KEY=VALUE` lines, read without evaluating shell code; the environment wins).

| Variable | Default | Meaning |
|----------|---------|---------|
| `OPSKIT_COMPOSE_DIR` | current dir | directory with the compose files and `.env` |
| `OPSKIT_COMPOSE_FILES` | `docker-compose.yml` | space separated, relative to the compose dir |
| `OPSKIT_SERVICE` | required | the app service (pm2go: `hub`) |
| `OPSKIT_IMAGE_REPO` | required | image without tag (pm2go: `ghcr.io/rpsoftech/pm2go-hub`) |
| `OPSKIT_IMAGE_VAR` | required | variable the compose file reads the full image from (`PM2GO_IMAGE`); the script sets it to `repo:tag`, and to an image id on rollback |
| `OPSKIT_TAG_VAR` | required | variable that holds the channel or version (`PM2GO_IMAGE_TAG`) |
| `OPSKIT_TAG_DEFAULT` | `production` | tag when `OPSKIT_TAG_VAR` is empty; `--channel` overrides both |
| `OPSKIT_HEALTH_URL` | none | probed after the restart (pm2go: `http://127.0.0.1:8080/healthz`) |
| `OPSKIT_HEALTH_EXPECT` | none | exact body expected (pm2go: `ok`) |
| `OPSKIT_HEALTH_TRIES`, `OPSKIT_HEALTH_INTERVAL` | 30, 2 | probe attempts and seconds between them |
| `OPSKIT_WAIT_TIMEOUT` | 120 | seconds for `up --wait` |
| `OPSKIT_BACKUP` | `auto` | `none` skips the backup |
| `OPSKIT_BACKUP_COMMAND` | empty | compose arguments of a real backup command, or `hub` for `exec -T <service> pm2go hub backup`; empty uses the volume snapshot |
| `OPSKIT_BACKUP_FALLBACK` | `none` | `snapshot`: use the volume snapshot when the backup command fails (default: abort the update) |
| `OPSKIT_BACKUP_MOUNT` | `/data` | container path of the data volume (named volume required) |
| `OPSKIT_BACKUP_DIR`, `OPSKIT_BACKUP_KEEP` | `<compose dir>/backups`, 5 | where archives go, how many to keep |
| `OPSKIT_LOCK_FILE`, `OPSKIT_LOCK_MODE` | `<compose dir>/.opskit-update.lock`, `auto` | `auto`, `flock` or `mkdir` |
| `OPSKIT_ENV_FILE` | `<compose dir>/.env` | settings file |

Your compose file must take the image from `${<IMAGE_VAR>:-repo:${<TAG_VAR>:-production}}` (see `servers/pm2go/deploy/docker-compose.yml`) and the app service needs a health check so `--wait` means something.

### Staging timer

```sh
sudo ops-kit/systemd/install.sh --deploy-dir /opt/pm2go-hub/deploy update     # enables pm2go-hub-update.timer
systemctl list-timers pm2go-hub-update.timer
journalctl -u pm2go-hub-update.service -n 50
sudo ops-kit/systemd/install.sh --uninstall update
```

The timer starts the service every 5 minutes (2 minutes after boot, up to 60 seconds random delay, `Persistent=true`). The service runs `<deploy dir>/update.sh --channel staging`. When nothing changed, the journal stays empty. Production hosts should not use the timer: update them by hand (`./update.sh`) after a promotion.

## Host watchdog

```sh
sudo install -d -m 0755 /etc/opskit /var/lib/opskit
sudo install -m 0600 ops-kit/watchdog/watchdog.env.example /etc/opskit/watchdog.env   # edit it
ops-kit/watchdog/watchdog.sh --env-file /etc/opskit/watchdog.env --test                # sends a test message
sudo ops-kit/systemd/install.sh watchdog                                              # every minute
```

Checks: disk used percent per path, memory available percent, containers that are not running or are `(unhealthy)`, local health URLs. Levels: `warning` and `critical` (disk, memory); stopped containers and failed URLs are `critical`. One message per problem when it starts, one when its level changes, a reminder after `WD_REMIND_HOURS`, one recovery message. Quiet when everything is fine. The server name is in every message. State lives in `WD_STATE_FILE`; a message that could not be delivered is retried on the next run. The bot token and webhook URL are only read from the environment or the env file and are handed to `curl` on stdin, so they never show in `ps`. `--dry-run` prints the messages instead. All settings are listed in `watchdog.sh -h` and `watchdog.env.example`. Clock skew is not checked.

## Tests

```sh
ops-kit/tests/run.sh          # also: run.sh dash, run.sh bash
sh ops-kit/tests/check-no-latest.sh .github/workflows
```

The tests put fakes from `tests/fakes/` first on `PATH`, so no Docker, network or root is needed. They cover: no change means no restart, backup failure aborts, unhealthy new image rolls back, lock prevents overlap, only the app service is touched (exact command allow list), dry run, force, channel, secrets not printed, watchdog dedupe, reminder, escalation, recovery, retry after a failed delivery and the systemd installer. `tests/smoke-hardened.sh` needs Docker (see below).

## Rehearse a deploy on a clean machine

Use a fresh VM or laptop with Docker and the compose plugin, `curl` and `git`. Nothing here needs the registry credentials when the package is public (otherwise `docker login ghcr.io` first).

```sh
git clone https://github.com/rpsoftech/GolangServers.git && cd GolangServers
# 1. Start the published staging image with the hardened overlay and run every check
ops-kit/tests/smoke-hardened.sh --image ghcr.io/rpsoftech/pm2go-hub:staging
# 2. Real deployment in a scratch directory, update script included
cd servers/pm2go/deploy && cp .env.example .env && sed -i 's/^PM2GO_IMAGE_TAG=.*/PM2GO_IMAGE_TAG=staging/' .env
docker compose -f docker-compose.yml -f docker-compose.hardened.yml up -d --wait
curl -s http://127.0.0.1:8080/healthz                       # ok
./update.sh --dry-run                                       # prints the plan, changes nothing
./update.sh -v                                              # same image: "image did not change"
./update.sh --force -v                                      # backup, restart the hub only, health check
ls backups/                                                 # the pre-update archive
# 3. Rehearse a rollback: pin a tag that does not exist
./update.sh --channel does-not-exist -v; echo "exit $?"     # exit 1, pull failed, hub untouched
docker compose -f docker-compose.yml -f docker-compose.hardened.yml down -v
```

Step 1 is exactly what CI runs on a pull request (with `--build`). To rehearse a failed new version, publish a staging image that fails its health check (or point `OPSKIT_HEALTH_URL` at a path that returns 404 for one run) and run `./update.sh --force -v`: the script must print the rollback lines and exit 3 with the previous image running again.

## Use it for another project

1. Copy `ops-kit/` (or just `deploy/update.sh`, `watchdog/`, `systemd/`) into the project.
2. Make the compose file read its image from `${IMAGE_VAR:-repo:${TAG_VAR:-production}}`, give the app service a health check, add a hardening overlay like `docker-compose.hardened.yml` (the data volume stays writable, everything else read-only).
3. Write a three-line wrapper like `servers/pm2go/deploy/update.sh` that sets the `OPSKIT_*` defaults, or put them in the compose `.env`.
4. Adjust the two unit names in `systemd/` and run `install.sh`.
5. Copy `tests/` and replace the names in `test_update.sh`.
