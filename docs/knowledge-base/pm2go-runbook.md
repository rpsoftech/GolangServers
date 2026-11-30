# pm2go troubleshooting runbook

Issue #168. What to do when the hub or a host misbehaves: symptom, checks, fix. Each section was run against a real hub built from this branch (macOS, hub, daemon and agent on one machine, temporary data directories). The operator tour of the dashboard is in [pm2go-operator-guide.md](pm2go-operator-guide.md). Design and deployment: [pm2go.md](pm2go.md), [pm2go-deploy.md](pm2go-deploy.md).

## Conventions and verification

- `pm2go hub ...` subcommands (`backup`, `restore`, `test-alert`, `--check-config`, `--show-keys`, `--reset-admin`) read the hub home from `PMGO_HUB_HOME` (default `~/.pm2go-hub`). Run them with the same value the hub runs with. In the container the home is `/data`, so use `docker compose exec -T hub pm2go hub ...` (a running hub) or `docker compose run --rm --no-deps hub ...` (hub stopped).
- Host commands (`pm2go ls`, `link`, `report`, `flush`, ...) talk to the daemon of `PMGO_HOME` (default `~/.pm2go`).
- Shell blocks below show the command and, where useful, the real output (shortened). `<hub home>` is the hub data directory. Host name, key and paths in the output are from the test run.
- **Linux only** is marked. Everything else was run on macOS. Not run: anything needing Docker, systemd, cgroups, a release channel or a real Telegram bot. Those are marked **not run here** and their commands come from the linked design docs. The full list of what was run is in `pm2go-work/168-runbook-and-operator-guide.md`.
- API calls below use a session cookie jar (`curl -c cj -X POST $HUB/api/login ...`, then `-b cj`). An admin API token (`Authorization: Bearer pm2go_...`, created on the Account page) works for reads and for most writes, but agent keys, users and backups are created or changed with a browser session only.

```sh
HUB=http://127.0.0.1:8080
curl -s -c cj -X POST $HUB/api/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<your password>"}'      # {"must_change_password":false,"ok":true}
```

## 1. Agent not connecting

**Symptom**: a host is missing from Servers, shows grey or offline, or the "Server offline" alert fired.

**Check on the host**

```sh
pm2go ping            # daemon online, pid 6030      (daemon down: "pm2go ls" starts it, or systemctl status pm2go-daemon on Linux)
pm2go report          # version, home, hub URL, machine name, processes, last log lines (no secrets)
tail -n 20 ~/.pm2go/pm2go.log
```

`pm2go report` prints the hub URL and machine name the agent uses and the last lines of the daemon log, where the agent writes why it fails. The three failures seen in the run:

| Log line (`pm2go.log`) | Meaning | Fix |
|------|---------|-----|
| `pm2go agent: dial tcp 127.0.0.1:18168: connect: connection refused; retrying in 8s` | hub down, wrong URL or port, firewall. Retry delay grows: 4 s, 8 s, up to 30 s | check the hub (`curl -s $HUB/healthz` prints `ok`), check `hub_url` in `~/.pm2go/link.json` |
| `pm2go agent: hub refused this agent: {"error":"bad agent key",...}; retrying in 30s` | key unknown, revoked or expired (also the case after a restore from an older backup, see section 6) | create a key (Agent keys page), then re-link |
| `pm2go agent: hub refused this agent: {"error":"too many failed attempts, wait a moment",...}` | too many bad keys from this IP; the back-off is per IP and independent of dashboard sign-in. A valid key is never throttled | fix the key and wait up to 12 s |

A key bound to another machine name is refused with close code 1008: `agent key "web-1" is bound to machine "a", not "b"`. Use the name the key was bound to (`pm2go link --name`), or create a new key.

**Check on the hub**

```sh
curl -s -b cj "$HUB/api/audit?limit=5"      # rows "agentkey.auth", success false, detail wrong|revoked|expired|legacy-disabled
curl -s -b cj $HUB/api/agent-keys           # per key: status, connected count, last_used_at, last_ip, bound_machine
curl -s -b cj $HUB/api/servers              # online true or false per host
```

The Audit page shows the same rows. The hub log (JSON, one line per request) has `agent connected: <machine> (<ip>)` and `agent disconnected: <machine>`. A wrong key does not write a hub log line, only the audit row (and no row at all while the IP is in back-off, status 429).

