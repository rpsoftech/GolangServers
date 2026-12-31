# pm2go container verification: hub, Caddy, log rotation, load

Part of issue #106. Everything here was run by hand on 2026-12-31 in Linux containers on one machine. It covers what `pm2go-linux-verify.md` (issue #199) does not: the hub image and compose stack, Caddy in front of it, log rotation, the "Server offline" alert and a load run. What still needs a real server is listed at the end.

## Setup

| Part | Version |
|------|---------|
| Docker engine, compose, buildx | 29.10.2, v5.8.1, v0.39.0 (Docker Desktop on Windows 11, 12 CPUs, 31 GiB for Docker) |
| Kernel | 6.18.58.1 (WSL2) |
| Hub image | built from the checkout (commit `2b786c2`), Alpine 3.24.4, 30.5 MB |
| Caddy | v2.11.9, the image digest pinned in `docker-compose.yml` |
| Monitored node | Alpine 3.21.10 container, `pm2go` cross-built with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` |

The hub ran from `docker-compose.yml` + `docker-compose.build.yml` with a copy of `.env.example` (port and domain changed) and a small test override that only changed the container, network and image names. Caddy, the node and two client containers sat on the hub's compose network, so each had its own address. The name `hub.test` was a network alias of the Caddy container and its certificate came from Caddy's internal CA. No public name, no Let's Encrypt, no Telegram.

## Hub container

| Check | Result |
|-------|--------|
| Image builds from the checkout | yes |
| First start | healthy, `/healthz` answers 200 `ok` on the published loopback port |
| First credentials | the admin password line and the agent key line are printed exactly once; after `down` and `up` the new container prints neither |
| `down`, `up` without `-v` | healthy after about 6.5 s; same user and password, same audit rows, the same oldest stored log line; the agent reconnected by itself within seconds |
| Hardened overlay on the same volume | healthy after about 6.3 s, data intact. Checked in the container: read-only root (`touch /x` refused), `/tmp` writable, uid 100, all capability sets 0, `no-new-privileges`, 256 pids, 512 MB, log rotation 5 x 10 MB, port on `127.0.0.1` only |
| `pm2go hub backup` in the hardened, running hub | works; with 345 151 log lines 17.7 MB in 2.3 s |
| Restore into a second, empty home | refused without the secret key and nothing changed; with `secret.key` copied first it works: sign-in with the current password, 14 alert rules and all 345 151 log lines are there |

The restore needs the key even when no alert channel was ever set up, because the database stores a check value of the key. The rehearsal steps in `pm2go-backup.md` do not mention the key: copy `secret.key` (or set `PMGO_SECRET_KEY`) first.

## Caddy

| Check | Result |
|-------|--------|
| `caddy validate` on `Caddyfile.host` | `Valid configuration` |
| `caddy validate` on `Caddyfile.container` | `Valid configuration` with `PM2GO_DOMAIN` set. Without it Caddy fails with the unhelpful `unrecognized global option: encode`; the compose file already refuses to start without the variable |
| Shipped `Caddyfile.container`, unchanged | works; it was imported by a test file that only adds `local_certs`. HTTP redirects to HTTPS with 308 |
| Headers | HTTP/2, one `Strict-Transport-Security`, no `Server` header, the hub's CSP and other security headers pass through |
| Session cookie | `HttpOnly; Secure; SameSite=Strict` |
| Client address | the audit row of a restart command, the request log and the agent key's "last IP" all show the client container's address, not Caddy's |
| Forged `X-Forwarded-For` from a client | ignored: Caddy replaces it, the audit row shows the real address |
| Agent over `https://` with `--hub-ca` | connects through Caddy |
| Live logs WebSocket through Caddy | upgrade 101, lines stream; in the load run 236 202 messages in 590 s (400 per second, the rate of the producer) |
| Failed-login lockout | per client: after repeated failures client A got 429 even with the right password, client B signed in at the same moment, A was still blocked right after, and could sign in 7 s later |

## Log rotation

One app writing 2000 lines per second for about a minute with `--log-max-size 1 --log-retain 3`.

- Rotation works: `rot-out.log.1.gz` to `.3.gz` (about 64 KB each) appear, never more than three, older ones are removed.
- No line is lost on disk: archives plus the current file held 27 318 consecutive line numbers across three rotations, no gap.
- `pm2go logs NAME --lines N --nostream` shows the newest lines after many rotations.
- **Following with `pm2go logs NAME` keeps running across rotations but skips lines**: 116 427 lines shown, 3 181 missing (2.7 %) in 15 gaps, about one gap per rotation. The follower looks at the file every 200 ms; lines written after its last look and before the truncate are only in the archive. The lines are not lost: the archives have them. A fix has to read the rest from the archive, which is compressed in the background, so it is a separate change. See "Findings".

