# #232: configurable stop command per app

Status: PR open
Branch: feat/stop-command
PR: (see the pull request list for this branch)
Issue: https://github.com/rpsoftech/GolangServers/issues/232
Size: small | Lane: daemon, cli, common | Needs first: #226 (merged)
Hot files: common/types.go (one field line), daemon/proc.go and daemon/child.go (one line each), cli/commands.go (flag), hub/ui/page-process.js (one row)

Behaviour doc: [pm2go-stop-command.md](../pm2go-stop-command.md).

## Decisions

- 2026-12-15: the field is `stop_command` (string) on its own line in `AppConfig`, next to the monitor block, so the follow-up that adds a run-as-account field (#231) merges without a conflict. Why: `common/types.go` is a hot file.
- 2026-12-15: new logic lives in new files (`daemon/stopcmd.go`, `common/stopcmd.go`); `Stop` and `terminate` only call `requestStop`. Why: both stop paths (explicit stop and restart or reload) must behave the same.
- 2026-12-15: a successful command sends no signal; a failed one sends the signal at once; `kill_timeout` counts from the start of the stop and is the only timer. Why: simplest rule that matches "command first, then signal and kill after `kill_timeout`", and a failing command does not delay the stop.
- 2026-12-15: the hub dashboard has no app config form, so the dashboard change is a read-only row on the process page; the write path is the `start` command in the OpenAPI spec. Why: adding a form is a separate feature.
- 2026-12-15: Windows tests use the test binary as the stop command (`__stopcmd` argument handled in an `init` of the new test file), so `winsup_windows_test.go` stays untouched. Why: another session owns that file.

## Log

- Linux tests and Windows tests written; Windows tests run in the CI Windows job only (no Windows machine here).

## Handoff

- #231 (run as another account) can add its field beside `StopCommand`; the stop command is started with `applyCred` when `p.runAs` is set, which on Windows is not implemented yet. #231 should wire its Windows account into `runStopCommand` too.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