**Fix: new key and re-link**

```sh
# admin, dashboard: Agent keys, name the host, Create key, copy the key (shown once)
# on the host:
umask 077; echo 'pm2go_ak_...' > ~/.pm2go-agent-key
pm2go link --hub http://127.0.0.1:8080 --key-file ~/.pm2go-agent-key --name laptop-2
# linked to http://127.0.0.1:8080
```

`link` rewrites `link.json` and the running agent reconnects within seconds (the daemon and its processes keep running). `--key-stdin` also works; `--key KEY` shows the key in `ps` and prints a warning. Private CA on the hub: add `--hub-ca FILE`.

## 2. Alerts not arriving

**Symptom**: a process crashed or a host went offline and no message came.

Work from the channel back to the rule.

1. **Does the channel work at all?** From the hub machine:

   ```sh
   pm2go hub test-alert --level warning
   # ok      local webhook (webhook, webhook-29c4f242)
   # FAILED  ops telegram (telegram, telegram-ebab4eef): telegram 401: Unauthorized
   # error: 1 of 2 deliveries failed          (exit code 1)
   ```

   It uses the real sender and ignores minimum level and quiet hours. In the container: `docker compose exec -T hub pm2go hub test-alert`. The Channels page "Send test" button does the same for one channel. `telegram 401: Unauthorized` means a wrong bot token (seen in the run). An error naming the chat means a wrong chat id, or the bot was never added to the chat or never received `/start` (from the Telegram Bot API, not reproduced here). Edit the channel and save again (the stored token is never shown).

2. **Was a delivery attempted?**

   ```sh
   curl -s -b cj "$HUB/api/alerts/history?limit=5"
   # fields: state firing|resolved, notified_count, notify_error ("ops telegram: telegram 401: Unauthorized"), silenced
   curl -s -b cj "$HUB/api/alerts/deliveries?limit=5"
   # per destination: status ok|failed|suppressed|dropped, attempts, error
   ```

   `status: suppressed` means quiet hours. `silenced: true` on a history row means a silence held that transition.

3. **Filters in front of the channel**: the channel's minimum level (a `warning` channel never gets `info`), quiet hours (the channel shows `23:00-07:00 Asia/Kolkata, only critical+`), the rule's own `destinations` list (a rule with no list goes to every enabled channel that allows its level), and an active silence (`curl -s -b cj $HUB/api/silences`, or the banner on every page). A silence only holds transitions that happen while it is active: an alert already firing before is shown in Active and its reminders are held.
4. **Is the rule enabled and does it match?** Alerts page, Rules (tick "On"; Scope `* / *` means any host and process). A higher level covers lower ones for the same target: the Active list shows a `covered` chip on the lower one and only the higher one notifies.
5. **Is the hub receiving data?** If the host is offline the only rule that fires is "Server offline" (after about a minute). If the hub itself is the problem, a dead man's switch tells you: see section 3 and the heartbeat in `pm2go-ops-logging.md`.

Not run here: a real Telegram delivery. The check above ran against a fake token, so only the failure path was seen.

## 3. High hub CPU

**Symptom**: the hub process uses a core for minutes, the dashboard is slow.

```sh
ps -o pid,%cpu,%mem,rss,etime,command -p $(cat <hub home>/hub.pid)      # container: docker stats
#   PID  %CPU %MEM    RSS ELAPSED COMMAND
#  4481   0.0  0.2  28560   06:04 /private/tmp/claude-501/pm2go hub --listen 127.0.0.1:18168
```

The expected state is near 0 % with a few MB per host. Find what keeps it busy:

1. **Request load.** The hub logs one JSON line per request with `route` (the matched pattern, never the raw path) and `duration_ms`. Count by route and total time:

   ```sh
   docker compose logs hub 2>&1 | grep '"msg":"request"' | python3 -c '
   import sys,json,collections
   c=collections.Counter(); t=collections.Counter()
   for l in sys.stdin:
       d=json.loads(l[l.index("{"):]); c[d["route"]]+=1; t[d["route"]]+=d["duration_ms"]
   for r,n in c.most_common(5): print(n, round(t[r]), r)'
   #  71 24 GET /api/servers
   #  71 20 GET /api/alerts/active
   ```

   Many open dashboard tabs poll every few seconds. A script polling `/api/...` in a loop shows as one route with a client IP (`client_ip`, `user`): give it an API token and a longer interval. `GET /healthz` is only logged at debug level (`PMGO_LOG_LEVEL=debug`).
