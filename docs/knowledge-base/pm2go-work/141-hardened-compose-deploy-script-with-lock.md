# #141: Hardened compose, deploy script with lock and pre-upgrade backup, staging timer, host watchdog

Status: done
Branch: feat/ops-kit
PR: https://github.com/rpsoftech/GolangServers/pull/152
Issue: https://github.com/rpsoftech/GolangServers/issues/141
Size: L | Lane: ops | Needs first: #133 (backup command, soft)
Hot files: new `ops-kit/`, `.github/workflows/pm2go-image.yml`, `servers/pm2go/deploy/`

> The session working on #141 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: hub compose image is `${PM2GO_IMAGE:-ghcr.io/rpsoftech/pm2go-hub:${PM2GO_IMAGE_TAG:-production}}`. Why: the update script rolls back by image id through `PM2GO_IMAGE`. Hand use of `PM2GO_IMAGE_TAG` is unchanged.
- 2026-11-30: the update script runs the hub backup as `docker compose $OPSKIT_BACKUP_COMMAND`. #133 should keep `pm2go hub backup` runnable as `docker compose exec -T hub pm2go hub backup`; then set `OPSKIT_BACKUP_COMMAND="exec -T hub pm2go hub backup"` in `.env` or make it the default in `servers/pm2go/deploy/update.sh`. Until then: volume snapshot fallback with the hub stopped.
- 2026-11-30: `.github/dependabot.yml` is owned by #144 (CI hygiene). It must get a `docker` entry for `/servers/pm2go/deploy` (Dockerfile and compose digests). I did not edit that file.
- 2026-11-30: `docs/knowledge-base/README.md` file list not edited (shared file); the coordinator should add `pm2go-ops-kit.md` to it.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: built `ops-kit/` (update.sh, watchdog.sh, systemd units and installer, fake-command tests: 150 checks pass with sh, dash and bash), hardened overlay, digest pins, `:sha-<commit>` tag, `ops-kit.yml` workflow, docs. No Docker or shellcheck on this machine: shellcheck, compose validation and the hardened smoke test are verified in CI only.
- 2026-11-30: PR 152 CI green on all jobs (pm2go, CI, ops-kit). The `hub image` job of `pm2go.yml` failed once with exit 141 (`docker logs | grep -q` under `pipefail` is a SIGPIPE race in its smoke test, not related to this change); a re-run passed. Suggest #144 replaces those pipes with `grep -q ... <<< "$(docker logs hub 2>&1)"`.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Hub image: hardened compose overlay, `:sha-<commit>` tag, digest-pinned base images, `:latest` check: done.
- Ops kit: update script with lock, backup, rollback; staging timer; host watchdog; fake-command tests: done.
- Open follow-ups: Dependabot docker entry (#144); switch `OPSKIT_BACKUP_COMMAND` to `pm2go hub backup` when #133 lands.
