# pm2go status checklist

Last updated 2026-11-30 after PRs up to #161 merged into the integration branch. The whole-project view is in `pm2go-project-report.md`, the plan for the next session in `pm2go-next-wave.md`. Tick boxes as you verify. Deployment steps are in `pm2go-deploy.md`, design in `pm2go.md`.

The roadmap with checkboxes is issue #146. Every open item below is tracked as a GitHub issue (#89 to #106). The issue board and order of work are in `pm2go-work-log.md`, live status and decisions per issue in `pm2go-work/`; the code map is in `pm2go-dev-guide.md`.

## Built (in the repository, covered by tests unless noted)

### Process manager (daemon and CLI)
- [x] start / stop / restart / delete / list / describe by id, name, namespace or `all`
- [x] restart policy: autorestart, `max_restarts`, `min_uptime`, `restart_delay`, exponential backoff, `stop_exit_codes`
- [x] graceful stop (SIGTERM to process group, then SIGKILL after `kill_timeout`)
- [x] instances, `scale`, rolling `reload`
- [x] `watch` (polling), `cron_restart`, `max_memory_restart`
- [x] log files with size rotation and gzip, `logs` tail, `flush`
- [x] `save` / `resurrect`, JSON ecosystem files with `env_<profile>`, `--only`
- [x] `startup` / `unstartup` systemd unit generation (generation is unit-tested by build only; install not run on a real host)
- [x] CPU, memory, host metrics from `/proc` (written for Linux, cross-compiled, **not run on Linux yet**)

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
- [x] GitHub workflows: `pm2go.yml` (gofmt, vet, race tests, Linux build, image build with `/healthz` smoke test on PRs, Linux amd64/arm64 release binaries with `SHA256SUMS` on tag `pm2go-v*`) and `pm2go-image.yml` (hub image to GHCR: `:staging` on every push to `main`, `:production` and `:<version>` by manual promotion; not yet run on `main`)
- [ ] image and compose stack not yet run by hand (Docker not installed on the development machine); first CI run is the first real build (#106)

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
- [ ] load test: many processes and chatty logs, watch hub CPU and database size

### Features not built yet
- [x] Go SDK for custom metrics, actions and error reports, with a daemon socket for apps (#103, merged)
- [x] transaction tracing: SDK middleware, route statistics, traces, waterfall, latency and error-rate alerts (#104, merged)
- [x] remote CPU, heap, goroutine, mutex and block profiling with flamegraph and download (#105, merged)
- [x] deployment tracking: git revision per process, deployments list, chart markers, `deployment` alert rule (#96, merged)
- [x] `pm2go deploy` over ssh and git (#97, merged; real ssh checked by hand against a throwaway local sshd)
- [x] daemon restart keeps managed processes running, new daemon adopts them (#99, merged; Linux CI green after fixing two adoption races)
- [x] shared listening socket (fd passing) and `wait_ready` readiness (#98, merged; tested on macOS only)
- [x] YAML ecosystem files, `ignore_watch` globs (#92, merged)
- [x] alert channels (Telegram, Slack, signed webhook, SMTP), silences, quiet hours (#100, merged; only fake servers so far, real Telegram still unverified)
- [x] local user accounts, roles (viewer, operator, admin), API tokens, audit log (#102, merged; SSO phase 2 not built)
- [x] optional TLS inside the hub: certificate files with reload, autocert, `--hub-ca` for agents (#95, merged; the Let's Encrypt path is not verified against the real service)
- [x] persistent log storage and search in `logs.db`, ring preloaded after a hub restart (#101, merged)
- [x] `monit` terminal dashboard (#94, merged)
- [x] GitHub Actions workflow for tests, Linux binaries and the Docker image (#91, merged; first real CI run on the PR)

### Known limits
- SSO with OIDC exists (#135); local accounts keep working.
- `startup --user` generates user-level units (#138, merged); not run on a real systemd host yet.
- The `ps`-based fallback sampler is for development on macOS only.

### Also merged since this list was written
- [x] #100 #101 #102 alert channels, log search, accounts; #122 OTA updates; #128 PM2 CLI parity; #129 process options; #130 health checks and start order; #132 per-host agent keys; #133 backup and restore; #138 user-level systemd; #139 test layers; #140 Node.js and Python SDKs; #141 ops kit; #142 JSON logs, request ids, heartbeat; #144 CI hygiene; scoped CI jobs (#160)
- [x] wave C merged 2026-11-30: #135 SSO with OIDC (PR #190), #137 dashboard tags, groups, search, mobile, light theme, CSV (PR #191), #165 disk, network, fds, threads and IO metrics (PR #188), #167 deb and rpm packages with install script (PR #187), #169 Telegram inline buttons (PR #189); see the notes per issue in `pm2go-work/`
- [x] wave D merged 2026-12-01: #175 (PR #200), #166 (PR #202), #199 (PR #203, checks run in Docker on Linux)
- [x] wave E merged 2026-12-01: #195 (PR #207), #196 (PR #208), #197 (PR #205), #198 (PR #206), #143 (PR #210); review fixes in PR #209
- [ ] still open: #106 manual verification (real Telegram, reboot), #211 flaky e2e test, #201 deferred (see `pm2go-next-wave.md`), PR #88 review

### Also tracked
- [x] hub schema migrations (#89)
- [x] dashboard `app.js` split into modules (#90), CLI unit tests (#93)
