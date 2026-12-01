# pm2go deployment

How to publish the hub (web dashboard) behind Caddy and how to put the agent and daemon on Linux hosts. Design and behaviour are in `pm2go.md`; what is done and open is in `pm2go-status.md`.

Files live in `servers/pm2go/deploy/`: `Dockerfile` (base images pinned by digest), `docker-compose.yml` (pulls the published image), `docker-compose.hardened.yml` (overlay: read-only filesystem and more, see "Hardening and operations kit"), `docker-compose.build.yml` (override: build from the checkout), `update.sh` (update with backup and rollback), `Caddyfile.host`, `Caddyfile.container`, `.env.example`, `Dockerfile.dockerignore`. The scripts, systemd units, watchdog and tests behind them are in the repository's `ops-kit/` (see `pm2go-ops-kit.md`).

> The Docker and Caddy files were written on a laptop without Docker or Caddy and have not been run by hand. The `pm2go` GitHub workflow (`.github/workflows/pm2go.yml`) builds the image and smoke-tests `/healthz` and the health check on every pull request that touches pm2go, and the `ops-kit` workflow starts the hardened hub and runs the shell tests of the update script and the watchdog, but a real deployment (Caddy, DNS, Telegram) is still unverified: do the verification steps at the end the first time (issue #106).

## Released artifacts

**Hub image**: published to GHCR with STAGING and PRODUCTION channels, see "Image channels" below (multi-arch amd64 and arm64):

```bash
docker pull ghcr.io/rpsoftech/pm2go-hub:production     # or :staging, or a promoted :<version>
docker run -d --name pm2go-hub -p 127.0.0.1:8080:8080 -v pm2go-hub-data:/data ghcr.io/rpsoftech/pm2go-hub:production
```

If the package is private, run `docker login ghcr.io` with a token that has `read:packages` first.

**Linux binaries for manual installs**: pushing a tag `pm2go-v<version>` runs the `pm2go` workflow (tests, then a GitHub release with the binaries and `SHA256SUMS`):

```bash
git tag pm2go-v0.1.0 && git push origin pm2go-v0.1.0
```

These tag releases are for manual installs. A binary from a GitHub release (and any binary you build yourself) has no release channel, so it never updates itself. Hosts that should update over the air run a binary built by the release pipeline (`utility/deploy`, component `pm2go`); see `pm2go-ota.md`.

Download a binary for a monitored host and verify it:

```bash
TAG=pm2go-v0.1.0; ARCH=amd64    # or arm64
BASE=https://github.com/rpsoftech/GolangServers/releases/download/$TAG
curl -fLO $BASE/pm2go-linux-$ARCH && curl -fLO $BASE/SHA256SUMS
sha256sum -c SHA256SUMS --ignore-missing
sudo install -m 0755 pm2go-linux-$ARCH /usr/local/bin/pm2go
```

Pull request CI (same workflow): `gofmt -l` must be empty, `go vet`, `go test -race -count=1`, Linux build, image build and smoke test (container started, `/healthz` answers `ok`, first-run keys printed, Docker health status `healthy`).

## What you need

| Where | Needs |
|-------|-------|
| Hub server | Docker with the compose plugin, a DNS name pointing at the server, ports 80 and 443 open to the internet (Caddy gets the certificate on port 80/443) |
| Caddy | Already installed on the platform (option A), or the compose Caddy container (option B) |
| Each monitored host | Linux, systemd, the `pm2go` binary, outbound HTTPS to the hub. No inbound port |
| Telegram | A bot token from @BotFather and the chat ids to notify |

## 1. Build and start the hub

On the hub server, from a checkout of this repository:

```bash
cd servers/pm2go/deploy
cp .env.example .env        # set PM2GO_DOMAIN and PM2GO_IMAGE_TAG (production, staging or a version)
docker compose -f docker-compose.yml -f docker-compose.hardened.yml up -d --wait   # published image from GHCR, hardened (drop the second -f for a plain start)
# or build from this checkout instead:
# docker compose -f docker-compose.yml -f docker-compose.hardened.yml -f docker-compose.build.yml up -d --build --wait
docker compose logs hub     # first start prints the initial admin password (user `admin`, must be changed at first login) and a first agent key (`first-host`) ONCE
```

The hub keeps everything (config, secrets, SQLite database) in the `hub-data` volume (`/data` in the container). Agent keys are stored hashed, so they cannot be printed again: create more under Agent keys in the dashboard. `--show-keys` prints the initial admin password (it stops working once `admin` has changed it) and, on an upgraded install where the legacy shared key is still on, that key:

```bash
docker compose exec hub pm2go hub --show-keys
```

## 2. Publish it with Caddy

### Option A: Caddy already runs on the host (your case)

The compose file binds the hub to `127.0.0.1:8080` only (change the host port with `PM2GO_HOST_PORT` in `.env` when 8080 is taken, and point Caddy and `OPSKIT_HEALTH_URL` at it), so nothing is exposed until Caddy proxies it. Add the block from `Caddyfile.host` to the host Caddyfile (usually `/etc/caddy/Caddyfile`), change the domain, and reload:

```bash
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy
```

If Caddy runs in its own Docker container instead, put it on the `pm2go` compose network and use `reverse_proxy hub:8080`.

### Option B: no Caddy on the host

```bash
docker compose --profile caddy up -d
```

Caddy gets a Let's Encrypt certificate for `PM2GO_DOMAIN` and listens on 80 and 443 (`Caddyfile.container`).

### Why the hub runs with `PMGO_TRUST_PROXY=1`

The image sets it. The hub then trusts `X-Forwarded-For` and `X-Forwarded-Proto` that Caddy sends: the login lockout counts the real client address instead of Caddy's, the command audit log shows the real IP, and the session cookie gets the `Secure` flag. **Never** expose the hub port directly with this flag on, because any client could forge its address. The compose file binds to localhost for this reason.

WebSockets (agents at `/agent/ws`, live logs at `/api/logs/ws`) need no extra Caddy settings.

## Without Caddy: built-in TLS

The hub can terminate TLS itself. It is off by default and does not change the Caddy setup. Do not combine it with `PMGO_TRUST_PROXY`; the hub warns at startup if both are set.

Own certificate files (for example from certbot or a private CA):

```bash
pm2go hub --listen :443 --tls-cert /etc/pm2go/fullchain.pem --tls-key /etc/pm2go/privkey.pem
```

The hub re-reads both files when their modification time changes (checked at most every 10 seconds, on a new connection) and on `SIGHUP`. A broken renewal is logged and the old certificate stays in use, so no restart is needed after renewal.

Automatic Let's Encrypt certificates (`golang.org/x/crypto/acme/autocert`):

```bash
pm2go hub --listen :443 --acme-domain pm2.example.com      # also listens on :80
```

The domain must resolve to this host and ports 80 and 443 must be reachable. Certificates are cached in `<hub home>/acme`. `--acme-http ADDR` changes the port 80 listener, which answers HTTP-01 challenges and redirects everything else to HTTPS. With certificate files, `--acme-http` adds a redirect-only listener. All options can also be set in `config.json` as `tls_cert`, `tls_key`, `acme_domain`, `acme_http`; flags win.

When TLS is on: the session cookie is `Secure`, every response carries `Strict-Transport-Security`, and the startup log line states the mode. The hub warns when it listens on a non-loopback address in plain HTTP without `--trust-proxy`.

Private CA: on each host, point the agent at the CA that signed the hub certificate. The path is stored in `link.json` (`ca_file`) and added to the system roots:

```bash
pm2go link --hub https://pm2.example.com --key-file /etc/pm2go/agent-key --hub-ca /etc/pm2go/ca.pem
```

> Verified: certificate files, reload on renewal, redirect, HSTS, Secure cookie and `wss://` with a self-signed CA (unit tests and a local run). **Not verified**: the ACME path against Let's Encrypt (staging or production); only the setup and the redirect handler are unit tested. Do a staging check before relying on it (issue #106).

## 3. First login

Open `https://<your domain>/`, sign in as `admin` with the printed initial password (you must change it at once), then:

1. Channels: add a Telegram channel (bot token and chat id) with a minimum level, press "Send test".
2. Alerts: review the 13 default rules and adjust thresholds.
3. Servers: press **Add server** for each host and run the one-line command it shows there (installs pm2go, starts the agent service, links; see `pm2go-add-server.md`). Or create keys under Agent keys, which show the exact `pm2go link` command (see `pm2go-agent-keys.md`).

Change your own password under Account, or reset another user's under Users. If the `admin` password is lost, run `pm2go hub --reset-admin` (it prints a new temporary one and ends admin's sessions). Create one account per person under Users; scripts use API tokens (Account). `admin_password` in `config.json` is only read on the very first start, to create the `admin` user; changing it later has no effect. Rotate an agent key under Agent keys (the old key keeps working for a grace period you choose, so hosts can be re-linked without a gap) and revoke a key to disconnect its host at once. Upgraded installs still accept the old shared key from `config.json` until an admin disables it there (`pm2go-agent-keys.md`).

