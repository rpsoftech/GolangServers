# pm2go SDK protocol

Status: implemented for issue #103 (version 1); tracing messages added by #104 without a version bump. This is the contract between an application and the pm2go daemon on the same machine. The Go SDK (`servers/pm2go/sdk`) is the reference client; Node and Python SDKs should follow this document and need nothing else. The daemon side is `servers/pm2go/daemon/sdkserver.go`. Usage and design notes are in `pm2go-sdk.md`.

Tracing (#104, messages `trace` and `route_stats`, documented below) and profiling (#105) reuse this transport: they add message types to the registry described in "Extending the protocol" and must document them here.

## Transport

- A unix domain socket owned by the daemon: `$PMGO_HOME/sdk.sock` (default `~/.pm2go/sdk.sock`), mode `0666` where the OS reports the peer pid (Linux, macOS; the daemon matches that pid to a managed process, so apps started as another uid/gid can connect and strangers still get `unknown_process`), `0600` elsewhere. The daemon exports the path to every child as the environment variable `PMGO_SDK_SOCKET`. **If the variable is unset, the app does not run under pm2go: the SDK must do nothing at all** (no connection attempt, no goroutine or thread, no error).
- One connection per application process (not per library call). A second connection from the same managed process replaces the first. Apps that fork workers inside the same process group must let only one process use the SDK.
- Stream of UTF-8 JSON objects, one per line, terminated by `\n`, in both directions. A line must not exceed **1 048 576 bytes** (1 MB, including the newline). The daemon closes the connection after a longer line (with a fatal `notice`); a client must not send one and should drop a connection that receives one.
- Unknown fields are ignored; unknown message types are answered with a warning `notice` and ignored. This is how the protocol grows without a version bump.
- Every message has a string field `type`. All timestamps are Unix milliseconds. Numbers are JSON numbers (never `NaN` or `Infinity`: drop such values).

## Environment the daemon sets for the child

| Variable | Meaning |
|----------|---------|
| `PMGO_SDK_SOCKET` | path of the socket; absent when the daemon runs without an SDK server |
| `PMGO_NAME` | app name |
| `PMGO_ID` | numeric process id (stable across restarts of the app) |
| `PMGO_INSTANCE_ID` | instance number, 0-based |

## Connecting, identity and reconnecting

1. The client connects and sends `hello` first. The daemon waits 10 s for it.
2. The daemon decides which managed process this is. It does **not** trust the message: it asks the operating system for the peer's pid and accepts the connection only when that pid is a managed process or belongs to the **process group** of one (each child is its own group leader, so the app's helper processes and shell wrappers count). A process that called `setsid`, a process of another user, a process started by hand, or one that only knows the socket path is rejected.
   - Linux: `SO_PEERCRED`. macOS: `LOCAL_PEERPID`.
   - Fallback on other platforms (Windows, BSD): the daemon cannot read the peer pid, so it trusts the `pid` in `hello`. This only keeps honest mistakes out; the filesystem permission on the socket is the real protection there.
3. The `hello` fields `name`, `id` and `instance`, when present, must match the managed process; a mismatch is rejected with code `forbidden`.
4. On success the daemon replies `hello_ack`. A rejection is a `notice` with `"fatal": true` followed by closing the connection.
5. The client keeps the connection for the life of the process. When it breaks (the app is restarted by the daemon, **the daemon restarts**, the socket is missing), the client reconnects with exponential backoff (the Go SDK starts at 0.5 s and caps at 10 s, waits a minute after `forbidden`) and repeats `hello`, `action_register` and `metrics`. Nothing from the earlier connection survives on the daemon side: metrics and actions of a closed connection are dropped at once, so the dashboard never shows values of a dead process.

The daemon accepts apps that survived a daemon restart: children are adopted by the new daemon (see `pm2go-daemon-restart.md`), and the SDK reconnects to the new daemon's socket at the same path. A reconnect that arrives before the daemon has finished adopting is answered with `unknown_process`; the client simply retries.

## Messages from the app to the daemon

### `hello`

