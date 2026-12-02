# pm2go Go SDK: custom metrics, actions and error reports

Status: implemented (issue #103). Wire format and limits: `pm2go-sdk-protocol.md`. Code: `servers/pm2go/sdk` (app side), `daemon/sdkserver.go` (daemon side), `hub/custom.go` and `hub/api_custom.go` (hub), `hub/ui/page-custom.js` (dashboard). Example: `servers/pm2go/sdk/example`.

## Use

```go
import "github.com/rpsoftech/golang-servers/servers/pm2go/sdk"

sdk.Init(sdk.WithRuntimeMetrics()) // returns at once; does nothing outside pm2go
defer sdk.Close()

reqs := sdk.NewCounter("requests")          // reqs.Inc(), reqs.Add(n)
queue := sdk.NewGauge("queue_len")          // queue.Set(v), queue.Add(d)
sdk.Gauge("open_conns", func() float64 { return float64(pool.Open()) }) // read at every report
rate := sdk.NewMeter("jobs")                // rate.Mark(), rate.MarkN(n): events/sec over 1 min
lat := sdk.NewHistogram("latency_ms")       // lat.Observe(v), lat.ObserveDuration(d)

sdk.RegisterAction("clear-cache", "Drop the cache", func(ctx context.Context, args map[string]any) (any, error) {
	return map[string]int{"dropped": cache.Clear()}, nil
}, sdk.Arg{Name: "tenant", Type: "string"})

sdk.NotifyError(err)                          // shows under Issues with this call's stack
http.ListenAndServe(addr, sdk.RecoverMiddleware(mux)) // reports handler panics, answers 500
```

- Metrics can be created before or after `Init`. Creating the same name again returns the same metric. Names are limited to 128 bytes and 200 metrics per process; extra ones keep working locally but are not reported.
- A histogram is reported as `name.count`, `.mean`, `.p50`, `.p95`, `.p99` over its last 1024 observations (`count` is the total since start).
- `sdk.Flush()` sends the metrics now instead of at the next 5 s tick (useful before a slow action ends).
- **Outside pm2go** (`PMGO_SDK_SOCKET` unset) `Init` starts nothing, metrics are plain in-memory values, `NotifyError` and the middleware return at once. No goroutine, no connection, no error. Tested for goroutine leaks (`TestNoopOutsidePm2go`).
- **Daemon away or restarting**: the SDK retries with backoff (0.5 s, doubling, capped at 10 s) and sends everything again on reconnect. The app is never blocked: error reports go through a queue of 64 and are dropped when it is full.
- An action runs in its own goroutine with a 30 s context; a panic becomes an error result. Several actions may run at once.

## Decisions (issue #103)

- **Transport**: one unix socket `$PMGO_HOME/sdk.sock` owned by the daemon, separate from the CLI socket `rpc.sock`, so a bug in SDK message handling cannot reach the CLI methods. Mode 0666 where the peer pid is checked by the OS (so uid/gid apps can connect), 0600 elsewhere. `sdk` does not import `sdk/runtime` or any other pm2go package (stdlib only), so apps pull in nothing else; `sdk/runtime` (shared listener) stays a separate small helper.
- **Peer identity**: `SO_PEERCRED` on Linux and `LOCAL_PEERPID` on macOS give the peer pid; the daemon accepts it only when it is, or is in the process group of, a managed child (children are group leaders). Other platforms fall back to the pid in `hello`. Build tags: `daemon/sdkpeer_linux.go`, `sdkpeer_darwin.go`, `sdkpeer_other.go`, `sdkgroup_unix.go`, `sdkgroup_windows.go`. A foreign process gets a fatal `unknown_process` notice (retryable, so an adopted app that reconnects before adoption finished is not locked out); `forbidden` is only for a hello that names another app.
- **State lives on the connection**: custom metrics and actions are fields of the `sdkConn` of a process, not of the `Proc`, so they vanish with the connection. `Proc.info()` fills them in only while the process has a pid.
- **Handler registry** (`sdkServer.handle(type, burst, perSec, fn)`): every message type has its own per-connection token bucket. #104 (tracing) and #105 (profiling) add types here and document them in the protocol doc.
- **`metrics` replaces the whole set** (not a delta), so a removed metric disappears without a delete message.
- **Message shapes**: flat JSON objects with `type` (not an envelope with `data`). `action_register` carries `actions` (the issue text said `names`). Daemon to app problems are `notice` messages (not `error`, which is the app's own report).
- **Action routing**: hub command `call_action` with `target`, `name`, `args`, optional `instance`; `CommandResult.Result` carries the JSON result. Daemon timeout 30 s (`sdkServer.actionWait`), hub waits 35 s (`hub.actionWait`). New `Registry.Call` returns the full `CommandResult`; `Registry.Command` is now a thin wrapper around it.
- **Error reports** use their own agent message `app_error` (`common.MsgAppError`, `common.AppError`), not a fake log stream, so the stack and fingerprint survive. The hub groups them into the existing issues (`Registry.OnAppError`): fingerprint `k:<key>` when the app sets one, otherwise the shape of the message (same as log lines). `issues` got the columns `stack` and `source` (`log` or `app`) in migration 6; the Issues page shows a stack toggle. Reports raised while the agent is offline are dropped.
- **Storage**: table `custom_metrics(server, proc, inst, metric, kind, ts, value)`, written with the other metrics every 10 s from the snapshot, pruned with `retention_days`. History query: instances are combined per timestamp (sum for counter, meter and `*.count`, average otherwise), then bucketed like `/api/servers/{name}/metrics` (average, counters keep the maximum). `GET /api/servers/{name}/custom?proc=&range=` also returns the latest values from the live snapshot.
- **Alert rule** `custom_metric`: fields `metric`, `comparison` (`>` or `<`), `threshold`, `duration_s`, per process name (instances combined as above). A process that does not report the metric has no observation, so its alert resolves when the app stops or disconnects and a `<` rule never fires for an app that was never reporting.
- **Roles** (see `pm2go-accounts.md`): reading custom metrics is viewer, `POST /api/servers/{name}/action` is operator, defining the rule is admin (existing rule routes). Every call is audited as `action.call` (target `server/process`, detail the action name and the argument **names**, never the values, plus the error text on failure).

## Limits and known gaps

- One SDK connection per managed process; a second one (for example a worker process in the same group) replaces the first.
- A process that calls `setsid` leaves the process group and is refused on Linux and macOS.
- Where the OS cannot report the peer pid (Windows, BSD) the check trusts the pid in `hello`; the 0600 socket is the protection there. Only Linux and macOS are tested (race tests on macOS; the Linux path is covered by CI).
- Error reports during an agent outage are lost, and metric history has the 10 s resolution of the snapshot persistence.
- The Windows build compiles (`GOOS=windows go vet`) but the SDK server is not run there.
- Node and Python SDKs are not written; the protocol doc is the contract.

## Tests

- `sdk/sdk_test.go`: a fake daemon socket: hello, every metric type, runtime metrics, action call success, error, panic, unknown, bad arguments, error reports and the panic middleware, reconnect after a drop, fatal notice, oversized line, error storm bound, meter window with a fake clock, no-op and no goroutine leak without pm2go and with an unreachable daemon.
- `daemon/sdkserver_test.go`: a real child compiled from `daemon/testdata/sdkapp` (uses the SDK): metrics, actions, error report, action success, app error, timeout, unknown action, unknown process, app not connected, app dying during a call, restart reconnect, stale metrics gone after stop, instance picking, foreign process rejected (hello names a real app but the peer is outside its group), impersonation, limits (200 metrics, 100 actions, rate bucket), private socket mode, and a real daemon `kill -9` where the app reconnects to the new daemon.
- `hub/custom_test.go`: migration 6 on a version 2 database, prune, history aggregation, alert fire and resolve with the fake clock including Telegram, `<` rules and vanished metrics, rule validation, `call_action` through a fake agent (success, app error, unknown action, timeout, offline, disconnect mid-call, roles, audit without argument values), custom endpoint, app errors grouped into issues and persisted.