## 4. Put pm2go on a monitored host

Build the Linux binary (on any machine with Go) and copy it over:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o pm2go ./servers/pm2go
scp pm2go host:/usr/local/bin/pm2go
```

On the host:

```bash
pm2go start ./myapp --name myapp --max-restarts 10      # or: pm2go start ecosystem.json
pm2go save                                              # remember the process list
sudo pm2go startup daemon                               # systemd unit, runs "pm2go daemon --resurrect"
pm2go link --hub https://pm2.example.com --key-file ~/.pm2go-agent-key --name <machine-name>   # file mode 0600; --key-stdin also works
```

`startup` needs root to write `/etc/systemd/system/pm2go-daemon.service`; without root it prints the unit and the commands to install it. Remove it with `sudo pm2go unstartup daemon`. The unit runs as the user who ran `startup` and sets `PMGO_HOME` to that user's state directory. Without sudo use `pm2go startup daemon --user` (a user unit, needs lingering to start at boot; see `pm2go-user-units.md`).

Machine names must be unique per hub. A second host with the same name replaces the first connection.

**Keeping the host up to date**: after this first install, pm2go updates itself from the signed release source and the dashboard (Updates page) shows every host's version, can update one host or a whole fleet in stages, and can roll a host back; applications keep running during an update. For that the daemon must be able to replace its own binary: install it where the daemon user can write, preferably `~/.local/bin/pm2go` (then run `pm2go startup daemon` from that path), not a root-owned `/usr/local/bin`. If the first install came from `go build` or a GitHub release, put the host on the update path once with `pm2go update apply --channel STAGING --force` (or PRODUCTION). Details, policy and troubleshooting: `pm2go-ota.md`. The daemon replaces itself in place (exec, same pid), so the unit does not see a restart; still regenerate units written before issue #99 (`KillMode=control-group`) with `sudo pm2go startup daemon`, because a daemon crash on such a unit restarts every application.

## 5. Verify

- `curl -s https://<domain>/healthz` prints `ok`.
- `docker compose ps` shows `pm2go-hub` as healthy.
- The host appears under Servers within a few seconds of `pm2go link`.
- Kill a managed process twice quickly (`kill -9 <pid>`) and confirm a restart event, then send a test message from the Channels page ("Send test") or with `pm2go hub test-alert`.
- Stop the daemon on a host (`pm2go kill`) and confirm the "Server offline" alert fires after about a minute.