```json
{"type":"hello","v":1,"pid":4242,"name":"api","id":3,"instance":0,"sdk_version":"0.1.0","language":"go"}
```

`v` is the protocol version the client speaks (1). `pid` is the client's own pid. `name`, `id` and `instance` come from `PMGO_NAME`, `PMGO_ID`, `PMGO_INSTANCE_ID` and may be omitted. `sdk_version` and `language` are informational (`go`, `node`, `python`).

### `metrics`

```json
{"type":"metrics","ts":1764400000000,
 "values":{"queue_len":12,"jobs_total":8841,"jobs_per_sec":4.2,"latency_ms.p95":87.5},
 "types":{"queue_len":"gauge","jobs_total":"counter","jobs_per_sec":"meter","latency_ms.p95":"histogram"}}
```

- The message carries the **complete current set**: it replaces the previous one, so a metric the app stops sending disappears. Clients pre-aggregate and send **at most once every 5 seconds** (and at connect). The daemon rate-limits to 1 per second sustained, burst 10; the rest are dropped.
- `types` values: `gauge` (goes up and down), `counter` (only goes up, the dashboard draws the running total), `meter` (events per second over the last minute), `histogram` (one of the flattened summary values below). A missing or unknown type is stored as `gauge`.
- A histogram is flattened by the client into several metrics named `<name>.count`, `<name>.mean`, `<name>.p50`, `<name>.p95`, `<name>.p99`, all of type `histogram`. The dashboard draws the four value series of one histogram in one chart. `.count` is the number of observations since the app started and is summed over instances; percentiles are averaged over instances.
- Limits: at most **200 metric names per process**, each at most **160 bytes** (client names should stay at 128 or less so that the `.count` style suffixes fit). Beyond that the daemon keeps the first 200 names in alphabetical order, drops the rest and sends a `too_many_metrics` warning.
- Values of several instances of one app are combined by the hub: sum for `counter`, `meter` and `*.count`, average otherwise.

### `error`

```json
{"type":"error","message":"db timeout after 31 ms","stack":"main.handler\n\t/app/main.go:10\n","fingerprint":"db-timeout","level":"error"}
```

Reports an error that shows up under **Issues** in the dashboard, grouped with the errors found in log lines. `message` is required (cut at 8 KB). `stack` is free text (cut at 32 KB); the Go SDK uses `function\n\tfile:line` pairs. `fingerprint` is optional: reports with the same fingerprint form one issue, otherwise the hub groups by the shape of the message (numbers, ids, quoted values and timestamps are ignored). `level` is `error` (default), `warning` or `fatal`. The daemon adds the process identity and a timestamp. Rate limit: 5 per second sustained, burst 20.

### `action_register`

```json
{"type":"action_register","actions":[
  {"name":"clear-cache","description":"Drop the in-memory cache","args":[]},
  {"name":"set-load","description":"Change the load","args":[{"name":"jobs_per_sec","type":"number"}]}]}
```

Replaces the list of actions the dashboard may call. Send it after `hello`, and again whenever the list changes. `args` only drives the form in the dashboard; `type` is `string` (default), `number`, `bool` or `json`. Limits: 100 actions, name at most 128 bytes, description at most 500, 20 args. Rate limit: 1 per 2 seconds, burst 5. Action names must be unique; the last duplicate is dropped.

### `action_result`

```json
{"type":"action_result","id":"a7","ok":true,"result":{"dropped":3}}
{"type":"action_result","id":"a8","ok":false,"error":"cache is locked"}
```

The answer to an `action_call`, with the same `id`. `result` is any JSON value (the whole line must stay below 1 MB). On failure `ok` is false and `error` is a short text for the operator: it is shown in the dashboard and written to the audit log. A client must answer every call, including unknown actions (`unknown action "x"`) and panics. A call the client never answers ends with a timeout after 30 s on the daemon.

### `trace`

One finished request that the tracing SDK (`servers/pm2go/sdk/trace`, see `pm2go-tracing.md`) decided to keep: sampled, failed (status 500 or more, panic) or slow. Added in #104; additive, old daemons answer `unknown_type`.

