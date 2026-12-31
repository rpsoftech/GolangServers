# pm2go work log

Shared coordination file for every session working on pm2go. **Read this and `pm2go-dev-guide.md` first.** Do not re-read the whole codebase: the dev guide is the map and each issue lists the files it touches.

**This file is static and owned by the coordinator. Sessions do not edit it.** It exists so that parallel sessions never produce merge conflicts after each other's merges. Where to write instead:

| What | Where |
|------|-------|
| Your status, branch, PR, decisions, notes, handoff | your own file `docs/knowledge-base/pm2go-work/<NNN>-<slug>.md` (one per issue, listed in the board below) |
| New behaviour documentation | a **new** file `docs/knowledge-base/pm2go-<topic>.md` (for example `pm2go-sdk-protocol.md`) |
| Corrections to existing docs (`pm2go.md`, `pm2go-dev-guide.md`, `pm2go-deploy.md`) | edit the wrong text **in place**; never append to lists or tables, never add rows |
| Ticking `pm2go-status.md` | do not edit it; write the lines to tick under "Status-doc ticks" in your issue file, the coordinator ticks them at the end |
| Anything else you discover that is out of scope | open a new GitHub issue and mention it in your issue file |

Why: every PR used to append to the same journal and table rows in this file, so each merge made all other open PRs conflict. One file per issue means two PRs never touch the same lines of shared docs.

See the live board with `docs/knowledge-base/pm2go-work/board.sh` (reads the `Status:`, `Branch:` and `PR:` lines of every issue file).

## Baseline

PR #88 merged to `main` on 2026-12-02 and the integration branch is deleted: branch from `main` and open PRs against `main`. The board, order and waves below are the plan of the first phase, kept as history; for what is open now see [pm2go-next-wave.md](pm2go-next-wave.md).