## "Server offline" alert

`pm2go kill` on the node: the dashboard API showed the server offline at once, the alert was `pending` and fired after 62 s (rule "Server offline", critical, 60 s). After the daemon was started again it was resolved within 14 s. Read from `/api/alerts/active` and `/api/alerts/history`; no channel was configured, so no message was sent.

## Load

One node with 51 processes: 50 writing 1 line per second and one writing 400 lines per second (450 lines per second together, about 130 bytes per line). Hub with the hardened overlay (512 MB limit), one live-log viewer on the loud process, a client polling six API paths through Caddy. 619 s between the first and last sample. Other work ran on the machine at the same time, so take the CPU and time values as an upper estimate.

| Number | Measured |
|--------|----------|
| Hub CPU | 15.8 % of one core on average (10 to 23 % per 30 s sample); 10.6 % over 60 s without viewer and API calls |
| Hub memory | process RSS at most 48 MB, no upward trend after the first two minutes. The container's cgroup figure rose to 205 MB, which is mostly file cache of the databases |
| Lines dropped by the hub | 0 |
| Daemon on the node | 36 MB RSS |

API response time through Caddy, 10 rounds of 20 requests per path, no failed request:

| Path | Median | Slowest |
|------|--------|---------|
| `/healthz` | 4 ms | 12 ms |
| `/api/servers` | 4 to 6 ms | 57 ms |
| `/api/servers/{name}` (51 processes) | 4 to 5 ms | 8 ms |
| `/api/servers/{name}/logs` | 4 to 5 ms | 10 ms |
| `/api/servers/{name}/metrics` | 5 to 6 ms | 9 ms |
| `/api/logs/search` for a word that is in every line | 27 ms, rising to 139 ms | 151 ms |

The search time grows with the number of stored lines that match. After the run (about 345 000 lines) it was 152 ms for the word in every line, 11 ms for a rare text and 4 ms without a text.

**Database growth** (sizes measured, the values per day are calculated from them):

| Store | Measured | Per day at this load |
|-------|----------|----------------------|
| `logs.db` | 177 MB for 345 151 lines, 513 bytes per line including the search index | about 20 GB without a limit. The default limit of 512 MB is reached after about 40 minutes, so the history is then about 40 minutes, not the 3 days of `log_retention_days` |
| `hub.db` | 88 bytes per process sample including the index, 255 to 306 samples per minute for 51 processes | 32 to 39 MB for the process metrics, about 230 to 270 MB for the default 7 days |

The size limit works: with `max_mb` lowered to 100, `logs.db` (210 MB) was cut to about 100 MB and stayed between 102 and 113 MB on disk while 450 lines per second kept coming.

For sizing: 1 line per second costs about 44 MB per day in `logs.db`. Raise `max_mb` on the Logs page when the search history must cover days.

## Findings

No defect in the hub, the image, the compose files or the Caddy files. Nothing was changed in the code. Open points for follow-up issues:

1. `pm2go logs` in follow mode skips the last lines before each rotation (see "Log rotation").
2. Log search for a frequent word slows down linearly, because all matches are collected before the newest page is cut out (`l.id IN (SELECT rowid FROM logs_fts ...)` in `hub/logstore.go`). Not noticeable up to a few hundred thousand lines; not measured at the 512 MB limit or above.
3. `openapi.yaml` does not list `max_mb` for `PUT /api/logs/retention`. The hub requires it: a request without it gets 400.
4. The rehearsal steps in `pm2go-backup.md` leave out the secret key.
5. In a container the disk list also shows bind-mounted files such as `/etc/hosts` as mounts. Cosmetic.

## Still open for #106

Needs a person with the platform:

- Public DNS name and a Let's Encrypt certificate; the block from `Caddyfile.host` in the platform's Caddy, reload, and a look at the dashboard in a browser. Here the file was only validated, and the pages were checked over HTTP, not in a browser.
- Real client addresses from the internet (another proxy or CDN in front of Caddy changes what the hub sees).
- `sudo pm2go startup daemon` and a real reboot of a host.
- CPU and memory against `top` on the target distribution.
- Everything with Telegram: test message, crash loop, sustained CPU alert, reminder, resolved message, escalation.
- Load over days: the growth per day is calculated from about ten minutes, and one node was used.

## Repeating it

Use a compose project name and container names of your own when other stacks run on the machine (`docker compose -p <name>` plus an override file for `container_name`), and a free `PM2GO_HOST_PORT`. For a local certificate import the shipped file from a two-line test Caddyfile with `local_certs` in the global options, give the Caddy container the network alias `hub.test`, and pass Caddy's root certificate (`/data/caddy/pki/authorities/local/root.crt`) to `pm2go link --hub-ca`. In Git Bash set `MSYS_NO_PATHCONV=1`, otherwise container paths are rewritten.