```json
{"type":"trace","trace_id":"9f2c...32 hex chars","ts":1764400000123,"duration_us":84210,
 "method":"GET","route":"/users/{id}","status":200,"error":"","dropped_spans":0,
 "spans":[
  {"id":1,"parent":0,"name":"GET /users/{id}","kind":"server","start_us":0,"dur_us":84210,"attrs":{"http.status":"200"}},
  {"id":2,"parent":1,"name":"db SELECT","kind":"db","start_us":310,"dur_us":2400,"attrs":{"db.operation":"SELECT"}},
  {"id":3,"parent":1,"name":"HTTP GET api.example.com","kind":"http","start_us":3100,"dur_us":80000,"attrs":{"http.status":"503"},"error":"HTTP 503"}]}
```

- `ts` is the start of the request (Unix ms); every span time is in microseconds from that start. Span `id` starts at 1 (the root, `parent` 0); a span's parent has a smaller id. `kind` is `server`, `db`, `http` or `internal`. `error` is optional text.
- `route` is a bounded label, never the raw path: the `http.ServeMux` pattern path, a label the app set, or the path with id-like segments replaced by `:id`. `method` is one of the standard methods or `OTHER`.
- Database spans carry the statement kind (`db.operation`), never the arguments. Attribute values are cut at 256 bytes, 10 attributes per span, names at 64 bytes.
- At most **100 spans** per trace (the daemon cuts the rest and adds to `dropped_spans`), strings are cut at the sizes above, the whole line stays under 1 MB. The SDK sends at most 50 traces per second (burst 100) and batches them every 2 s; the daemon accepts 100 per second, burst 200. An invalid trace is answered with `bad_message`.

### `route_stats`

The route statistics of the app, computed for **every** request (not only the kept ones), so rates and percentiles stay exact when traces are sampled. Entries are **deltas**: the hub adds entries with the same route, method and `ts`. Added in #104.

```json
{"type":"route_stats","ts":1764400010000,"window_ms":60000,"routes":[
  {"route":"/users/{id}","method":"GET","ts":1764400000000,"count":412,"errors":3,"sum_us":9120000,"max_us":950000,
   "first":1764400002113,"last":1764400009987,"buckets":{"310":12,"311":40,"340":3}}]}
```

- `ts` of an entry is the start of the minute (Unix ms) the requests ended in; `first` and `last` are the start of the first and the end of the last request counted. `errors` counts responses with status 500 or more and panics (4xx are not errors).
- `buckets` is a sparse latency histogram. Bucket `i` holds requests with `1.05^(i-1) < duration_us <= 1.05^i` (bucket 0: 1 us or less; at most index 511). A percentile is read as the bucket's value `2 * 1.05^i / 2.05` microseconds, which is within 2.4 percent of the true value. **These constants are part of the protocol.**
- The SDK sends every 10 s and keeps unsent entries (at most 3000) while the daemon is away. Limits: 100 entries per message and at most 10 messages per send (the daemon accepts 200 per message, rate 2/s, burst 20). A route label count above 200 per process is folded into the route `(other)` by the SDK.

## Messages from the daemon to the app

### `hello_ack`

```json
{"type":"hello_ack","v":1,"limits":{"max_line":1048576,"max_metrics":200,"max_metric_name":160,"max_actions":100}}
```

### `action_call`

```json
{"type":"action_call","id":"a7","name":"set-load","args":{"jobs_per_sec":20}}
```

`args` is always a JSON object (`{}` when empty). The client runs the action, preferably in its own thread or goroutine with a deadline of at most 30 s, and replies with `action_result`. Several calls may be in flight at once.

### `notice`

```json
{"type":"notice","code":"rate_limited","message":"too many \"metrics\" messages, dropped","fatal":false}
```

Tells the client about a problem. With `"fatal": true` the daemon closes the connection right after. A non-fatal notice is informational (the Go SDK ignores it); the daemon sends at most one per code every 10 s per connection.

