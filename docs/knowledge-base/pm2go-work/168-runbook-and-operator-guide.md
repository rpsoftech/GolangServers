# #168: Troubleshooting runbook and operator guide

Status: done
Branch: docs/runbook-operator-guide
PR: https://github.com/rpsoftech/GolangServers/pull/178
Issue: https://github.com/rpsoftech/GolangServers/issues/168
Size: S-M | Lane: docs | Needs first: none
Hot files: docs only

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: New files `pm2go-runbook.md`, `pm2go-operator-guide.md`, `img/*.png`; README index rows; two in-place doc corrections (below). Why: issue scope, and the documentation rule (`orchestration-playbook.md`).
- 2026-11-30: Screenshots are 800 px wide PNGs from the built-in browser, palette-reduced (at most 256 colours, no dithering) to 17 to 120 KB each. Why: "small PNG files"; the repo should not grow by megabytes.
- 2026-11-30: The dashboard help link is not done. The dashboard has no help link, adding one is a UI code change and this issue is docs only. Follow-up: issue #175. Why: the issue says no code changes unless a bug is found.
- 2026-11-30: Runbook sections for Docker, systemd, Linux OTA and a real Telegram bot keep the commands from the design docs and say "not run here". Why: no Docker, Linux or bot on the test machine; claiming them verified would be false.

## Log

Setup: `go build -o pm2go ./servers/pm2go` from this branch (merged with `origin/feat/pm2go-process-manager`, already up to date). Hub `PMGO_HUB_HOME=<tmp>/hubhome pm2go hub --listen 127.0.0.1:18168`, host A daemon `PMGO_HOME=<tmp>/home` linked as `laptop-1`, host B daemon `PMGO_HOME=<tmp>/home2` linked as `laptop-2`, local webhook listener (python) on 18169, macOS 27, arm64.

### Run and checked (output compared with the runbook text)

| Runbook section | What was run |
|-----------------|--------------|
| Conventions | `hub --check-config` (`configuration ok`, exit 0; typo key `lisen` gives `1 configuration problem(s): config.json has an unknown key "lisen" (typo?)`, exit 1); `hub --show-keys`; first-run output; login API; forced password change in the browser |
| 1 Agent not connecting | link with a wrong key: `pm2go.log` lines `hub refused this agent: ... bad agent key` and `too many failed attempts, wait a moment`; connection refused with backoff 4 s, 8 s then 30 s; `pm2go ping`, `pm2go report`; audit rows `agentkey.auth` (detail `wrong`); a wrong key writes no hub log line; create key, `pm2go link --key-file`, host online |
| 2 Alerts not arriving | `hub test-alert` (webhook ok, Telegram `telegram 401: Unauthorized`, exit 1); `/api/alerts/history`, `/api/alerts/deliveries`; real alerts from a crash looping process (Restart loop, Restart loop severe, Error burst), webhook received each; silence created through the API (the `suppressed` field of `/api/alerts/active` means "covered by a higher level", not silenced) |
| 3 High CPU | `ps -o ... -p $(cat hub.pid)`, the request-count-by-route script over the hub log |
| 4 Database too big | `du`, `sqlite3 -readonly ... dbstat` and row counts, `/api/logs/stats`, `PUT /api/logs/retention`, `DELETE /api/logs` (refusal text and `{"deleted":20}`); `vacuum` on a copy of `hub.db` (`auto_vacuum` is 0, `integrity_check` ok) |
| 5 Disk full | `pm2go flush all` (8.0K to 0B) |
| 6 Restore | `hub backup` (default path and `--out`, `--no-logs`), restore refused while the hub runs (even with `--force`), restore into a fresh home, restore refused without `--force`, truncated archive (`hub.db: unexpected EOF`), real stop (`kill`, `hub.pid` removed, agent retries), `restore --force`, start, login works, hosts reconnect |
| 7 Rotate keys | rotate with grace 2 (old key `retiring`, new key active), relink, revoke; key created after the backup unknown after restore, host got `bad agent key` until relinked |
| 8 Upgrade | `pm2go update check|status|rollback|apply --force` (messages for a dev build and for darwin); `servers/pm2go/deploy/update.sh --dry-run` (`ERROR: docker not found`); `sh ops-kit/tests/run.sh sh` (7, 94 and 52 checks passed) |

Screenshots taken from the running dashboard: first-login, servers, server, server-processes, process, issues, logs, alerts, channels, agent-keys, settings, settings-backups, updates, users, audit, account.

### Could not run

- Docker paths: `docker compose exec/run/stop`, `update.sh` real run, hardened overlay, container logs and `docker stats`. No Docker on this machine.
- Linux only: systemd units and `pm2go startup`, over-the-air update and rollback on a release channel, cgroup limits, `top -H`. OTA also needs a binary from the release pipeline (a dev build has no channel).
- Real Telegram: BotFather, chat id lookup and a successful delivery. Only a fake token (401) was sent to `api.telegram.org`.
- Dashboard pages that need SDK data (requests and traces, profiling, custom metrics) were not screenshotted; no SDK app ran.
- Viewer and operator views (users `olivia` and `victor` were created but not signed in). The role table comes from `pm2go-accounts.md`.
- A real crash (power loss) restore, a restore of the container volume mount point, TLS and ACME.

### Doc mismatches found and fixed in place

- `pm2go.md` (dashboard pages): said Settings holds the Telegram form. Telegram, Slack, webhook and email are on the Channels page and Settings has Connect a server, Operations and Backups. Also added Logs, Channels and Agent keys to the page list.
- `pm2go-deploy.md` (section 5, Verify): said to send a test Telegram message "from Settings". Now Channels "Send test" or `pm2go hub test-alert`.
- Issue text: asks for a "hub dashboard help link". None exists: follow-up #175.

### Observations (not bugs, written into the runbook)

- `config.json` keeps the first-run `admin_password` in plain text after the password was changed (the value is not used any more). Related to #163 (encrypt secrets).
- `pm2go hub --show-keys` still prints the initial admin password after it was changed (it just does not work any more).
- `pm2go start ... --max-restarts 4` on a process that runs 1 s before exiting never reaches the limit: the restart counter reached 116 (the limit counts consecutive unstable runs and `min_uptime` defaults to 1 s, so each run counted as stable). Expected from `pm2go-cli.md`; mentioned here because it surprised the tester.

## Handoff

Docs only. Merge, then the coordinator ticks the status doc. Screenshots must be retaken when the dashboard layout changes (the steps are: build, `pm2go hub` with a temp `PMGO_HUB_HOME`, two linked daemons, a crash looping process, a webhook and a fake Telegram channel, built-in browser at 1200x760).

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #168 runbook and operator guide: done (docs, screenshots). Dashboard help link moved to #175.
