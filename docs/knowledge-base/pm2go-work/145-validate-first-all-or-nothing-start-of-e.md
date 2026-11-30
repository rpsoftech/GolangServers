# #145: Validate first, all-or-nothing start of ecosystem files (--dry-run)

Status: done
Branch: feat/validate-first-start
PR: https://github.com/rpsoftech/GolangServers/pull/176
Issue: https://github.com/rpsoftech/GolangServers/issues/145
Size: M | Lane: cli+daemon | Needs first: #129 (merge order)
Hot files: `cli/commands.go`, `common/rpc.go`, `daemon/server.go`

> The session working on #145 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: validation lives in two slices, `Validators` (pure, CLI and daemon) and `HostValidators` (files and PATH, CLI only), with `RegisterValidator` and `RegisterHostValidator`. #129 and #130 checks that already exist (env_file, health_check, depends_on) are in the slices; later checks append from their own file. Why: the daemon PATH and cwd can differ from the user's shell, so it must not judge them.
- 2026-11-30: `depends_on` names missing from the file are warnings, errors only with `--strict`. Why: the dependency may already run in the daemon.
- 2026-11-30: new RPC `start_batch` and `Response.Warnings`; `resurrect` answers OK with `Warnings` for skipped dump entries instead of failing. Why: valid entries must still start and the CLI must show the bad one.
- 2026-11-30: batch spawn check does not wait for apps with `depends_on`. Why: they spawn only after their dependencies, so waiting would block for the dependency timeout.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: implemented `common/validate.go`, `cli/start_batch.go`, `daemon/batch.go`, tests, docs in `pm2go-cli.md` (section "start: validate first, all or nothing") and `pm2go.md`.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Acceptance list of #145: all five boxes (dry-run lists all problems, rollback test, resurrect with corrupt entry, pluggable validators, CI green).
