# #170: Flaky TestTracingEndToEnd and timing audit of tests

Status: done
Branch: fix/flaky-tracing-test
PR: https://github.com/rpsoftech/GolangServers/pull/179
Issue: https://github.com/rpsoftech/GolangServers/issues/170
Size: S | Lane: tests | Needs first: none
Hot files: `hub/tracing_test.go`

## Decisions

Format: `- <date>: <decision>. Why: <reason>.`

- 2026-11-30: p95 in `TestTracingEndToEnd` is compared with the durations of the stored traces, the client numbers are only an upper bound, rps with the hub's own window. Why: the client adds scheduling delay under load; 26 of 56 runs failed before.
- 2026-11-30: no production code changed. The state-writer race found (writer still running at test end) is fixed in the test cleanup.
- 2026-11-30: `hub/tracing_test.go` lines 235, 261, 420 audited and left: they use the current minute only for retention or a data point, no rps window against `now`; 56 runs of the hub tracing/route/alert tests under load passed before the change.

## Log

- Before (8 parallel test processes x 7 runs next to 8 CPU burners, `TestTracingEndToEnd`, -race): 26 failures in 56 runs (p95 vs client, 10 of 12 slow traces).
- After: 0 failures in 56 runs of `TestTracingEndToEnd|TestNoFDLeak|TestStateFile|TestWatch`.
- Also fixed: fd-count settle rule, state temp-file check and writer cleanup, watch tests (rewrite file until restart), `TestFollowFile` sleeps, short deadlines (2 to 10 s) raised to 60 s.

## Handoff

## Status-doc ticks to apply (the coordinator ticks `pm2go-status.md` later)

- (none yet)