## Image channels (STAGING and PRODUCTION)

The hub image is published to GitHub Container Registry by `.github/workflows/pm2go-image.yml`, with the same two channels as the other components (`release.yml`, `release-pipeline.md`).

| Image tag | What it is | How it gets there |
|-----------|-----------|-------------------|
| `ghcr.io/rpsoftech/pm2go-hub:staging` | newest build from `main` | automatic on every push to `main` that touches `servers/pm2go` (also `:staging-<run number>` for pinning) |
| `ghcr.io/rpsoftech/pm2go-hub:sha-<commit>` | the staging build of exactly that commit (full 40 character id), an immutable pin for rollbacks and rehearsals | published together with `:staging` |
| `ghcr.io/rpsoftech/pm2go-hub:production` | the version you promoted | manual only |
| `ghcr.io/rpsoftech/pm2go-hub:<version>` (for example `1.4.0`) | a promoted production version, never overwritten | created together with `:production` |

Promote to production: **Actions, "pm2go hub image", Run workflow**, `env` PRODUCTION, `version` `1.4.0`, `source` the staging tag to promote (default `staging`, or `staging-42` to pick an exact build). Or push a tag `release/PRODUCTION/pm2go-hub/1.4.0`. Promotion copies the already published staging image to the production tags (no rebuild, same digest), so production runs exactly what staging ran. It uses the `Production` environment, so approvals configured there apply. A manual run with `env` STAGING builds the chosen ref and publishes the staging tags.

One-time setup on GitHub: after the first publish, open the package `pm2go-hub` under the owner's Packages and set its visibility (a private package needs `docker login ghcr.io` on the server with a token that has `read:packages`) and give the repository write access to it so the workflow can push.

`:latest` is never published; the `ops-kit` workflow fails if any workflow file mentions it (`ops-kit/tests/check-no-latest.sh`).

Which channel to run: a test hub follows `staging`; the real hub follows `production` (the default) or a pinned `<version>`. Rolling back is `PM2GO_IMAGE_TAG=<older version>` and `docker compose up -d`.

## 6. Operate

| Task | Command |
|------|---------|
| Update the hub | `./update.sh` in `servers/pm2go/deploy` (pull, backup, restart the hub only, health check, rollback); to move to another channel change `PM2GO_IMAGE_TAG` or pass `--channel`. To build from source: `git pull` and the build override. The hub does not update itself over the air (see "Updating the hub" below) |
| Logs | `docker compose logs -f hub` |
| Back up | `docker compose exec -T hub pm2go hub backup` (consistent snapshot while the hub runs, written to `/data/backups`), a schedule and the dashboard "Back up now" in Settings, and `./update.sh` before every version change (with `OPSKIT_BACKUP_COMMAND=hub`). Details: `pm2go-backup.md`. A `tar` of the volume of a running hub is not consistent (SQLite WAL) |
| Restore | `docker compose stop hub`, then `docker compose run --rm --no-deps hub restore /data/backups/<file>.tar.gz --force`, then `docker compose start hub`; the previous data is kept in `before-restore-<time>` |
| Change retention | edit `retention_days` in `config.json`, restart (default 7 days) |

