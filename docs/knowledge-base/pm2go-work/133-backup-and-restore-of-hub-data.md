# #133: Backup and restore of hub data

Status: in review
Branch: feat/hub-backup
PR: https://github.com/rpsoftech/GolangServers/pull/159
Issue: https://github.com/rpsoftech/GolangServers/issues/133
Size: M | Lane: hub | Needs first: none
Hot files: `hub/server.go`, new `hub/backup.go`

> The session working on #133 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: migration 14 `backup_runs`. Why: reserved for this issue.
- 2026-11-30: hub writes `<home>/hub.pid` (rewritten every 30 s, removed at clean stop); `hub restore` refuses on a fresh pid file or a listener on the home's configured address. Other hub work must keep `holdHome` in `Run` (server.go). Why: portable "a hub holds the data directory" check without a file lock.
- 2026-11-30: `--force` only allows replacing existing data, never overrides the running-hub check. Why: replacing under a live hub corrupts both.
- 2026-11-30: new alert rule types `backup_stale` and `backup_failed` (hub wide, target `hub`), hook at the top of `Engine.observe`. Why: same state machine and channels as every alert.
- 2026-11-30: heartbeat uses a small local `httpPing` (`backup_sched.go`). Why: `utility/ops/heartbeat` from #142 is not merged yet; switch to it when it is.
- 2026-11-30: `update.sh` accepts `OPSKIT_BACKUP_COMMAND=hub` and `OPSKIT_BACKUP_FALLBACK=snapshot`. Why: first upgrade from an image without `pm2go hub backup` still needs the snapshot.
- 2026-11-30: encryption (`--encrypt`) skipped. Why: needs a new dependency (`golang.org/x/crypto` is not a direct dependency); `go.mod` stays untouched. Documented in `pm2go-backup.md`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: implemented archive, restore, scheduler, API, UI section, command line, ops-kit wiring, docs, tests. `go test -race ./servers/pm2go/hub` and `ops-kit/tests/run.sh` pass locally.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- #133 acceptance criteria and the Backups rows of `engineering-practices.md` (already edited in place).
- `pm2go-status.md`: tick "hub backup and restore" when merged.
