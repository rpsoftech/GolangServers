# pm2go status checklist

Last updated 2026-12-31. pm2go is on `main` since 2026-12-02 (PR #88); this list covers `main` up to PR #266. The whole-project view is in `pm2go-project-report.md`, the wave history and the state of the "later" items in `pm2go-next-wave.md`. Tick boxes as you verify. Deployment steps are in `pm2go-deploy.md`, design in `pm2go.md`.

The roadmap with checkboxes is issue #146. Open issues: #106, #201 and #220. The issue board and order of work are in `pm2go-work-log.md`, live status and decisions per issue in `pm2go-work/`; the code map is in `pm2go-dev-guide.md`.

## Built (in the repository, covered by tests unless noted)

### Process manager (daemon and CLI)
- [x] start / stop / restart / delete / list / describe by id, name, namespace or `all`
- [x] restart policy: autorestart, `max_restarts`, `min_uptime`, `restart_delay`, exponential backoff, `stop_exit_codes`
- [x] graceful stop (SIGTERM to process group, then SIGKILL after `kill_timeout`)
- [x] instances, `scale`, rolling `reload`
- [x] `watch` (polling), `cron_restart`, `max_memory_restart`
- [x] log files with size rotation and gzip, `logs` tail, `flush`
- [x] `save` / `resurrect`, JSON ecosystem files with `env_<profile>`, `--only`
- [x] `startup` / `unstartup` systemd unit generation (install, restart and removal run in a systemd container, see `pm2go-linux-verify.md`; not run on a real host, no reboot test)
- [x] CPU, memory, host metrics from `/proc` (checked against known loads in Linux containers, see `pm2go-linux-verify.md`; not compared with `top` on a real host)

### Hub and dashboard
- [x] agent connection (outbound WebSocket), snapshots, events, log batches, remote commands
- [x] SQLite storage, retention pruning
- [x] dashboard: servers, server detail with charts, process detail with live logs, issues, alerts, settings
- [x] login with session cookie, agent key, login back-off, WebSocket origin check
- [x] issues grouping from error log lines

### Alerts and Telegram
- [x] leveled rules (info, warning, critical) with sustained duration, reminders, resolved messages, escalation
- [x] rule types: host CPU, memory, disk, load, process CPU, memory, errored, restart loop, log error rate, server offline
- [x] 13 default rules seeded
- [x] Telegram sender with per-chat minimum level, rate limit, retry (tested against a fake server, **not against the real Telegram API**)

### Deployment files
- [x] `Dockerfile`, `docker-compose.yml`, `Caddyfile.host`, `Caddyfile.container`, `.env.example`
- [x] reverse proxy support (`PMGO_TRUST_PROXY`), `/healthz`
- [x] GitHub workflows: `pm2go.yml` (gofmt, vet, race tests, Linux build, image build with `/healthz` smoke test on PRs, Linux amd64/arm64 release binaries with `SHA256SUMS` on tag `pm2go-v*`) and `pm2go-image.yml` (hub image to GHCR: `:staging` on every push to `main`, `:production` and `:<version>` by manual promotion; green on `main` since 2026-12-02, nothing promoted to `:production` yet)
- [ ] compose stack not yet run by hand on the platform (#106); CI builds the image and checks `/healthz`

## Installed / required on your platform (check each)

- [ ] Docker and compose plugin on the hub server
- [ ] DNS record for the dashboard name pointing at the hub server
- [ ] Caddy on the platform, with ports 80 and 443 reachable (option A) or the compose Caddy profile (option B)
- [ ] Telegram bot created with @BotFather, bot token saved
- [ ] chat ids known and the bot added to each group or started by each user
- [ ] `pm2go` binary on each monitored host (`/usr/local/bin/pm2go`)
- [ ] systemd on each monitored host (for `pm2go startup`)
- [ ] outbound HTTPS from each host to the hub

## Pending work

### Verify first (nothing here is proven on real infrastructure) (#106)
- [ ] build the Docker image and run the compose stack
- [ ] reload host Caddy with the new block and open the dashboard over HTTPS
- [ ] run the daemon on a real Linux host and check `/proc` CPU and memory numbers against `top`
- [ ] `sudo pm2go startup daemon`, reboot the host, confirm processes come back
- [ ] real Telegram test message and one full alert cycle (firing, reminder, resolved)
- [ ] load test: many processes and chatty logs, watch hub CPU and database size (the weekly `pm2go soak` workflow does this in CI, see `pm2go-load.md`; not done on a real hub)

### Features built after the first version
- [x] Go SDK for custom metrics, actions and error reports, with a daemon socket for apps (#103, merged)
- [x] transaction tracing: SDK middleware, route statistics, traces, waterfall, latency and error-rate alerts (#104, merged)
- [x] remote CPU, heap, goroutine, mutex and block profiling with flamegraph and download (#105, merged)
- [x] deployment tracking: git revision per process, deployments list, chart markers, `deployment` alert rule (#96, merged)
- [x] `pm2go deploy` over ssh and git (#97, merged; real ssh checked by hand against a throwaway local sshd)
- [x] daemon restart keeps managed processes running, new daemon adopts them (#99, merged; Linux CI green after fixing two adoption races)
- [x] shared listening socket (fd passing) and `wait_ready` readiness (#98, merged; checked on Linux in Docker, #199)
- [x] YAML ecosystem files, `ignore_watch` globs (#92, merged)
- [x] alert channels (Telegram, Slack, signed webhook, SMTP), silences, quiet hours (#100, merged; only fake servers so far, real Telegram still unverified)
- [x] local user accounts, roles (viewer, operator, admin), API tokens, audit log (#102, merged; SSO came later with #135)
- [x] optional TLS inside the hub: certificate files with reload, autocert, `--hub-ca` for agents (#95, merged; the ACME path is checked against the Pebble test CA, not against the real Let's Encrypt)
- [x] persistent log storage and search in `logs.db`, ring preloaded after a hub restart (#101, merged)
- [x] `monit` terminal dashboard (#94, merged)
- [x] GitHub Actions workflow for tests, Linux binaries and the Docker image (#91, merged; first real CI run on the PR)

### Known limits
- SSO with OIDC exists (#135); local accounts keep working.
- `startup --user` generates user-level units (#138, merged); not run on a real systemd host yet.
- Windows: hosts can be monitored and apps supervised (#225, #226, #231 to #234); the hub does not run on Windows. Tested in the Windows CI job, not on a real Windows server (`pm2go-windows.md`).
- The `ps`-based fallback sampler is for development on macOS only.

### Also merged since this list was written
- [x] #100 #101 #102 alert channels, log search, accounts; #122 OTA updates; #128 PM2 CLI parity; #129 process options; #130 health checks and start order; #132 per-host agent keys; #133 backup and restore; #138 user-level systemd; #139 test layers; #140 Node.js and Python SDKs; #141 ops kit; #142 JSON logs, request ids, heartbeat; #144 CI hygiene; scoped CI jobs (#160)
- [x] wave C merged 2026-11-30: #135 SSO with OIDC (PR #190), #137 dashboard tags, groups, search, mobile, light theme, CSV (PR #191), #165 disk, network, fds, threads and IO metrics (PR #188), #167 deb and rpm packages with install script (PR #187), #169 Telegram inline buttons (PR #189); see the notes per issue in `pm2go-work/`
- [x] wave D merged 2026-12-01: #175 (PR #200), #166 (PR #202), #199 (PR #203, checks run in Docker on Linux)
- [x] wave E merged 2026-12-01: #195 (PR #207), #196 (PR #208), #197 (PR #205), #198 (PR #206), #143 (PR #210); review fixes in PR #209
- [x] #211 flaky `TestEndToEnd` restart check, closed 2026-12-01 (PR #213)
- [x] PR #88 merged to `main` 2026-12-02; hub image published to GHCR as `:staging`; tagged releases `pm2go-v0.1.0` to `pm2go-v0.3.0`
- [x] after the merge, all on `main`: review follow-ups (PRs #221, #223); Windows monitoring, service and installer (#225, PR #228); Windows supervision (#226, PR #230); OTA update on Windows (#233, PR #235); stop command per app (#232, PR #236); supervisor tests on Windows (#234, PR #237); `run_as` another Windows account (#231, PR #238); Python apps on Windows (PR #259); apps on the desktop of a logged-in Windows user (PR #266)
- [ ] still open: #106 manual verification (real Telegram, reboot), #220 flaky daemon tests, #201 backup upload (deferred, see `pm2go-next-wave.md`)

### Also tracked
- [x] hub schema migrations (#89)
- [x] dashboard `app.js` split into modules (#90), CLI unit tests (#93)
