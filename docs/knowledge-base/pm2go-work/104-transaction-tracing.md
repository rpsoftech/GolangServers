# #104: Transaction tracing

Status: in progress
Branch: feat/transaction-tracing
PR: 
Issue: https://github.com/rpsoftech/GolangServers/issues/104
Size: L | Lane: sdk+hub | Needs first: #103
Hot files: `sdk/trace`, hub, UI

> The session working on #104 edits **only this file** for status, decisions and notes
> (see `README.md` in this folder). Append at the bottom of a section. Never edit another issue's file.

## Decisions

Anything another session must know: new interfaces, protocol or schema changes, renamed types, rules.
Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-29: New SDK transport function `sdk.Publish(line []byte) bool` (new file `sdk/publish.go`, one extra channel and select case in `sdk/sdk.go`). Why: `sdk/trace` must send over the existing single connection (a second connection would replace the first); #105 can use it the same way.
- 2026-11-29: Message types `trace` and `route_stats` documented in place in `pm2go-sdk-protocol.md`; handlers registered by one line `s.registerTrace()` in `registerBuiltins`, code in `daemon/sdktrace.go`; hook `Manager.SetTraceHooks`; agent messages `trace` and `route_stats` (`common/trace.go`). All additive, protocol version stays 1.
- 2026-11-29: Migration version 7 (`route_stats_1m`, `traces`). `Registry.Trace` (`*Tracing`) is created in `NewRegistry`; `go reg.Trace.Run(stop)` in `hub/server.go`; `Store.Prune` also prunes `route_stats_1m`; traces are pruned by `Tracing` (24 h, 20 000 rows).
- 2026-11-29: Latency histogram constants (gamma 1.05, sparse bucket index) are part of the wire format: `sdk/trace/stats.go` and `hub/tracing.go` must match.
- 2026-11-29: Alert rule types `route_latency` and `route_error_rate` (new `Rule.Route` field, `WindowS` window, `Count` minimum requests); observation per process names the worst route; reads in-memory minute rows of `Tracing`.
- 2026-11-29: The Requests section is `requestsSection(server, name)` from `ui/page-requests.js`, appended by `page-process.js`; trace page route `#/trace/<id>`. Routes: `GET /api/servers/{name}/routes`, `GET /api/traces`, `GET /api/traces/{id}` (viewer), registered in `hub/api_traces.go` through `a.tracingRoutes(mux, viewer)`.

## Log

Progress, what was verified, what was not, gotchas. Newest at the bottom.

- 2026-11-29: Implemented `sdk/trace` (middleware, spans, `OpenDB` driver wrapper, `Transport`, sampling, caps, route statistics), daemon handlers, hub storage, API, alerts, UI. Docs: `pm2go-tracing.md`, protocol doc corrected in place.
- Verified by tests: example app under a real daemon (3 routes plus nested user route) compared with a test client's own record (count, errors, error rate, p95, rps within 10 percent), waterfall nesting and ordering, 10k distinct ids give 5 labels, sampling keeps errors and slow requests, alert rules with the fake clock, role matrix rows for the three new routes, migration 7 on an older database.
- Overhead benchmark (`sdk/trace/bench_test.go`): about 4.6 percent at default sampling on a handler that does no work; see `pm2go-tracing.md`.


## Handoff

Fill this only if you stop before the work is done: stopped at, done, next, gotchas, commands run.

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- Tracing: transaction tracing (route statistics, slow and error requests, waterfall, route_latency and route_error_rate alert rules) is done when this PR merges.
