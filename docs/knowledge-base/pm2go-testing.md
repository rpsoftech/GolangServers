# pm2go testing layers

What each test layer covers, where it lives and how to run it. Rules for adding tests are in `pm2go-dev-guide.md`; this file is the map of the layers.

| Layer | Where | Run | Covers |
|-------|-------|-----|--------|
| Unit and package tests | `*_test.go` next to the code | `go test -race -count=1 ./servers/pm2go/...` | Every Go package: restart policy, alert engine (fake clock), CLI with a fake daemon, store and migrations, OTA, ... |
| Fake `/proc` fixtures | `daemon/sampler_proc_test.go`, `daemon/testdata/proc/` | `go test ./servers/pm2go/daemon -run 'Proc\|CPU\|System\|Kernel\|Malformed\|Missing\|ReadCPU'` | Parsing and maths of the Linux sampler, on every OS |
| End to end | `e2e/` | `go test -race -count=1 ./servers/pm2go/e2e` | Hub, agent and daemon together over real sockets |
| Dashboard JS | `hub/uitest/*.test.js` | `node --test servers/pm2go/hub/uitest/*.test.js` | Pure helpers of `hub/ui/*.js` |
| Windows | CI job `tests on windows` | `go test ./servers/pm2go/...` on `windows-2025` | The same Go tests, without `-race` |

## Fake `/proc` (sampler)

`daemon/sampler_proc.go` has no build tag. It holds all parsing and maths of the Linux sampler (`readProcStat`, `sampleProcs`, `sampleSystem`, `readCPUTimes`, `readNet`) in a `procSampler` with an injectable root directory, page size and clock. `sampler_linux.go` only creates one on `/proc` and adds the disk numbers (`Statfs`, the one OS call). Behaviour is unchanged.

Tests run on every OS (macOS and Windows included):

- **Static fixture** `testdata/proc/normal`: five processes in one group (plain name, name with spaces and parentheses, a zombie, a name that contains `) S 100 100` and looks like fields, a process with no `statm`), another group, truncated, empty and unterminated `stat` files, directories that are not pids, plus `stat`, `meminfo`, `loadavg`, `uptime`, `net/dev`. `testdata/proc/nomemavailable` models a kernel older than 3.14.
- **Tree builder** (`fakeProc`) in the test file writes a tree in a temp dir so a test can change counters between samples, with a fake clock (`stepClock`).
- Asserted: group sums, CPU percent (`ticks / 100 / seconds * 100`, above 100 for several cores), zero for the first sample, zero for no elapsed time, a clock that went backwards and counters that went backwards (no negative percent, the next interval is measured from the lower value), system CPU percent, network rates without `lo`, missing files and a missing root, malformed system files.
- Known behaviour pinned by `TestKernelWithoutMemAvailableReportsAllMemoryUsed`: without `MemAvailable` all memory counts as used. If a fallback (`MemFree + Buffers + Cached`) is added, change that test with it.