### Updating the hub

Hosts update over the air (`pm2go-ota.md`); the hub does not. A container deployment is updated by replacing the image, with `servers/pm2go/deploy/update.sh` (it does what `docker compose pull && docker compose up -d` does, plus lock, backup, health check and rollback). The data volume keeps the database, and schema migrations run when the new version starts (a hub binary never opens a database that is newer than it knows). The dashboard shows the hub version on the Updates page. Update the hub before the hosts when a release changes the agent protocol; the protocol only gains optional fields, so older agents keep working against a newer hub.

## Hardening and operations kit

The overlay `docker-compose.hardened.yml` runs the hub with a read-only root filesystem (only the `hub-data` volume at `/data` and a 16 MB tmpfs on `/tmp` are writable), all Linux capabilities dropped, `no-new-privileges`, the non-root image user `pm2go`, `pids_limit` 256, 512 MB memory, json-file log rotation (5 files of 10 MB) and a health check that settles in seconds so `up --wait` returns quickly. The hub writes only below `PMGO_HUB_HOME=/data` (config, SQLite database with its `-wal` and `-shm` files, `acme/`, `profiles/`, `backups/`); the Go binary needs nothing else. A bind mount instead of the named volume must be owned by the `pm2go` user (uid and gid of the image user). Only `127.0.0.1:8080` is published. CI starts the hub with the overlay and checks all of this (`ops-kit/tests/smoke-hardened.sh`, workflow `ops-kit`).

- **Update script** `update.sh`: lock, pull, exit quietly when the image id did not change, backup before a version change (`OPSKIT_BACKUP_COMMAND=hub` runs `pm2go hub backup` in the running hub; the volume snapshot is the fallback when it is not set, or with `OPSKIT_BACKUP_FALLBACK=snapshot` when an older image lacks the command), restart the `hub` service only, wait for the health check, probe `/healthz`, roll back to the previous image on failure. `--dry-run`, `--force`, `--channel`. Details and variables: `pm2go-ops-kit.md`.
- **Staging timer**: `sudo ops-kit/systemd/install.sh --deploy-dir <path to servers/pm2go/deploy> update` checks every 5 minutes (staging hosts only).
- **Host watchdog**: `ops-kit/watchdog/watchdog.sh` from a timer (`install.sh watchdog`) reports disk, memory, stopped or unhealthy containers and a failing local `/healthz` to Telegram or a JSON webhook.
- **Images**: base images in the Dockerfile and the compose file are pinned by digest. A Dependabot docker entry for `/servers/pm2go/deploy` refreshes them by pull request (the entry lives in `.github/dependabot.yml`, owned by the CI hygiene issue #144).

## Security notes

- Local accounts with roles and an audit log (see `pm2go-accounts.md`); optional single sign-on with OIDC (`pm2go-sso.md`). Passwords are argon2id hashed. Still keep the hub behind TLS and, if it is public, behind a VPN or Caddy `basicauth`.
- An agent key lets its holder push data and receive commands for the one machine name it is bound to. Treat it like a password and revoke it when a host is retired. The legacy shared key can act as any machine: disable it once every host has its own key.
- Remote commands can restart, stop, delete and start processes on any linked host. Starting a process runs an arbitrary command as the daemon's user.
- The Telegram bot token is stored encrypted in the hub database (`pm2go-secrets.md`); the API never returns it.

## Logs, config check, heartbeat

The hub writes JSON logs with a request id per request; `pm2go hub --check-config` validates before a start; a push monitor on another server (Uptime Kuma) can watch the hub with `heartbeat_url`. The compose files pass `PMGO_HUB_NAME`, `PMGO_HEARTBEAT_URL`, `PMGO_LOG_LEVEL` and `PMGO_LOG_FORMAT` from `.env` (see `.env.example`). The image sets `PMGO_TRUST_PROXY_ACK=1`: with trust proxy on and a non-loopback listener the hub refuses to start without it. Details: `pm2go-ops-logging.md`.

### Testing the ACME path

`PMGO_ACME_DIRECTORY` (environment of the hub) replaces the Let's Encrypt production directory, for example with the staging directory `https://acme-staging-v02.api.letsencrypt.org/directory` to avoid rate limits, or with a local Pebble. The CA of that directory is trusted through `SSL_CERT_FILE`. The compose file in `servers/pm2go/verify/acme/` is a working example (see `pm2go-linux-verify.md`). Leave it unset in production.
