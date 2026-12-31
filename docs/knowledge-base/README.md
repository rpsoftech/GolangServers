# Knowledge base

Reference notes per component: design decisions, limits, lessons and release notes. Read the matching file before changing a component, and update it in the same PR as the change.

| File | Covers |
|------|--------|
| [mysql-backup-exe.md](mysql-backup-exe.md) | `servers/jwelly/mysql-backup-exe` |
| [whatsapp-server.md](whatsapp-server.md) | `servers/whatsapp-server` and shared `functions/whatsapp` |
| [tunnel-client.md](tunnel-client.md) | `servers/tunnel-client`: chisel reverse tunnel client, reconnect loop, shutdown, known gaps |
| [soham-whatsapp.md](soham-whatsapp.md) | `servers/soham` relay server, WhatsApp client and `common` |
| [release-pipeline.md](release-pipeline.md) | `utility/deploy` and `.github/workflows/release.yml` |
| [pm2go.md](pm2go.md) | `servers/pm2go`: process manager, agent, hub, dashboard, alerts (behaviour and design) |
| [pm2go-dev-guide.md](pm2go-dev-guide.md) | pm2go code map, how to add things, rules for contributors and parallel sessions |
| [pm2go-deploy.md](pm2go-deploy.md) | pm2go hub with Docker and Caddy, hosts with systemd, TLS options |
| [pm2go-alert-ack.md](pm2go-alert-ack.md) | pm2go alert acknowledge (API, reminders, audit), rule runbook links and description, flapping detection (thresholds, held messages, critical hourly reminder) |
| [pm2go-log-pattern-alerts.md](pm2go-log-pattern-alerts.md) | pm2go alert rules that match log text (text or RE2 regex, count in a window, scopes, evaluation budget, secret masking) |
| [pm2go-telegram-bot.md](pm2go-telegram-bot.md) | pm2go Telegram inline buttons on alerts: acknowledge, silence 1 h, restart; polling, user mapping, roles, expiry, replay, audit |
| [pm2go-run-as.md](pm2go-run-as.md) | pm2go `run_as` on Windows: run an app as another local or domain account, credential store (DPAPI, `pm2go credential`), start path (LogonUser, token, Job Object), privileges, stop command, limits (#231) |
| [pm2go-windows.md](pm2go-windows.md) | Windows: monitoring (sampler, monitor-only processes and services, service, install.ps1, release zip, #225) and supervising executables (Job Objects, CTRL_BREAK stop, log rotation, adoption, unsupported options, #226), the supervisor tests that run on Windows with the script app and which stay Unix only (#234), run as another account (#231, see pm2go-run-as.md) |
| [pm2go-python.md](pm2go-python.md) | Python apps under pm2go: unbuffered UTF-8 output, how the interpreter is found (the app's PATH before the daemon's), desktop apps and MetaTrader 5 in session 0, `SIGBREAK` on stop |
| [pm2go-user-session.md](pm2go-user-session.md) | `user_session`: run an app on the desktop of a logged-in Windows user (MetaTrader 5 and other desktop programs) |
| [pm2go-stop-command.md](pm2go-stop-command.md) | pm2go `stop_command` per app (CLI flag, ecosystem key, hub API): runs before the signal, fallback to signal and kill after `kill_timeout`, environment, limits (#232) |
| [pm2go-ops-logging.md](pm2go-ops-logging.md) | pm2go hub JSON logs and request ids, `--check-config`, secrets off command lines, heartbeat, hub name and test-alert |
| [pm2go-security.md](pm2go-security.md) | pm2go hub rate limits (per client and per token, off switch), CSRF token for cookie sessions, security headers |
| [pm2go-status-page.md](pm2go-status-page.md) | pm2go hub public read-only status page (/status): opt-in items, privacy, uptime from events, cache, own rate limit, strict CSP, framing decision |
| [pm2go-secrets.md](pm2go-secrets.md) | pm2go hub encryption of stored secrets at rest (AES-256-GCM): key sources, first-run decision, rotation, backup and restore with the key |
| [pm2go-config-xfer.md](pm2go-config-xfer.md) | pm2go hub export and import of rules, channels, silences, tags and settings (JSON or YAML): file format, secret placeholders and sealed block, dry run and one transaction, CLI |
| [pm2go-sso.md](pm2go-sso.md) | pm2go hub single sign-on with OpenID Connect (code flow, PKCE): setup per provider, settings, provisioning and role mapping, disable-password-login lockout rules, ID token security checklist |
| [pm2go-protocol.md](pm2go-protocol.md) | pm2go agent and hub wire protocol version in `Hello`, compatibility rule, version skew badge and alert |
| [pm2go-cgroups.md](pm2go-cgroups.md) | pm2go cgroup v2 limits per app (`memory_limit`, `cpu_limit`, `pids_limit`), delegation, limit events |
| [pm2go-metrics-endpoint.md](pm2go-metrics-endpoint.md) | pm2go Prometheus metrics: hub `/metrics` (API token or loopback listener), daemon `--metrics-listen`, families, cardinality caps, Grafana and alert examples |
| [pm2go-dashboard-ux.md](pm2go-dashboard-ux.md) | pm2go dashboard server tags and groups (migration 13), search and shortcuts, mobile layout, light theme and contrast tests, CSV export (columns, formula injection guard, streaming) |
| [pm2go-packaging.md](pm2go-packaging.md) | pm2go deb and rpm packages (nfpm), checksum-verifying `install.sh`, release notes from PR titles, CI artifacts |
| [pm2go-add-server.md](pm2go-add-server.md) | Add-server dialog and the one-line agent install command (`/install.sh`, `--hub --key`) |
| [pm2go-api.md](pm2go-api.md) | OpenAPI spec of the hub API, the route check test, the generated Postman collection, how to add a route |
| [pm2go-host-metrics.md](pm2go-host-metrics.md) | pm2go disk per mount, network per interface, per-process fds, threads and IO: fields, mount allow and ignore lists, sample and storage interval, caps and retention, `system_mount` and `proc_fds` alerts |
| [pm2go-linux-verify.md](pm2go-linux-verify.md) | pm2go checks run for real in Linux Docker containers: shared socket, `/proc` numbers, daemon restart, ACME against Pebble, `pm2go startup` in systemd; results and lessons |
| [pm2go-container-verify.md](pm2go-container-verify.md) | pm2go hub image and compose stack, Caddy with a local CA, log rotation, server-offline alert and a load run, measured in Docker (part of #106); findings and what still needs a real server |
| [pm2go-runbook.md](pm2go-runbook.md) | pm2go troubleshooting runbook: agent not connecting, alerts not arriving, high hub CPU, database too big, disk full, restore, key rotation, upgrade and rollback (commands run against a real hub) |
| [pm2go-operator-guide.md](pm2go-operator-guide.md) | pm2go operator guide: dashboard tour with screenshots (`img/`), roles, alerts setup, Telegram setup |
| [pm2go-project-report.md](pm2go-project-report.md) | whole-project report: target, done, not verified, pending, known bugs, ideas |
| [pm2go-next-wave.md](pm2go-next-wave.md) | plan for the next working session: waves, conflict map, reserved migrations, worker prompt template |
| [pm2go-wave-c.md](pm2go-wave-c.md) | ready-to-use prompts for the next worker sessions (wave C) |
| [coordinator-handover.md](coordinator-handover.md) | handover for a new coordinating session: state, open items, start prompt, close-out report template |
| [coordinator-setup.md](coordinator-setup.md) | setting up the coordinating session on another machine, how to start a wave there |
| [pm2go-status.md](pm2go-status.md), [pm2go-assessment.md](pm2go-assessment.md) | pm2go done, pending and improvement lists |
| [pm2go-work-log.md](pm2go-work-log.md), [pm2go-work/](pm2go-work/) | pm2go issue board, order of work, one status file per issue |
| [pm2-go-feature-analysis.md](pm2-go-feature-analysis.md) | PM2 and PM2 Plus feature research behind pm2go |
| [engineering-practices.md](engineering-practices.md) | engineering practices checklist with status per practice, what is planned, what is reference for other projects |
| [ci-hygiene.md](ci-hygiene.md) | change detector, `ci-ok` aggregate check, govulncheck, actionlint, shellcheck, compose validation, Dependabot, PR template |
| [orchestration-playbook.md](orchestration-playbook.md) | how parallel sessions are coordinated: roles, branch and PR flow, conflict rules, worker prompt checklist, CI cost rules, documentation rule |
| [lessons.md](lessons.md) | dated notes about surprises (what happened, why, what to do) |
| [graph/GRAPH.md](graph/GRAPH.md) | generated code graph and knowledge graph for pm2go (JSON for agents) |

Add a file when a component gets its first notes, and list it here.

## Repo-wide conventions

- No AI or tool attribution anywhere: commits, PRs, issues, branch names, tags, code comments. No `Co-Authored-By` trailers for tools. See the project instruction file in the repository root.
- Branch names `feat/<topic>`, `fix/<topic>`, `docs/<topic>`, `chore/<topic>`. No random suffixes: renaming a pushed branch closes its PR (#65 had to be replaced by #67).
- PRs are squash-merged and need a review approval on `main`.
- After a squash merge, branches show as unmerged in `git branch --no-merged`. Check the PR state (`gh pr list --state all --head <branch>`) instead.
- Check that a PR's last commits landed in `main` before calling it done (#55 and #61 were squash-merged before their final commits were pushed and needed follow-up PRs).
- Stacked PRs: after the base PR is squash-merged, rebase each child with `git rebase --onto origin/main <old base commit>`, or the child carries the old commits and conflicts with its siblings.
- Parallel work on one component: split by files so no two PRs edit the same file.
- Before merging several related PRs, merge them together in a scratch worktree and run `go build ./...`, `go vet` and `go test -race` on the affected packages.

## Release process (all components)

A push to `main` auto-releases every component whose packages changed (found with `go list -deps`) to STAGING. A change to `go.mod` or `utility/deploy` releases all components. PRODUCTION releases are manual and need explicit approval. Auto-update only reaches builds on the same channel. Components are listed in `utility/deploy/components.go`; the soham relay server is not one of them. Build details are in [release-pipeline.md](release-pipeline.md).
