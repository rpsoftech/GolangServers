# pm2go: load, soak, chaos and fuzz tests

Issue #166. What the tests prove, how to run them, the numbers and the limits they pin. The layer map is in `pm2go-testing.md`.

## Where they run

Workflow `.github/workflows/pm2go-soak.yml`: weekly (Sunday 03:17 UTC), by hand (`workflow_dispatch`, with inputs for sizes) and on pull requests that change these tests or the workflow itself (path filter). Never on ordinary pull requests, so it is not part of `pm2go-ok` and does not slow the normal check. The fuzz seed corpora are the exception: they are plain `go test` cases and run in the normal `pm2go` workflow.

## Soak and load test

`servers/pm2go/e2e/soak_test.go` (build tag `soak`, helpers in `soak_helpers_test.go`). `TestSoak` starts one hub, `SOAK_AGENTS` agents (each a real daemon manager with its own `PMGO_HOME` and the real agent over a real WebSocket) and `SOAK_PROCS` chatty child processes per agent (this test binary again with `E2E_CHILD=chatty`: a numbered line every `SOAK_PERIOD_MS`, every 50th an `ERROR` line). After everything is online it runs for `SOAK_SECONDS`, then reports:

| Number | Source |
|--------|--------|
| lines produced | lines in the children's log files (ground truth) |
| hub written / dropped | `/api/logs/stats` (`written_lines`, `dropped_lines`: rate limit plus full queue, both counted) |
| data directory growth, log database size | file sizes under the hub data directory |
| CPU | `runtime/metrics` of the test process: hub, agents and daemon managers together, **not** the children; with `-race` it is several times the real value |
| max heap | `HeapAlloc` after a GC, sampled every second (same process) |

Run by hand (pick sizes; `SOAK_REPORT=file.json` writes the numbers, the workflow puts them in the job summary):

```
SOAK_AGENTS=10 SOAK_PROCS=20 SOAK_SECONDS=120 go test -tags soak -count=1 -v -run TestSoak ./servers/pm2go/e2e
```

Asserted: every agent is online with every process; the hub stored some lines; the hub never stored more lines than the children wrote; the heap stays under `SOAK_MAX_HEAP_MB` (default 1024). Dropped lines are reported, not failed: dropping under load is the documented behaviour (`pm2go-log-search.md`), losing count of it is not.

### Numbers (reference run)

4 agents x 8 processes, one line per 20 ms per process (about 1600 lines/s offered), 20 s, Windows laptop. Without `-race`: 35 012 lines produced, 32 617 stored (the rest were still in flight when the run ended, none dropped), log database 15.5 MB (about 0.45 KB per line), heap at most 12 MB, CPU about 1.2 cores for hub, 4 agents and 4 daemon managers together. With `-race` the same load stored 25 387 of 56 172 lines and the hub counted 29 026 dropped: the instrumented hub could not drain its queue at that rate, which is the bounded-queue behaviour working (drops counted, no growth of memory). Refresh this paragraph from the scheduled run job summary when the logging path changes.

Limits seen:

- Lines are dropped, and counted, by the per-process rate limit (500 lines/s) and by the bounded queue (20000 lines) when the hub cannot write fast enough; the files on the host keep everything. The report splits the two counters.
- The hub API has a rate limiter (429): tests that poll it must not poll faster than a few times per second (`eventuallyFor` polls every 250 ms).

## Chaos tests

`servers/pm2go/e2e/chaos_test.go` (tag `soak`), with a process logging all the time:

- `TestChaosHubKilledRepeatedly`: the hub is stopped without a goodbye (every connection dropped, databases closed) and started again on the same data directory, `CHAOS_ROUNDS` times (default 5). A process is restarted while the hub is down. After each round: the agent is connected again, the event raised during the outage is at the hub (replayed after the hello), the number of stored log rows never went down, and logging resumed.
- `TestChaosNetworkCutRepeatedly`: the agent talks to the hub through a TCP relay that drops every connection (cable pull) and refuses new ones (outage). Same assertions, plus a plain cut with no outage.
- Daemon `kill -9` with adoption of the children is covered by `daemon.TestDaemonKilledAndRestartedKeepsProcesses` (real daemon process, SIGKILL, same pids, counters, logs; `TestSIGTERMLeavesApplicationsRunning` for the polite case). The workflow repeats both five times with `-race`. Linux specifics (fd passing, `/proc`) belong to the Linux verification work, not here.

Bounds and limits the tests document:

- **Recovery time**: the agent reconnects with a backoff that starts at 1 s and doubles up to 30 s; it resets only after a session of more than a minute. Measured in the rounds above: 1, 2, 4, 8, 16 s, then 30 s. A hub that is up again is noticed within 30 s at most, within the 3 minute test deadline in all cases. This is by design (no reconnect storm); shorten the cap in `agent.run` if faster recovery matters more.
- **No loss of stored data**: rows the hub already wrote survive a kill. The hub writes log lines through an in-memory queue, so lines still queued at the instant of a kill are lost.
- **Events** raised while offline are kept by the agent (the newest 500) and replayed after the hello. **Live log lines** sent into a dead connection are not replayed (the log files on the host keep them).
- A connection that goes silent without closing (a black hole) is only noticed by the ping timeout; the tests cut connections, they do not simulate a black hole, because that would need a fixed multi-second wait.

## Fuzz tests

| Target | Package | Input | Properties |
|--------|---------|-------|------------|
| `FuzzParseInterspersed` | `cli` | argument list split at NUL | no panic or loop; everything after the first `--` comes back untouched |
| `FuzzLoadEcosystemJSON`, `FuzzLoadEcosystemYAML` | `common` | file bytes | `LoadEcosystemWarn` never panics (with and without an `env_<name>` block); success means at least one app and a working directory on each |
| `FuzzFingerprint` | `hub` | any text | 16 hex digits, deterministic, lines that differ only in a number group together |

The seeds are `f.Add` calls in `fuzz_test.go` next to each target, so every normal `go test` runs them (a few milliseconds). Inputs that once failed are committed as `testdata/fuzz/<Target>/<hash>` files, which `go test` replays too. The workflow runs each target for 60 s (10 s on a pull request that touches them) and uploads the failing input as an artifact. By hand: `go test ./servers/pm2go/hub -run '^$' -fuzz '^FuzzFingerprint$' -fuzztime 30s`.

Not fuzzed yet: protocol messages (`common/proto.go` decoding at the hub's WebSocket) and the log-search query parser; file a follow-up when needed.

## Findings

No product bug was found by the first runs (about 20 s of fuzzing per target, all chaos rounds). The reconnect backoff growing across quick successive outages is documented above, not changed.
