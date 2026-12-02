# pm2go project report

One page for a reader who was not there: what the project is, what was targeted, what is done, what is not verified, what is pending, which bugs and risks are known, and what could improve. Written 2026-11-30, refreshed 2026-12-02 after waves A to E (PRs up to #214) merged into the integration branch. Details per topic are in the files linked below; live issue state is on GitHub (roadmap issue #146) and `pm2go-work/board.sh`.

## Target

An internal, Linux-first clone of PM2 (process manager) plus PM2 Plus (web monitoring), written in Go inside this monorepo (`servers/pm2go`). No billing and no plans. Targets from the owner:

- A PM2-compatible process manager: start, stop, restart, reload, scale, logs, save, resurrect, ecosystem files, startup scripts.
- A web dashboard for many servers: processes, CPU and memory, logs, errors (issues), metrics, remote control, deployments, tracing and profiling.
- Alerts with levels, sustained thresholds (consistent resource use, error counts over a window), escalation, reminders, silences, quiet hours; Telegram first, plus Slack, webhook, email.
- Hub in Docker behind Caddy, image published to GHCR with STAGING and PRODUCTION channels like the other components; hosts run one binary with systemd.
- Work run through GitHub issues and parallel sessions, with shared records so nothing is lost (see [orchestration-playbook.md](orchestration-playbook.md)).

## Architecture in one paragraph

One binary with several roles: CLI, daemon (supervisor, unix socket JSON-RPC), agent (outbound WebSocket to the hub), hub (net/http, SQLite, embedded vanilla JS dashboard), and an SDK over the daemon socket (Go, Node.js, Python). Map: [pm2go-dev-guide.md](pm2go-dev-guide.md), generated graph: [graph/GRAPH.md](graph/GRAPH.md), behaviour: [pm2go.md](pm2go.md).

## Done (merged into the integration branch `feat/pm2go-process-manager`)

| Area | What | Issue / PR | Doc |
|------|------|------------|-----|
| Core | process manager, agent, hub, dashboard, alerts, Telegram, Docker and Caddy files | PR #88 base | [pm2go.md](pm2go.md) |
| Hub foundation | versioned set-based migrations, modular UI, built-in TLS | #89 #90 #95 | [pm2go.md](pm2go.md) |
| CLI | unit tests, `monit`, YAML ecosystem and `ignore_watch`, `deploy` over ssh and git, PM2 parity commands, user-level systemd (`startup --user`) | #93 #94 #92 #97 #128 #138 | [pm2go-cli.md](pm2go-cli.md), [pm2go-monit.md](pm2go-monit.md), [pm2go-deploy-command.md](pm2go-deploy-command.md), [pm2go-user-units.md](pm2go-user-units.md) |
| Daemon | shared listening socket and `wait_ready`, restart keeps children, run as another user, env files, merged logs and timestamps, health checks and start order | #98 #99 #129 #130 | [pm2go-daemon-restart.md](pm2go-daemon-restart.md), [pm2go-process-options.md](pm2go-process-options.md), [pm2go-health.md](pm2go-health.md) |
| Hub features | accounts, roles, API tokens, audit log; alert channels, silences, quiet hours; persistent log search; deployment tracking; per-host agent keys; backup and restore; JSON logs, request ids, config check, heartbeat | #102 #100 #101 #96 #132 #133 #142 | [pm2go-accounts.md](pm2go-accounts.md), [pm2go-alert-channels.md](pm2go-alert-channels.md), [pm2go-log-search.md](pm2go-log-search.md), [pm2go-deployments.md](pm2go-deployments.md), [pm2go-agent-keys.md](pm2go-agent-keys.md), [pm2go-backup.md](pm2go-backup.md), [pm2go-ops-logging.md](pm2go-ops-logging.md) |
| Observability SDKs | Go SDK, transaction tracing, remote profiling, Node.js and Python SDKs | #103 #104 #105 #140 | [pm2go-sdk.md](pm2go-sdk.md), [pm2go-tracing.md](pm2go-tracing.md), [pm2go-profiling.md](pm2go-profiling.md), [pm2go-sdk-protocol.md](pm2go-sdk-protocol.md) |
| Updates | over-the-air updates with staged rollout and rollback, signed releases | #122 #126 | [pm2go-ota.md](pm2go-ota.md) |
| Delivery | CI, release binaries, hub image with STAGING and PRODUCTION channels, ops kit (hardened compose, update script, staging timer, host watchdog), CI hygiene (change detector, `ci-ok`, govulncheck, actionlint, shellcheck, PR template, Dependabot, lessons), scoped CI jobs | #91 #141 #144 #160 | [pm2go-deploy.md](pm2go-deploy.md), [pm2go-ops-kit.md](pm2go-ops-kit.md), [ci-hygiene.md](ci-hygiene.md), [release-pipeline.md](release-pipeline.md) |
| Wave C | SSO with OIDC, dashboard tags, groups, search, mobile layout, light theme and CSV export, disk per mount, network, fds, threads and IO metrics, Telegram inline buttons, deb and rpm packages with a checksum-verifying install script | #135 #137 #165 #169 #167 | [pm2go-sso.md](pm2go-sso.md), [pm2go-dashboard-ux.md](pm2go-dashboard-ux.md), [pm2go-host-metrics.md](pm2go-host-metrics.md), [pm2go-telegram-bot.md](pm2go-telegram-bot.md), [pm2go-packaging.md](pm2go-packaging.md) |
| Wave D and E | dashboard Help link to the runbook, soak, chaos and fuzz tests, Linux checks in Docker (shared socket, metrics, ACME against a test CA, daemon restart), add-server dialog with a one-line agent install command, hub configuration export and import, alert rules that match log text, public read-only status page, OpenAPI spec with generated Postman collection and a CI route check, review fixes | #175 #166 #199 #195 #196 #197 #198 #143 | [pm2go-load.md](pm2go-load.md), [pm2go-linux-verify.md](pm2go-linux-verify.md), [pm2go-add-server.md](pm2go-add-server.md), [pm2go-config-xfer.md](pm2go-config-xfer.md), [pm2go-log-pattern-alerts.md](pm2go-log-pattern-alerts.md), [pm2go-status-page.md](pm2go-status-page.md), [pm2go-api.md](pm2go-api.md) |
| Tests | fake `/proc`, end-to-end hub+agent+daemon test, JS unit tests, Windows CI job (non-blocking) | #139 | [pm2go-testing.md](pm2go-testing.md) |
| Working practice | orchestration playbook, work files per issue, engineering practices checklist, lessons page | n/a | [orchestration-playbook.md](orchestration-playbook.md), [engineering-practices.md](engineering-practices.md), [lessons.md](lessons.md) |

## Not verified on real infrastructure (#106, needs a person)

Docker image and compose stack run by hand on the platform, Caddy block and HTTPS, `/proc` numbers against `top` on a real host, `pm2go startup` and reboot, real Telegram delivery (only fake servers so far), Let's Encrypt (autocert), first real OTA update, restore of a real backup, ops-kit update script on a real host, `pm2go startup --user` with a real systemd.

## Pending (open)

| Item | What | Who | Notes |
|------|------|-----|-------|
| PR #88 | review and merge the integration branch into `main` | owner | first push to `main` releases every component to STAGING once and publishes `ghcr.io/rpsoftech/pm2go-hub:staging`; set the GHCR package visibility afterwards |
| #106 | verify on real infrastructure (Docker on the platform, Caddy, `/proc` against `top`, `pm2go startup` after reboot, real Telegram, Let's Encrypt, first OTA update, restore, ops-kit update script) | owner | manual |
| #211 | flaky `TestEndToEnd` restart check | session | small test fix, same pattern as #170 |
| #201 | upload backups to the owner's file server through a durable queue | deferred | until pm2go is on `main` and the file server contract exists |
| later | second backup bucket and age encryption (needs a dependency decision), browser end-to-end tests with accessibility checks, session idle timeout and absolute cap (check first), signed hub-to-agent commands, hub high availability, Windows and macOS production support | none yet | see [pm2go-assessment.md](pm2go-assessment.md) |

Everything else from the earlier list (#131 to #145, #162 to #171) is merged. Order and history of the waves: [pm2go-next-wave.md](pm2go-next-wave.md). Handover for a new coordinating session: [coordinator-handover.md](coordinator-handover.md).

## Known bugs and risks

- Flaky `TestTracingEndToEnd` (timing), seen once on CI: #170. Other tracing tests use the current minute and were fixed once; audit in #170.
- The Windows test job is non-blocking (`continue-on-error`) until it has been green for 10 runs: #171.
- `ubuntu-latest` moved to Ubuntu 26.04 and dropped Python 3.9: the SDK workflow had to be changed. Pin runners: #171.
- pm2go-only PRs no longer run repo-wide govulncheck (trade-off of the scoped CI): a dependency vulnerability is found by the next non-pm2go PR or a `go.mod` change. Dependabot monthly updates cover it.
- First push of the integration branch to `main` releases every component to STAGING once (pm2go joins the release components) and publishes `ghcr.io/rpsoftech/pm2go-hub:staging`. Set the GHCR package visibility and write access after that first publish. Review of PR #88 is required by repository rules.
- `start` and `delete` from the dashboard run arbitrary commands as the daemon user: admin only, audited; consider disabling by default (#162 discussion).
- SQLite single writer: documented limit; move to Postgres when the hub needs it (not planned).
- GitHub API calls from this machine sometimes stall (TLS handshake timeouts, `gh cache delete` on large caches): use `timeout` and retry in scripts.

## Improvement ideas (not yet issues)

- Hub high availability (warm standby), signed hub-to-agent commands, per-process environment and config diff between restarts, Helm chart, Windows and macOS production support, dashboard i18n, per-tenant separation (not needed: internal single tenant).

## Repository state after the wave

Integration branch contains everything above. Open PR: #88 (integration branch to `main`). Merged branches, worktrees, sessions and caches of closed PRs were removed; `main` and the integration branch are the only remote branches.
