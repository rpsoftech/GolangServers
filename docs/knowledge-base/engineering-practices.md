# Engineering practices

A checklist of practices taken from another project of the same owner. It records which ones this repository uses, which are planned, and which belong to other kinds of projects but are kept here so they can be reused from the same code base. Treat it as a reference when starting or reviewing any project in this repository.

How to read the status column:

- **Done**: in place and tested.
- **Planned (#N)**: tracked in GitHub issue #N, not built yet.
- **Later**: wanted, waiting for a decision or for other work.
- **Reference**: does not apply to pm2go; kept so another project can adopt it.

Reusable code lives in two places in this repository, so another program can copy or import it without touching pm2go:

- `ops-kit/`: scripts, templates, systemd units, compose overlays and their tests (planned, #141).
- `utility/ops/`: small Go packages for request ids, JSON logging, heartbeats and config checks (planned, #142). None of the existing programs import them, so adding them releases nothing.

## Releases and deployment

| Practice | Status | Notes |
|----------|--------|-------|
| Build images in CI, publish to GHCR, servers pull a tested image | Done | `.github/workflows/pm2go-image.yml`; the same image that passed the smoke test is the one that runs |
| Tag every green main commit `:staging` and `:sha-<commit>`; production only from a version; never `:latest` | Partly done, planned (#141) | `:staging` and `:staging-<run>` exist; `:sha-<commit>` and a CI check against `:latest` are planned |
| Production by promotion, not by rebuild | Done | manual workflow run copies the staging manifest to `:production` and `:<version>` |
| One deploy script: pulls images, restarts only the app container, never touches the data volume, backs up before a version change | Planned (#141, uses #133) | `update.sh` with rollback to the previous digest when the new container is unhealthy |
| Staging updates itself from a systemd timer, quiet when nothing changed, lock file against overlap | Planned (#141) | |
| Separate compose files: dev, production, overlay that switches build to published images | Partly done | base file pulls the image, `docker-compose.build.yml` builds from source; a hardened overlay is planned (#141) |
| Rehearse deploys on a clean machine and run the checks against the published images | Planned (#141, #106) | #106 is the manual rehearsal on real infrastructure |

## Containers

| Practice | Status | Notes |
|----------|--------|-------|
| Read-only filesystem, `tmpfs` scratch, drop all capabilities, `no-new-privileges`, non-root | Planned (#141); non-root done | the image already runs as user `pm2go` |
| Publish only the web entry point, only on `127.0.0.1`, Caddy in front for TLS, database never published | Done | SQLite lives inside the volume, nothing else is published |
| Health checks in every image, compose waits for healthy | Partly done | `HEALTHCHECK` exists; `--wait` is part of #141 |
| Docker log rotation (5 x 10 MB) | Planned (#141) | |
| Pin image versions, digests for images that change behaviour | Planned (#141) | base images pinned by digest and refreshed by Dependabot |

## Configuration and secrets

| Practice | Status | Notes |
|----------|--------|-------|
| Secrets only in `.env`, ignored by git; `.env.example` lists every setting | Partly done | `*.env*` is ignored; the example file is kept complete as part of #141 and #142 |
| Required settings fail fast with a clear message; typos and half-set pairs are errors | Done (#142) | `pm2go hub --check-config`, see `pm2go-ops-logging.md` |
| No secrets in logs, errors, logged URLs or command lines | Done (#142) | the API never returns secrets; `pm2go link --key-file` and `--key-stdin`; `--key` warns |
| Rotate a token at once if it was exposed | Planned (#132) | per-host agent keys can be revoked and rotated |

## Monitoring and alerts

| Practice | Status | Notes |
|----------|--------|-------|
| Alerts first, dashboards second | Done | the alert engine and channels are the core of the hub |
| Dead man's switch: ping an outside monitor only while healthy; backup heartbeat only after a good backup | Done (#142, #133) | an external Uptime Kuma push monitor on another server; `heartbeat_url`, `heartbeat_backup_url` |
| Outside monitor on a different server or provider | Reference | document in the deploy guide; not code |
| Inside watchdog for disk, memory, unhealthy containers, local health | Planned (#141) | the pm2go agent already reports host disk and memory; the watchdog covers the container host itself |
| Alert levels with a minimum level per destination | Done | info, warning, critical; per-chat minimum level |
| No spam: report once, remind after N hours, report worse at once, one message when over, silent when fine | Done | rule state machine with `repeat_s`, escalation and resolve |
| Report bursts, not single errors | Done | `log_errors` and `restart_loop` count events in a window |
| Telegram and/or generic JSON webhook | Done | also Slack and SMTP |
| Test command for every alert path; test the real failure once | Done (#142) | dashboard "Send test" and `pm2go hub test-alert` share one code path |
| Server name in every message | Done, planned (#142) | `hub_name` prefix planned so staging and production can share a chat |

## Logging

| Practice | Status | Notes |
|----------|--------|-------|
| Structured JSON logs, one line per request, request id in a header and in error responses | Done (#142) | `utility/ops/requestid` and `utility/ops/jsonlog` |
| Never log request bodies or query strings; health probes at debug level | Done (#142) | sentinel tests |

## Backups

| Practice | Status | Notes |
|----------|--------|-------|
| Consistent backups of every data file | Done | `pm2go hub backup`, see [pm2go-backup.md](pm2go-backup.md) |
| Retention ladder (daily, weekly, monthly, yearly, plus recent hours) | Done | `ladderKeep` |
| Record every run in a table, show admins, warn when the last good backup is too old | Done | `backup_runs`, Settings page, `backup_stale` event and rule |
| Retry with backoff, catch up at start-up when stale | Done | 1, 2, 4, 8 minutes, five tries |
| Real restore test | Done (CI round trip), rehearsal planned (#106) | an automated round trip in the hub tests; a rehearsal on real infrastructure is part of #106 |
| Second bucket with its own token, encrypted dumps (age), incremental file copy, read-only token for the admin screen | Later | needs a decision on new dependencies (a `go.mod` change releases every component) |

## Database

| Practice | Status | Notes |
|----------|--------|-------|
| Migrations are the source of truth, never edit an applied one | Done | `hub/migrations.go`, set-based runner |
| Constraints in the database, not only in code | Partly done | unique keys and primary keys exist; new tables add constraints as they are added |
| Decimals for money and weights | Reference | pm2go stores no money |
| Background work safe for several app instances (`SKIP LOCKED`, advisory locks, claim rows) | Reference | one hub instance per data directory |
| Set-based bulk recalculation proven equal to per-row code | Reference | |
| Soft delete with a retention period and a purge job | Reference | pm2go prunes metrics, events and logs by retention instead |

## Security

| Practice | Status | Notes |
|----------|--------|-------|
| Argon2id, lockout after repeated failures, rate limiting per client address | Done | per-IP back-off on login; proxy-level limits are for the reverse proxy |
| Server-side sessions with idle timeout and absolute cap; logout ends the session | Partly done | sessions are server-side; confirm the idle timeout and absolute cap and add them if missing |
| Short-lived signed links for files, no public buckets | Reference | profile and backup downloads are behind login |
| Least-privilege roles and an append-only audit log | Done | viewer, operator, admin; `start` and `delete` need admin |
| SHA-256 of uploads to reject duplicates, stream large files | Reference | |

## APIs

| Practice | Status | Notes |
|----------|--------|-------|
| OpenAPI spec as the source, Postman collection generated, CI fails when spec and routes disagree or generated files are stale | Planned (#143) | |
| Bulk imports validate first (dry run), then apply all-or-nothing; errors list every problem | Planned (#145) | applies to ecosystem files, `resurrect` and `deploy` |

## CI

| Practice | Status | Notes |
|----------|--------|-------|
| Change detector so docs-only changes skip heavy jobs, tested itself | Done | `ops-kit/ci/changes.sh`, see [ci-hygiene.md](ci-hygiene.md) |
| Parallel jobs, layer cache, one aggregate check for branch protection | Done | `ci-ok` and `pm2go-ok`; the owner requires them in branch protection |
| Test shell scripts with fake commands on `PATH` | Planned (#141) | |
| `govulncheck`, `actionlint`, `shellcheck`, compose validation | Done | `govulncheck` runs through `go run ...@version`, so `go.mod` stays untouched |
| Own database per test package | Done | tests use temporary directories |
| Browser end-to-end tests, accessibility checks, no sideways scroll at phone width | Later | with the dashboard UX issue (#137); needs Node and browsers in CI, no `go.mod` change |

## Dependencies

| Practice | Status | Notes |
|----------|--------|-------|
| Grouped Dependabot updates | Done | monthly, because a `go.mod` change releases every component to STAGING |
| Combine conflicting dependency PRs, regenerate the lockfile with the tool, never by hand | Done | written down in `release-pipeline.md` |
| Read a red dependency PR's log before blaming the update | Reference | |

## Working practice

| Practice | Status | Notes |
|----------|--------|-------|
| Build in stages, stop for review after each | Done | feature PRs into the integration branch, one review PR to `main` |
| Project instruction file with decisions, open decisions and working rules; notes page about surprises | Done | `CLAUDE.md`, the knowledge base and [lessons.md](lessons.md) |
| Feature branches, PR template with checklist, review, squash merges, honest "not tested" section | Done | `.github/pull_request_template.md` |
| One roadmap issue with checkboxes, ticked only when fully done | Done (rule) | one roadmap issue holds the checkboxes (linked from `pm2go-status.md`); tick a box only when the work is merged, tested and documented, never for partly done work, and say in a comment what is left instead |
| Add tooling when it pays for itself, remove it when it does not | Reference | the Grafana, Prometheus and Loki experiment from the source project was removed; pm2go has a Prometheus endpoint only as an option (#134) |

## Using this in another project

1. Read the table of the area you care about and copy the planned item's issue text as the starting spec.
2. Copy `ops-kit/` (scripts and templates) and import or copy `utility/ops/` packages once they exist.
3. Keep the same release model: STAGING on every push to `main`, PRODUCTION by hand, images promoted instead of rebuilt (`release-pipeline.md`, `pm2go-deploy.md`).
4. Add the project's own entries to this table instead of keeping a second copy.