Mutation check (done once for #139; repeat it when the parser changes): in `sampler_proc.go`, (1) `strings.LastIndexByte(str, ')')` to `strings.IndexByte` fails `TestProcStatCommNamesStatesAndMissingFiles` and `TestSampleProcsSumsAProcessGroupAndIgnoresNonPidEntries`; (2) reading the group from `f[1]` instead of `f[2]` fails five tests; (3) dropping `stime` from the ticks fails `TestProcStatCommNamesStatesAndMissingFiles` and `TestCPUPercentFromTickDeltas`; (4) counting `lo` in `readNet` fails `TestReadCPUTimesAndNetOnTheFixture`.

## End to end

`e2e/` is a test-only package with one test, `TestHubAgentDaemonEndToEnd` (about 6 s):

1. A real hub (`hub.NewInstance`, behind a listener the test can close and reopen on the same address and data directory), a fake Telegram server (`hub.InstanceOptions.TelegramBase`), a daemon `Manager` with real children (this test binary started again with `E2E_CHILD=serve|crash`, see `TestMain`) and the real `agent.Agent`, connected over the real WebSocket with the shared agent key from the hub config.
2. Steps: the snapshot with the online process reaches the hub; child log lines reach the hub; a remote `restart` through the REST API gives a new pid and a manual `exit` event; a crash loop ends `errored`, the `proc_status` alert fires and the Telegram server receives the message; the hub is stopped, a process is restarted while the agent is offline, the hub starts again, the agent reconnects and the event raised during the outage is replayed.
3. No fixed sleeps: `eventually` polls a condition every 10 ms for up to 20 s (generous for slow runners, a fast machine does not wait). Ports and directories are random (`:0`, `t.TempDir`). `PMGO_HOME` is set per test, so do not use `t.Parallel`.
4. Gotcha: `http.Server.Close` does not close hijacked (WebSocket) connections, so the harness tracks connections itself and closes them when it stops the hub. Wait for `Agent.Connected()` to turn false before creating the "offline" event, otherwise the event goes into the dead socket and is lost.

Testability hooks in product code (all additive, new files): `hub/instance.go` (`NewInstance`, `Instance.Handler`, `Instance.Close`; mirrors the wiring of `hub.Run`, keep them in step) and `agent/connected.go` (`Agent.Connected`).

## Dashboard JS

The scripts in `hub/ui` stay classic scripts: no modules, no build, CSP unchanged. Each tested file ends with

```js
if (typeof module !== 'undefined' && module.exports) module.exports = { ... };
```

which does nothing in a browser (there is no `module`). Tests are in `hub/uitest/` (outside `ui/`, so they are neither embedded in the binary nor served; `TestUITestFilesAreNotEmbeddedOrServed` checks it). `uitest/env.js` stubs the few browser globals the scripts touch while loading and installs the helpers files call at run time; `node --test` runs each test file in its own process.

Chart scaling and path building were moved out of `lineChart` into the DOM-free `chartGeometry` in `charts.js` so they can be tested. To test a new helper: add it to the file's `module.exports` line and write the test in `hub/uitest/`. Node 22 is used in CI (`actions/setup-node`); no npm packages.

Go side (`hub/ui_test.go`, `hub/ui_scripts_test.go`): every script in `index.html` is served with a JavaScript content type, every embedded script is referenced, and `node --check` parses each embedded script (skipped when Node is not installed).

## Windows

Job `tests on windows` in `.github/workflows/pm2go.yml` runs `go test -count=1 ./servers/pm2go/...` on `windows-2025` (no `-race`: it needs cgo). It is blocking and part of `pm2go-ok` since 2026-11-30 (evidence in `ci-hygiene.md`). Tests that assume Unix (`sh`, signals, process groups, unix sockets, file modes) carry `//go:build !windows` or a `t.Skip` with the reason. Never skip without a reason string. See the issue file `pm2go-work/139-*.md` for the list of what failed first and why. Real Windows supervision tests live in `daemon/winsup_windows_test.go`: they re-run the test binary in a helper mode (`PMGO_WINHELPER`, handled by that file's `TestMain`) as the supervised application, so they need no `sh` or `sleep`. The Unix supervisor tests stay `!windows`; the Windows file repeats the policy checks (#226).

## Timing rules and the load check (#170)

- Wait for a condition with a generous deadline (`eventually`, `waitFor`, `sdkEventually`: 60 s), never sleep for a guessed time. Absence checks ("nothing happened") may sleep; they only get less sensitive on a slow machine.
- Never compare a value measured inside the system with a value the test measured around it with a tolerance: compare it with another measurement of the same thing, and use the test's own numbers only as a bound that cannot be crossed (a client sees at least the server time).
- Do not use `time.Now()` minutes in fixtures where the query is clipped to now; use a minute in the past or a fake clock.
- Never pick a port with `:0`, close it and let the code under test bind it later: anybody can take it in between ("address already in use", #220). Best: keep the socket open and hand it over (`sharedCfg` in `daemon` registers an open socket in the Manager). If the app has to bind the port itself, retry on a new port, but only when it reports address in use (`startTraceServer`).
- An event is recorded after the status change it reports, so do not read events right after waiting for a status, and do not take the order of events of two processes as their start order: wait for the events and compare the start times (`orderRecorder.await`).
- Load check before opening a PR for a timing fix: build the test binary (`go test -race -c`), start 8 `yes >/dev/null` burners and run 8 copies of the binary with `-test.run <regex> -test.count=7` in parallel (56 runs), then kill the burners. Run it before and after the fix.
- Audit result (#170): remaining `time.Sleep` calls in tests are polling loops with a 60 s deadline, absence checks, or waits for a distinct wall-clock second (`cli/deploy_test.go`, `hub/hub_test.go` lockout window). Known leftover: `hub/hub_test.go` sleeps 100 ms after opening a log WebSocket before sending a line (needs a subscribe hook in the product code to wait on).


## Soak, chaos and fuzz (#166)

Layers outside the normal run: soak and load test, chaos tests (build tag `soak`, `e2e/soak*_test.go`, `e2e/chaos_test.go`) and fuzz targets (`fuzz_test.go` in `cli`, `common`, `hub`). Soak and chaos run only from `.github/workflows/pm2go-soak.yml` (weekly, manual, or when those files change). The fuzz seeds run in every normal `go test`. Numbers, limits and how to run them: `pm2go-load.md`. Rules for these tests: generous deadlines, poll the hub API no faster than every 250 ms (rate limiter), no dependence on socket buffers or the clock, temp data directories only.