| Code | Fatal | Meaning |
|------|-------|---------|
| `bad_hello` | yes | the first message was not a valid `hello` |
| `unsupported_version` | yes | the client speaks a newer protocol than the daemon |
| `unknown_process` | yes | the peer is not (yet) a managed process; retry with backoff |
| `forbidden` | yes | `hello` names a different app, id or instance than the peer; the client should back off for a long time |
| `line_too_long` | yes | a line exceeded 1 MB |
| `bad_json` | no | a line was not JSON |
| `unknown_type` | no | no handler for that `type` |
| `bad_message` | no | the message was understood but invalid (text says why) |
| `rate_limited` | no | messages of that type are arriving too fast and were dropped |
| `too_many_metrics` | no | more than 200 metrics or a name that is too long |

## Limits at a glance

| Limit | Value |
|-------|-------|
| line length | 1 MB |
| metrics per process | 200, names up to 160 bytes |
| `metrics` messages | send at most every 5 s; daemon allows 1/s, burst 10 |
| `error` messages | 5/s, burst 20; message 8 KB, stack 32 KB |
| `trace` messages | 100/s, burst 200; 100 spans each |
| `route_stats` messages | 2/s, burst 20; 200 route entries each |
| actions | 100 per process; `action_register` 1 per 2 s, burst 5 |
| action call timeout | 30 s on the daemon (35 s on the hub) |
| hello wait | 10 s |
| write to the app | 10 s deadline |

## How it reaches the dashboard

```
app --sdk.sock--> daemon (Proc: custom metrics, actions) --snapshot every 2 s--> agent --WebSocket--> hub --> browser
app --error-----> daemon --MsgAppError--> agent --> hub --> Issues
app --trace, route_stats--> daemon --MsgTrace, MsgRouteStats--> agent --> hub (tables traces, route_stats_1m) --> Requests section
browser --POST /api/servers/{name}/action--> hub --command call_action--> agent --> daemon --action_call--> app
```

- `ProcessInfo.Custom`, `ProcessInfo.CustomTypes` and `ProcessInfo.Actions` ride the normal snapshot (`pm2go list --json` shows them too). They are empty while the process is stopped.
- Error reports travel as agent message `app_error` (`common.MsgAppError`, payload `common.AppError`). Reports raised while the agent is offline are dropped (the SDK can resend nothing: the daemon has already accepted them).
- An action call is the hub command `call_action` with `target` (process name or id), `name` (the app's action), `args` and optional `instance`. Without `instance` the daemon uses the first instance that registered the action. The command result carries `result` (the action's JSON) or `error`. Errors: `unknown action "x"`, `the app is not connected to pm2go ...`, `action "x" timed out after 30s`, `app disconnected`, or the text the app returned.

## Extending the protocol (tracing, profiling, ...)

The daemon dispatches on `type` through a registry (`sdkServer.handle(type, burst, perSec, fn)` in `daemon/sdkserver.go`). To add a feature:

1. Register a handler for the new type (`s.registerBuiltins` or from your own file's init path): it gets the connection (`*sdkConn`, which knows its `Proc`) and the raw line. Pick a rate limit; the registry enforces it per connection and sends `rate_limited` notices.
2. Return an error for an invalid message (it becomes a `bad_message` notice); never panic and never block.
3. Reply with `c.send(...)` or push work to the hub through a hook on the `Manager`, the way `SetAppErrorHook` and `SetTraceHooks` do. An add-on package of the SDK sends its own lines with `sdk.Publish(line)`, which never blocks and returns false while the app is not connected.
4. Document the message here, with its limits.

Older daemons answer an unknown type with `unknown_type`, so a new client works with an old daemon (the feature is just missing). Bump `v` only for a change that old clients cannot ignore.

## Writing a client in another language

Minimum viable client: read `PMGO_SDK_SOCKET`; if empty do nothing. Otherwise connect in a background thread, send `hello`, then `metrics` every 5 s, answer `action_call`s, and reconnect with backoff when the connection drops. Use a bounded queue for error reports and drop when it is full. Never let the SDK raise into the app, block the app's main thread, or retry in a tight loop. Test against a fake server that speaks the lines above (`servers/pm2go/sdk/sdk_test.go` has one in Go).