2. **Log ingest.** Every log line of every process is stored in `logs.db`. A process that prints thousands of lines a second costs CPU and disk. `curl -s -b cj $HUB/api/logs/stats` shows `rate_per_sec` (limit per process, default 500), `dropped_rate_limited`, `dropped_queue_full` and the `sources` list. Fix the noisy app, or lower `log_rate_per_sec` in `config.json` and restart.
3. **Number of agents and processes.** Metrics are written per process every few seconds; a host with hundreds of processes is the usual cause. `curl -s -b cj $HUB/api/servers`.
4. **Pruning.** The prune of old rows runs periodically; after a retention change on a large database it runs for a while. See section 4.

There is no profiling endpoint on the hub on this branch (host processes can be profiled from the dashboard, the hub itself cannot) and no Prometheus `/metrics` yet (issue #134). Use `ps`, `top -H -p <pid>` (Linux) and the request log. A restart (`docker compose restart hub`) is safe: agents reconnect and replay their buffered events.

## 4. Database too big

**Symptom**: `hub.db` or `logs.db` grows, the volume fills, backups are large.

```sh
du -sh <hub home>; ls -l <hub home>        # hub.db, hub.db-wal, logs.db, logs.db-wal, backups/, profiles/, acme/
# biggest tables (read only, safe while the hub runs; needs the sqlite3 command line tool)
sqlite3 -readonly <hub home>/hub.db "select name, sum(pgsize)/1024 as kb from dbstat group by name order by 2 desc limit 5"
sqlite3 -readonly <hub home>/hub.db "select 'sys_metrics',count(*) from sys_metrics union all select 'proc_metrics',count(*) from proc_metrics union all select 'events',count(*) from events union all select 'audit',count(*) from audit"
curl -s -b cj $HUB/api/logs/stats          # rows, data_bytes, file_bytes, oldest_ts, retention_days, max_mb
```

Two separate stores with separate retention:

| Store | What | How to shrink |
|-------|------|----------------|
| `hub.db` | metrics, events, alert history, audit, deployments, traces | `retention_days` in `config.json` (default 7, 1 to 3650), restart the hub. Rows older than that are deleted by the periodic prune |
| `logs.db` | stored process output | Logs page "Retention...", or `PUT /api/logs/retention`: `{"days":1,"max_mb":64}` (days 1 to 3650, max_mb 16 to 102400). The prune runs at once and on every retention change; above the size limit it deletes the oldest rows down to 90 % and vacuums |
| `profiles/` | stored CPU and heap profiles | `profile_max_count`, `profile_max_days` in `config.json`, or delete in the dashboard |
| `backups/` | archives | see section 5 |

```sh
curl -s -b cj -X PUT $HUB/api/logs/retention -H 'Content-Type: application/json' -d '{"days":1,"max_mb":64}'
# {"days":1,"max_mb":64}
curl -s -b cj -X DELETE $HUB/api/logs                       # {"error":"give server, proc or before, or all=1 to delete everything",...}  (refuses an empty selector)
curl -s -b cj -X DELETE "$HUB/api/logs?server=laptop-1&proc=crashy"     # {"deleted":20}
```

`DELETE /api/logs` also takes `before` (unix ms) and `all=1`. Deletions are audited (`logs.delete`). To be sure nothing remains, stop the hub and delete `logs.db*`. A `-wal` file of a few MB next to each database is normal. `hub.db` does not shrink on disk after deletes (its `auto_vacuum` is off; freed pages are reused): stop the hub, then `sqlite3 <hub home>/hub.db vacuum` (needs free space equal to the database size; run on a copy here, `integrity_check` ok), or restore a fresh backup (`VACUUM INTO` makes a compact copy, section 6). Keep the metrics retention short on small disks.

## 5. Disk full

**Symptom**: "Disk filling up" or "Disk almost full" alert, writes fail (`write_errors` in `/api/logs/stats`, the Settings heartbeat shows "log store write error"), a host process cannot write its logs.

```sh
df -h <hub home> ~/.pm2go
du -sh <hub home>/* | sort -h | tail        # the hub side
du -sh ~/.pm2go/logs/* | sort -h | tail     # the host side
```

**Hub side**, biggest first: stored logs (section 4, quick relief `DELETE /api/logs?before=<unix ms>`), `backups/` (the retention ladder keeps every backup of the last `backup_keep_hours`, one per day for 7 days, per week for 5 weeks, per month for 12 months and one per year; lower `backup_keep_hours` under Settings, Backups, or delete old files, and copy archives off the host), `profiles/`, then the databases. Docker also keeps its own container logs: the hardened overlay rotates them (5 files of 10 MB); `docker system df` shows images and build cache.

**Host side**: process logs rotate by size (`--log-max-size MB`, `--log-retain N`; `-1` turns rotation off). Truncate all or one process log now, processes keep running:

```sh
du -sh ~/.pm2go/logs            # 8.0K
pm2go flush all                 # or: pm2go flush <name>
du -sh ~/.pm2go/logs            # 0B
```

If a full disk stopped the hub from writing, free space first and then restart it; SQLite recovers its WAL on open. Check afterwards with `pm2go hub --check-config` and the restore point in section 6.

## 6. Restore from backup

**Symptom**: database lost or corrupt, a bad upgrade, moving the hub to another machine.

Make a backup (also while the hub runs):

```sh
pm2go hub backup                    # default file <hub home>/backups/pm2go-hub-<UTC>-cli.tar.gz, recorded in the dashboard
pm2go hub backup --out /safe/place/hub.tar.gz [--no-logs] [--no-profiles]
# backup written to .../b1.tar.gz (17644 bytes, 3 files, sha256 6e4c...)
# WARNING: the archive holds secrets (session secret, password hashes, alert channel tokens, agent key hashes). ...
docker compose exec -T hub pm2go hub backup        # container
```

The archive holds secrets: copy it off the host and encrypt it outside pm2go (`age`, `gpg`). Settings, Backups has "Back up now", a schedule (`daily HH:MM` or `every <duration>`), the run list with Download, and a stale banner. Details: [pm2go-backup.md](pm2go-backup.md).

Restore, with the hub **stopped**:

```sh
kill $(cat <hub home>/hub.pid)       # SIGTERM, clean stop, removes hub.pid.   systemd: systemctl stop pm2go-hub
pm2go hub restore b1.tar.gz --force
# restored 3 files (backup made 2026-11-30T08:50:21Z by pm2go dev) into <hub home>
# previous data kept in <hub home>.before-restore-20261130T085320Z
pm2go hub --check-config             # configuration ok
pm2go hub --listen :8080             # or start the service
```

Container: `docker compose stop hub`, `docker compose run --rm --no-deps hub restore /data/backups/<file>.tar.gz --force`, `docker compose start hub` (**not run here**, no Docker; the previous files move to `/data/before-restore-<time>/`).

Refusals seen in the run, all leave the data untouched:

| Output | Cause |
|--------|-------|
| `error: a hub is running on <home> (hub.pid was updated 3s ago): stop it first` | the hub is up. `--force` never overrides this. After a crash wait 90 s or remove `hub.pid` once you checked no hub runs |
| `error: <home> already holds hub data: use --force to replace it (the previous data is kept in <home>.before-restore-<time>)` | add `--force` after a stop |
| `error: hub.db: unexpected EOF` | truncated or damaged archive. The archive is fully read and every checksum verified first |

What the restore brings back and what it does not: everything up to the backup time (users, channels, rules, keys, logs). Anything created after it is gone. In the run, laptop-2's key was rotated after the backup, so the restored hub answered `bad agent key` to that host until a new key was created and `pm2go link` was run again (section 1). Hosts that were linked before the backup reconnect on their own within 30 s. `config.json` in the archive replaces the current one (listen address, session secret).

Rehearse on another machine: `PMGO_HUB_HOME=/tmp/rehearsal pm2go hub restore FILE` (a fresh home needs no `--force`), then `PMGO_HUB_HOME=/tmp/rehearsal pm2go hub --listen 127.0.0.1:18080`.

## 7. Rotate keys

Three secrets, three procedures.

**Agent key of one host** (planned rotation, no gap). Agent keys page, Rotate (grace minutes, default 60), copy the new key, then on the host:

```sh
umask 077; echo 'pm2go_ak_<new>' > ~/.pm2go-agent-key
pm2go link --hub https://pm2.example.com --key-file ~/.pm2go-agent-key --name <machine>
```

API: `POST /api/agent-keys/{id}/rotate` with `{"grace_minutes":2}` returns the new key once and the old key as `retiring` with an `expires_at`; after the grace period it counts as expired and the agent connected with it is dropped. In the run the old key stayed connected until `link` moved the host to the new one, and both showed in the list (`retiring`, then after revoke `revoked`). Grace `0` disconnects the old key at once.

**Leaked agent key**: Agent keys page, Revoke (or `POST /api/agent-keys/{id}/revoke`). The WebSocket of that key closes at once (code 1008), the next dial gets 401. Create a new key for the host and link it. Revoking is audited (`agentkey.revoke`). Disable the legacy shared key (Agent keys page) once every host has its own.

**Admin password**: Account page, Change password. Lost: `pm2go hub --reset-admin` on the hub machine prints a new temporary password and ends the sessions of `admin`. `pm2go hub --show-keys` only prints the initial password (valid until it is changed). Other users: Users page, Reset password and End sessions. The first-run `admin_password` stays in `config.json` as plain text after the change and is not used any more; remove the line if you do not want it on disk.

**API tokens**: Account page, revoke and create again. **Channel secrets** (Telegram token, Slack URL, webhook secret): edit the channel and enter the new value; leaving the field empty keeps the old one. **Session secret and TLS**: the certificate files are re-read on change or `SIGHUP`, no restart.

## 8. Upgrade and rollback

### Hosts (daemon and agent), Linux only

The dashboard Updates page, or the CLI on the host (all **not run here**: they refuse on macOS and on a build without a release channel; output seen: `error: this is a development build (no release channel); it never updates itself` and `error: over-the-air updates are supported on Linux only (this is darwin)`):

```sh
pm2go version                 # version, channel
pm2go update status           # version, channel, mode, state, rollback available
pm2go update check            # asks the signed release source
pm2go update apply            # daemon swaps its binary and re-executes; applications keep running
pm2go update rollback         # restores pm2go.prev
```

A new binary that does not start twice in a row is rolled back by itself (`rolled_back` state, `update_failed` alert). The daemon directory must be writable by the daemon user (`~/.local/bin/pm2go`, not a root owned `/usr/local/bin`). Policy and a staged rollout over several hosts (canary first, then batches) are on the Updates page. Details and troubleshooting: [pm2go-ota.md](pm2go-ota.md).

### Hub, Docker (not run here: no Docker on the test machine)

```sh
cd servers/pm2go/deploy
./update.sh --dry-run -v        # shows what it would do
./update.sh                     # pull, backup, restart the hub only, wait for health, roll back on failure
```

Without Docker the script stops at once (`ERROR: docker not found`, run here). Its logic is covered by the shell tests (`sh ops-kit/tests/run.sh sh`: 94 + 52 + 7 checks passed here, with a fake docker). It compares image ids, runs `pm2go hub backup` first (`OPSKIT_BACKUP_COMMAND=hub`), and on a failed health check starts the previous image by id. After a schema migration the previous version cannot open the new database, so a rollback of that kind needs the backup: take the archive named in the script output and restore it with section 6, using the old image. To pin a version by hand: `PM2GO_IMAGE_TAG=<older version> docker compose up -d`.

Update the hub before the hosts when a release changes the agent protocol. Before and after: `curl -s $HUB/healthz` (`ok`), Updates page (hub version), `pm2go hub --check-config`.

## Quick reference

| Question | Command |
|----------|---------|
| Hub alive? | `curl -s $HUB/healthz` prints `ok` |
| Config valid? | `pm2go hub --check-config` (exit 0 `configuration ok`, 1 with every problem) |
| Daemon alive on a host? | `pm2go ping`, `pm2go report` |
| Which host is offline and why? | Servers page, `pm2go.log` on the host, audit rows `agentkey.auth` |
| Channel works? | `pm2go hub test-alert [--channel ID]` |
| Sizes? | `du -sh <hub home>/*`, `/api/logs/stats` |
| Backup / restore | `pm2go hub backup`, `pm2go hub restore FILE [--force]` (hub stopped) |
| Lost admin password | `pm2go hub --reset-admin` |
| One request in the logs | search the hub log for the `request_id` shown in the error toast |
