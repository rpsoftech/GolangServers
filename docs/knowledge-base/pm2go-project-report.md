# pm2go project report

One page for a reader who was not there: what the project is, what was targeted, what is done, what is not verified, what is pending, which bugs and risks are known, and what could improve. Written 2026-11-30, refreshed 2026-12-31: everything is on `main` since PR #88 merged on 2026-12-02. Details per topic are in the files linked below; live issue state is on GitHub (roadmap issue #146) and `pm2go-work/board.sh`.

## Target

An internal, Linux-first clone of PM2 (process manager) plus PM2 Plus (web monitoring), written in Go inside this monorepo (`servers/pm2go`). No billing and no plans. Targets from the owner:

- A PM2-compatible process manager: start, stop, restart, reload, scale, logs, save, resurrect, ecosystem files, startup scripts.
- A web dashboard for many servers: processes, CPU and memory, logs, errors (issues), metrics, remote control, deployments, tracing and profiling.
- Alerts with levels, sustained thresholds (consistent resource use, error counts over a window), escalation, reminders, silences, quiet hours; Telegram first, plus Slack, webhook, email.
- Hub in Docker behind Caddy, image published to GHCR with STAGING and PRODUCTION channels like the other components; hosts run one binary with systemd.
- Work run through GitHub issues and parallel sessions, with shared records so nothing is lost (see [orchestration-playbook.md](orchestration-playbook.md)).

## Architecture in one paragraph

One binary with several roles: CLI, daemon (supervisor, unix socket JSON-RPC), agent (outbound WebSocket to the hub), hub (net/http, SQLite, embedded vanilla JS dashboard), and an SDK over the daemon socket (Go, Node.js, Python). Map: [pm2go-dev-guide.md](pm2go-dev-guide.md), generated graph: [graph/GRAPH.md](graph/GRAPH.md), behaviour: [pm2go.md](pm2go.md).

## Done (merged to `main`)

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
| Windows (after PR #88) | monitoring, Windows service and installer, supervision with Job Objects, OTA update, `run_as` another account, Python apps, apps on a logged-in user's desktop; stop command per app (all systems) | #225 #226 #231 #232 #233 #234, PRs #259 #266 | [pm2go-windows.md](pm2go-windows.md), [pm2go-run-as.md](pm2go-run-as.md), [pm2go-stop-command.md](pm2go-stop-command.md), [pm2go-python.md](pm2go-python.md), [pm2go-user-session.md](pm2go-user-session.md) |
| Tests | fake `/proc`, end-to-end hub+agent+daemon test, JS unit tests, Windows CI job | #139 | [pm2go-testing.md](pm2go-testing.md) |
| Working practice | orchestration playbook, work files per issue, engineering practices checklist, lessons page | n/a | [orchestration-playbook.md](orchestration-playbook.md), [engineering-practices.md](engineering-practices.md), [lessons.md](lessons.md) |

## Not verified on real infrastructure (#106, needs a person)

Docker image and compose stack run by hand on the platform, Caddy block and HTTPS, `/proc` numbers against `top` on a real host, `pm2go startup` and reboot, real Telegram delivery (only fake servers so far), Let's Encrypt (autocert), first real OTA update, restore of a real backup, ops-kit update script on a real host, `pm2go startup --user` with a real systemd. Windows features ran in the Windows CI job only, not on a real Windows server.

Checked in Linux containers, which is not the same as a real host: `/proc` numbers, shared socket, daemon restart, ACME against a test CA, `pm2go startup` under systemd without a reboot ([pm2go-linux-verify.md](pm2go-linux-verify.md)).

## Pending (open)

| Item | What | Who | Notes |
|------|------|-----|-------|
| #106 | verify on real infrastructure (Docker on the platform, Caddy, `/proc` against `top`, `pm2go startup` after reboot, real Telegram, Let's Encrypt, first OTA update, restore, ops-kit update script) | owner | manual |
| #220 | two daemon tests fail now and then under the race detector | session | wait for the state instead of reading it once, as in #211 |
| #201 | upload backups to the owner's file server through a durable queue | deferred | pm2go is on `main`; still waits for the owner to confirm the file server contract |
| later | browser end-to-end tests with accessibility checks, second backup bucket and encryption, session idle timeout, signed hub-to-agent commands, hub high availability | owner decides | state and decision per item: [pm2go-next-wave.md](pm2go-next-wave.md) |

Everything else from the earlier list (#131 to #145, #162 to #171) is merged. Order and history of the waves: [pm2go-next-wave.md](pm2go-next-wave.md). Handover for a new coordinating session: [coordinator-handover.md](coordinator-handover.md).

## Known bugs and risks

- Flaky `TestSharedSocketServedByManyPids` and `TestRestartAllStopsInReverseAndStartsInOrder`: #220. The earlier flaky tests (#170, #211) are fixed.
- The job `tests on windows` no longer uses `continue-on-error` and blocks the release job, but `pm2go-ok` does not list it in `needs`, although the notes of #171 say it does. A pull request with failing Windows tests still gets a green `pm2go-ok`: look at the Windows job itself.
- The weekly `pm2go soak` run of 2026-12-27 failed: heap reached 1303 MB, limit 1024 MB. The run of 2026-12-20 on the same commit passed with 862 MB, the ones of 2026-12-13 and 2026-12-06 with 918 MB and 735 MB. Cause not looked into, no issue yet.
- pm2go-only PRs no longer run repo-wide govulncheck (trade-off of the scoped CI): a dependency vulnerability is found by the next non-pm2go PR or a `go.mod` change. Dependabot monthly updates cover it.
- Every merge to `main` that touches pm2go releases it to STAGING and publishes the hub image as `:staging`. Nothing has been promoted to `:production` yet.
- `start` and `delete` from the dashboard run arbitrary commands as the daemon user: admin only, audited; consider disabling by default (#162 discussion).
- SQLite single writer: documented limit; move to Postgres when the hub needs it (not planned).
- GitHub API calls from this machine sometimes stall (TLS handshake timeouts, `gh cache delete` on large caches): use `timeout` and retry in scripts.

## Improvement ideas (not yet issues)

- Hub high availability (warm standby), signed hub-to-agent commands, per-process environment and config diff between restarts, Helm chart, macOS production support, dashboard i18n, per-tenant separation (not needed: internal single tenant).

## Repository state

`main` contains everything above. PR #88 is merged and the integration branch is deleted. Published: hub image `ghcr.io/rpsoftech/pm2go-hub` (public, `:staging`), releases `pm2go-v0.1.0` (2026-12-03) to `pm2go-v0.3.0` (2026-12-30).