- PR [#88](https://github.com/rpsoftech/GolangServers/pull/88) (`feat/pm2go-process-manager`) held the base: process manager, agent, hub, dashboard, alerts, Telegram, Docker/Caddy files, docs.
- Internal use only, single tenant. The hub and the first version are Linux only; Windows hosts came later (#225, #226). No billing, no tiers.
- Not verified on real infrastructure yet: see issue [#106](https://github.com/rpsoftech/GolangServers/issues/106).

## Issue board

Size: S small (hours), M medium (1 day), L large (several days). Lane: which area the work lives in (see **Order and parallelism**).

| Issue | Title | Size | Lane | Needs first | Hot files touched | Detail file |
|-------|-------|------|------|-------------|-------------------|-------------|
| [#89](https://github.com/rpsoftech/GolangServers/issues/89) | Hub schema versioning and migrations | S | hub | none | `hub/store.go`, new `hub/migrations.go` | [`089-hub-schema-versioning-and-migrations.md`](pm2go-work/089-hub-schema-versioning-and-migrations.md) |
| [#90](https://github.com/rpsoftech/GolangServers/issues/90) | Hub UI: split `app.js` into modules | S-M | hub UI | none | `hub/ui/*` | [`090-hub-ui-split-app-js-into-modules.md`](pm2go-work/090-hub-ui-split-app-js-into-modules.md) |
| [#91](https://github.com/rpsoftech/GolangServers/issues/91) | GitHub Actions: tests, binaries, Docker image | S-M | tooling | none | `.github/`, `deploy/Dockerfile` | [`091-github-actions-tests-binaries-docker-ima.md`](pm2go-work/091-github-actions-tests-binaries-docker-ima.md) |
| [#92](https://github.com/rpsoftech/GolangServers/issues/92) | YAML ecosystem files, `ignore_watch` globs | S | cli/common | none | `common/ecosystem.go`, `daemon/watch.go` | [`092-yaml-ecosystem-files-ignore-watch-globs.md`](pm2go-work/092-yaml-ecosystem-files-ignore-watch-globs.md) |
| [#93](https://github.com/rpsoftech/GolangServers/issues/93) | CLI unit tests and testable command layer | S-M | cli | none | `cli/commands.go`, `cli/client.go` | [`093-cli-unit-tests-and-testable-command-laye.md`](pm2go-work/093-cli-unit-tests-and-testable-command-laye.md) |
| [#94](https://github.com/rpsoftech/GolangServers/issues/94) | `monit` terminal dashboard | M | cli | #93 (soft) | new `cli/monit.go` | [`094-monit-terminal-dashboard.md`](pm2go-work/094-monit-terminal-dashboard.md) |
| [#95](https://github.com/rpsoftech/GolangServers/issues/95) | Hub built-in TLS and secure defaults | S-M | hub | none | `hub/server.go`, `agent/agent.go` | [`095-hub-built-in-tls-and-secure-defaults.md`](pm2go-work/095-hub-built-in-tls-and-secure-defaults.md) |
| [#96](https://github.com/rpsoftech/GolangServers/issues/96) | Deployment tracking (git revision, deploy markers) | M | daemon+hub | #89, #90 | `common/types.go`, `hub/registry.go`, UI charts | [`096-deployment-tracking-git-revision-deploy.md`](pm2go-work/096-deployment-tracking-git-revision-deploy.md) |
| [#97](https://github.com/rpsoftech/GolangServers/issues/97) | `deploy` command (git + ssh) | M-L | cli | none (YAML #92 soft) | new `cli/deploy.go`, `common/deploy.go` | [`097-deploy-command-git-ssh.md`](pm2go-work/097-deploy-command-git-ssh.md) |
| [#98](https://github.com/rpsoftech/GolangServers/issues/98) | Shared listening socket and `wait_ready` | L | daemon | none | `daemon/proc.go`, `daemon/manager.go` | [`098-shared-listening-socket-and-wait-ready.md`](pm2go-work/098-shared-listening-socket-and-wait-ready.md) |
| [#99](https://github.com/rpsoftech/GolangServers/issues/99) | Restart daemon without stopping children | L | daemon | #98 (order) | `daemon/proc.go`, `daemon/logfile.go`, `cli/startup.go` | [`099-restart-daemon-without-stopping-children.md`](pm2go-work/099-restart-daemon-without-stopping-children.md) |
| [#100](https://github.com/rpsoftech/GolangServers/issues/100) | More alert channels, silences, quiet hours | L | hub | #89, #90 | `hub/alerts.go`, `hub/telegram.go`, `hub/api.go` | [`100-more-alert-channels-silences-quiet-hours.md`](pm2go-work/100-more-alert-channels-silences-quiet-hours.md) |
| [#101](https://github.com/rpsoftech/GolangServers/issues/101) | Persistent log storage and search | L | hub | #89, #90 | `hub/registry.go`, `hub/api.go`, UI | [`101-persistent-log-storage-and-search.md`](pm2go-work/101-persistent-log-storage-and-search.md) |
| [#102](https://github.com/rpsoftech/GolangServers/issues/102) | User accounts, roles, API tokens, audit log | L | hub | #89, #90 | `hub/auth.go`, `hub/api.go` (every route), UI | [`102-user-accounts-roles-api-tokens-audit-log.md`](pm2go-work/102-user-accounts-roles-api-tokens-audit-log.md) |
| [#103](https://github.com/rpsoftech/GolangServers/issues/103) | Go SDK: custom metrics, actions, error reports | L | sdk+hub | #89, #90 | `common/proto.go`, `agent/agent.go`, `hub/*`, new `sdk/` | [`103-go-sdk-custom-metrics-actions-error-repo.md`](pm2go-work/103-go-sdk-custom-metrics-actions-error-repo.md) |
| [#104](https://github.com/rpsoftech/GolangServers/issues/104) | Transaction tracing | L | sdk+hub | #103 | `sdk/trace`, hub, UI | [`104-transaction-tracing.md`](pm2go-work/104-transaction-tracing.md) |
| [#105](https://github.com/rpsoftech/GolangServers/issues/105) | Remote CPU and heap profiling | L | sdk+hub | #103 | `sdk/profile.go`, hub, UI | [`105-remote-cpu-and-heap-profiling.md`](pm2go-work/105-remote-cpu-and-heap-profiling.md) |
| [#106](https://github.com/rpsoftech/GolangServers/issues/106) | Verify on real infrastructure (Docker, Caddy, Linux, Telegram) | M | human | none | docs only | [`106-verify-on-real-infrastructure-docker-cad.md`](pm2go-work/106-verify-on-real-infrastructure-docker-cad.md) |
| [#122](https://github.com/rpsoftech/GolangServers/issues/122) | Over-the-air updates for all servers | L | daemon+hub+release | #104, #105 (merge order) | `common/proto.go`, `agent/agent.go`, `hub/api.go`, `hub/migrations.go`, `utility/deploy/components.go` | [`122-over-the-air-updates.md`](pm2go-work/122-over-the-air-updates.md) |
| [#128](https://github.com/rpsoftech/GolangServers/issues/128) | PM2 CLI parity commands (ecosystem, reset, sendSignal, env, report, serve, trigger) | M | cli+daemon | none | `cli/commands.go` (case lines), `daemon/server.go` | [`128-pm2-cli-parity-commands-ecosystem-reset.md`](pm2go-work/128-pm2-cli-parity-commands-ecosystem-reset.md) |
| [#129](https://github.com/rpsoftech/GolangServers/issues/129) | Process options (run as another user, env files, merged logs, log timestamps) | M-L | daemon | none | `daemon/proc.go`, `daemon/child.go`, `common/types.go` | [`129-process-options-run-as-another-user-env.md`](pm2go-work/129-process-options-run-as-another-user-env.md) |
| [#130](https://github.com/rpsoftech/GolangServers/issues/130) | Health checks and start order between apps | L | daemon+hub | #129 (merge order) | `daemon/proc.go`, `common/types.go`, `hub/alerts.go` | [`130-health-checks-and-start-order-between-ap.md`](pm2go-work/130-health-checks-and-start-order-between-ap.md) |
| [#131](https://github.com/rpsoftech/GolangServers/issues/131) | Cgroup v2 resource limits per app (Linux) | M | daemon | #129 (merge order) | `daemon/child.go`, `cli/startup.go` | [`131-cgroup-v2-resource-limits-per-app-linux.md`](pm2go-work/131-cgroup-v2-resource-limits-per-app-linux.md) |
| [#132](https://github.com/rpsoftech/GolangServers/issues/132) | Per-host agent keys (named, revocable) instead of one shared key | M-L | hub | none (migration 10) | `hub/auth.go`, `hub/api.go`, `hub/migrations.go` | [`132-per-host-agent-keys-named-revocable-inst.md`](pm2go-work/132-per-host-agent-keys-named-revocable-inst.md) |
| [#133](https://github.com/rpsoftech/GolangServers/issues/133) | Backup and restore of hub data | M | hub | none | `hub/server.go`, new `hub/backup.go` | [`133-backup-and-restore-of-hub-data.md`](pm2go-work/133-backup-and-restore-of-hub-data.md) |
| [#134](https://github.com/rpsoftech/GolangServers/issues/134) | Prometheus metrics for the hub and the daemon | M | hub+daemon | none | `hub/api.go`, `hub/server.go` | [`134-prometheus-metrics-for-the-hub-and-the-d.md`](pm2go-work/134-prometheus-metrics-for-the-hub-and-the-d.md) |
| [#135](https://github.com/rpsoftech/GolangServers/issues/135) | Single sign-on with OIDC (phase 2 of accounts) | L | hub | #132 (merge order, migration 11) | `hub/auth.go`, `hub/api.go`, login UI | [`135-single-sign-on-with-oidc-phase-2-of-acco.md`](pm2go-work/135-single-sign-on-with-oidc-phase-2-of-acco.md) |
| [#136](https://github.com/rpsoftech/GolangServers/issues/136) | Alert acknowledge, runbook links, flapping detection | M | hub | none (migration 12 optional) | `hub/alerts.go`, Alerts page | [`136-alert-acknowledge-runbook-links-flapping.md`](pm2go-work/136-alert-acknowledge-runbook-links-flapping.md) |
| [#137](https://github.com/rpsoftech/GolangServers/issues/137) | Server tags and groups, search, mobile layout, light theme, CSV export | L | hub UI | #136 (merge order, migration 13) | `hub/ui/*` (CSS and most pages) | [`137-server-tags-and-groups-search-mobile-lay.md`](pm2go-work/137-server-tags-and-groups-search-mobile-lay.md) |
| [#138](https://github.com/rpsoftech/GolangServers/issues/138) | User-level systemd units (pm2go startup --user) | S-M | cli | none | `cli/startup.go` | [`138-user-level-systemd-units-pm2go-startup-u.md`](pm2go-work/138-user-level-systemd-units-pm2go-startup-u.md) |
| [#139](https://github.com/rpsoftech/GolangServers/issues/139) | Missing test layers (fake /proc, end-to-end hub+agent+daemon, JS unit tests, Windows CI job) | M-L | tests+ci | none | `daemon/sampler_linux.go`, `.github/workflows/pm2go.yml` | [`139-missing-test-layers-fake-proc-end-to-end.md`](pm2go-work/139-missing-test-layers-fake-proc-end-to-end.md) |
| [#140](https://github.com/rpsoftech/GolangServers/issues/140) | Node.js and Python SDKs for custom metrics, actions and error reports | L | sdk | none | new `sdk-node/`, `sdk-python/`, `.github/workflows/pm2go.yml` | [`140-node-js-and-python-sdks-for-custom-metri.md`](pm2go-work/140-node-js-and-python-sdks-for-custom-metri.md) |
| [#141](https://github.com/rpsoftech/GolangServers/issues/141) | Hardened compose, deploy script with lock and pre-upgrade backup, staging timer, host watchdog | L | ops | #133 (backup command, soft) | new `ops-kit/`, `.github/workflows/pm2go-image.yml`, `servers/pm2go/deploy/` | [`141-hardened-compose-deploy-script-with-lock.md`](pm2go-work/141-hardened-compose-deploy-script-with-lock.md) |
| [#142](https://github.com/rpsoftech/GolangServers/issues/142) | Structured JSON logs with request ids, fail-fast config, secrets off command lines, heartbeat (dead man switch), alert polish | L | hub | #132 (merge order) | `hub/server.go`, `hub/api.go`, `hub/config.go`, `cli/commands.go` (link) | [`142-structured-json-logs-with-request-ids-fa.md`](pm2go-work/142-structured-json-logs-with-request-ids-fa.md) |
| [#143](https://github.com/rpsoftech/GolangServers/issues/143) | OpenAPI spec as the source, generated Postman collection, CI route check | M-L | hub | other hub issues (route set) | new `hub/openapi.yaml`, `hub/api.go` (one route) | [`143-openapi-spec-as-the-source-generated-pos.md`](pm2go-work/143-openapi-spec-as-the-source-generated-pos.md) |
| [#144](https://github.com/rpsoftech/GolangServers/issues/144) | CI hygiene: change detector, aggregate check, govulncheck, actionlint, PR template, grouped Dependabot, lessons page | M-L | ci | none | `.github/workflows/*`, `.github/dependabot.yml` | [`144-ci-hygiene-change-detector-aggregate-che.md`](pm2go-work/144-ci-hygiene-change-detector-aggregate-che.md) |
| [#145](https://github.com/rpsoftech/GolangServers/issues/145) | Validate first, all-or-nothing start of ecosystem files (--dry-run) | M | cli+daemon | #129 (merge order) | `cli/commands.go`, `common/rpc.go`, `daemon/server.go` | [`145-validate-first-all-or-nothing-start-of-e.md`](pm2go-work/145-validate-first-all-or-nothing-start-of-e.md) |

Status values (in the `Status:` line of each issue file): `open`, `in progress`, `in review`, `done`, `blocked (reason)`.

## Order and parallelism

Goal: many sessions at once without stepping on each other. Pick work from different lanes, and never run two issues at once that touch the same hot file in big ways.

```
Wave 0 (do first, small):   #89 migrations   #90 UI split   #91 CI        (these three can run in parallel)
Wave 1 (parallel lanes):
  hub lane:      #102 accounts (alone in hub auth/api)  ->  then #100, #101, #96 in parallel  ->  #103 SDK  ->  #104, #105 in parallel
  daemon lane:   #98 shared socket  ->  #99 survive daemon restart
  cli lane:      #93 CLI tests  ->  #94 monit ;   #92 YAML ;   #97 deploy ;   #95 TLS
  human lane:    #106 real-infrastructure verification (can start as soon as someone has a Linux host)
```

Why this order:

- #89 and #90 remove the two biggest merge-conflict sources (no schema migrations, one giant `app.js`). Most hub issues need both.
- #102 changes the permission model of every route. Doing it before many new routes exist avoids retrofitting roles later. If it cannot go first, every new route must call a role check once #102 lands.
- #103 defines the SDK transport that #104 and #105 reuse. Keep `pm2go-sdk-protocol.md` current while building it.
- #98 and #99 both rewrite parts of `daemon/proc.go`. Run them one after the other, not together.
- #92 owns `common/ecosystem.go`; #97 adds `common/deploy.go` and only one field to `Ecosystem`.

Hot files and who may touch them heavily: `hub/ui/app.js` (#90 only, then modules), `hub/api.go` and `hub/auth.go` (#102), `hub/store.go` (#89), `daemon/proc.go` (#98, then #99), `common/proto.go` and `agent/agent.go` (#103, others additive only), `hub/alerts.go` (#100; #103, #104, #96 add one case each).

## Conventions for all sessions

- Branch names: `feat/<topic>` or `fix/<topic>`, plain words. No tool or AI names anywhere (commits, PRs, issues, comments, branch names). Commits are authored by the repository owner only, no co-author lines.
- Commit titles: `feat(pm2go): ...`, `fix(pm2go): ...`, `docs(pm2go): ...`, `test(pm2go): ...`.
- One PR per issue, titled `<type>(pm2go): <issue title>`, body links the issue (`Closes #N`; GitHub closes it on merge). Base branch: `main`.
- Definition of done is in each issue. Short form: tests pass with `-race`, `gofmt` clean, `go vet` clean, Linux cross-build passes, docs updated (new topics in new files, see the table at the top), your issue file updated, UI checked in a browser.
- Commands and the manual end-to-end recipe: `pm2go-dev-guide.md`.
- Tests that bind sockets use a short `PMGO_HOME` under `/tmp` (macOS unix socket path limit).
- Always clean up test processes (`pgrep -fl pm2go` must be empty when you finish).

## Decisions

Baseline decisions from the first implementation. New decisions go in the `## Decisions` section of your own issue file, not here.

- 2026-11-28, base: Linux-only production target; `daemon/sampler_other.go` (`ps`) exists only for development on macOS.
- 2026-11-28, base: hub uses standard library `net/http`, `gorilla/websocket`, pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0` builds) so the hub ships as one static binary and a small image.
- 2026-11-28, base: agents connect **outbound** to the hub; the hub never connects to hosts, so hosts need no inbound port.
- 2026-11-28, base: children's output is piped through the daemon (rotating writer plus agent hook). Consequence: children die with the daemon. Fixed by #99.
- 2026-11-28, base: dashboard is vanilla JS without a build step, strict CSP, DOM built with `h()` and `textContent` only. Keep it that way.
- 2026-11-28, base: alert model is rule per (type, level); several rules of one type give escalation; higher level covers lower for the same target; sustained thresholds via `duration_s`; reminders via `repeat_s`; resolve after 10 s of false.
- 2026-11-28, base: secrets (Telegram token) are write-only in the API (`token_set` flag). New secrets follow the same rule.
- 2026-11-28, base: no cluster-style port sharing yet; apps use `SO_REUSEPORT` themselves until #98.

## Wave 3 (issues #128 to #140)

Pending code items opened after the first review of the integration PR. Started first: #128 (CLI parity), #129 (process options), #132 (per-host agent keys), #139 (test layers). Next: #130 and #131 after #129; #133, #134, #136 any time; #135 after #132 (migration 11); #137 after #136 (migration 13); #138 and #140 any time. Migration versions: #132 = 10, #135 = 11, #136 = 12 (only if durable ack state is stored), #137 = 13.

## Engineering practices (issues #141 to #145)

Adopted from `engineering-practices.md`: ops-kit and hardened compose (#141), JSON logs, request ids, fail-fast config and heartbeat (#142), OpenAPI and Postman (#143), CI hygiene (#144), validate-first start (#145). Reusable code goes to `ops-kit/` and `utility/ops/`. The roadmap issue is #146. Migration versions: #132 = 10, #135 = 11, #136 = 12 (optional), #137 = 13, #133 backup runs = 14.
