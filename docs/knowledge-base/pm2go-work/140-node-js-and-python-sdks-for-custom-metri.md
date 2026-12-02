# #140: Node.js and Python SDKs for custom metrics, actions and error reports

Status: done
Branch: feat/node-python-sdks
PR: https://github.com/rpsoftech/GolangServers/pull/156
Issue: https://github.com/rpsoftech/GolangServers/issues/140
Size: L | Lane: sdk | Needs first: none
Hot files: new `sdk-node/`, `sdk-python/`, new `.github/workflows/pm2go-sdks.yml` (pm2go.yml is not edited)

> The session working on #140 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: Traces from the SDKs are root-span only, plus `route_stats` for every request; profiling is not implemented. Why: tracing protocol is stable, child spans need per-framework instrumentation that is out of scope; pprof is Go specific.
- 2026-11-30: CI is a new workflow `pm2go-sdks.yml`; `pm2go.yml` and `ci.yml` are untouched. Why: avoid hot-spot conflicts with parallel sessions. The conformance test also runs in `go test ./servers/pm2go/...` of `pm2go.yml` with the runner's node and python3.
- 2026-11-30: Package licence left unset (`UNLICENSED` / `Proprietary`, npm `private`). Why: the repository has no licence file; the owner decides before publishing.
- 2026-11-30: Behaviour doc is `pm2go-sdks.md` (name from the issue). `docs/knowledge-base/README.md` index not edited (existing doc, avoid conflicts); the coordinator may add a line.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-30: Verified locally: SDK unit tests (Node 24, Python 3.12), conformance test (node and python, race), `go test -race ./servers/pm2go/...`, gofmt, vet for linux, windows, darwin, CGO-free linux build. Not verified: Node 18, Python 3.9 (CI matrix), actionlint (CI).

## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Issue #140 acceptance lines (SDKs, conformance, docs, CI) are done once PR #156 merges.
