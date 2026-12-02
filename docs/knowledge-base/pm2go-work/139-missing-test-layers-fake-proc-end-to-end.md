# #139: Missing test layers (fake /proc, end-to-end hub+agent+daemon, JS unit tests, Windows CI job)

Status: done
Branch: test/pm2go-test-layers
PR: https://github.com/rpsoftech/GolangServers/pull/147
Issue: https://github.com/rpsoftech/GolangServers/issues/139
Size: M-L | Lane: tests+ci | Needs first: none
Hot files: `daemon/sampler_linux.go`, `.github/workflows/pm2go.yml`

> The session working on #139 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: Proc parsing and maths live in `daemon/sampler_proc.go` (no build tag, `procSampler` with injectable root, page size and clock); `sampler_linux.go` is a thin wrapper plus `Statfs`. Why: the parser must be tested on every OS, behaviour unchanged.
- 2026-11-30: Kernels without `MemAvailable` still report all memory as used (pinned by a test). Why: the issue says behaviour unchanged; a fallback to `MemFree+Buffers+Cached` is a possible follow-up.
- 2026-11-30: Testability hooks in product code, all additive new files: `hub/instance.go` (`hub.NewInstance`, `Instance.Handler/Close`, `InstanceOptions{TelegramBase, EvaluateEvery}`; duplicates the wiring of `hub.Run`, keep in step; it calls `newAuth(cfg, store)`, so #132 must keep that call compiling or update it), `agent/connected.go` (`Agent.Connected`). `hub/ui/charts.js`: `lineChart` geometry moved into the DOM-free `chartGeometry`. One-line guarded `module.exports` appended to `core.js`, `charts.js`, `deployments.js`, `page-custom.js`, `page-logs.js`, `page-profiling.js`, `page-requests.js`.
- 2026-11-30: The e2e test connects its agent with the shared legacy agent key from the hub config (`hub.Config.AgentKey`), which #132 keeps working.
- 2026-11-30: JS tests are in `hub/uitest/` (outside the embedded `ui/`), run with `node --test servers/pm2go/hub/uitest/*.test.js` in the new CI job `dashboard JS unit tests`.
- 2026-11-30: Windows job `tests on windows` is `continue-on-error: true`. To make it blocking after a few green runs, delete that line in `.github/workflows/pm2go.yml`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: First Windows run (windows-latest, `go test -count=1 ./servers/pm2go/...`): everything passed except `e2e` `TestHubAgentDaemonEndToEnd`, whose body passed but `t.TempDir` cleanup failed: `crasher-error.log: The process cannot access the file because it is being used by another process` (the errored process keeps its log handle until deleted). Fixed in the test: `scratchDir` with best-effort removal and `Manager.Delete("all")` before it. No Unix-only skips were needed (existing daemon tests already carry `//go:build !windows`). Re-check the Windows run on the PR.
- 2026-11-30: Verified locally: `go test -race -count=20 ./servers/pm2go/e2e` pass; sampler mutation check (four mutations, listed in the PR and `pm2go-testing.md`) each fails tests; `node --test` fails when `fmtBytes` is broken. One full `go test -race ./servers/pm2go/...` run on a heavily loaded laptop failed once in `daemon` (`start "busy": fork/exec /bin/sh: no such file or directory`, a pre-existing test, unrelated); the same package passed alone and CI passed.

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Testing: fake `/proc` sampler tests, end-to-end test, dashboard JS unit tests and the Windows CI job (non-blocking for now) are in place; see `pm2go-testing.md`.
