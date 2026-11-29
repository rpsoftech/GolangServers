# pm2go remote profiling

Status: implemented (issue #105). From the dashboard you capture a CPU, heap, goroutine, mutex or block profile of a running Go app that uses the pm2go SDK, store it on the hub, download it as `.pprof` and look at it as a flamegraph and a top table. Code: `sdk/profile.go` (app side), `daemon/sdkprofile.go` (chunk reassembly), `agent/profile.go` (upload), `hub/profiles.go`, `hub/profile_tree.go`, `hub/api_profiles.go` (storage, conversion, API), `hub/ui/page-profiling.js` (dashboard). The SDK transport is described in `pm2go-sdk-protocol.md`, roles in `pm2go-accounts.md`.

## Use

1. The app calls `sdk.Init()` (nothing else: the profile handlers are always on and do nothing until asked).
2. Process page, section **Profiling**: pick the kind, for CPU the seconds (1 to 60, default 30), optionally an instance, press **Capture** and confirm.
3. The page shows progress, then opens the result. Older captures are listed below with **View**, **Download** and (admin) **Delete**. A capture also has its own link: `#/profile/<id>`.
4. The flamegraph is zoomable (click a frame, **Reset zoom**), searchable (matches are highlighted), and a tooltip shows value and percent. Click a row of the top table to highlight that function. The download is a gzip pprof file: `go tool pprof -http=: file.pprof`.

| Kind | What it shows | Needs |
|------|---------------|-------|
| `cpu` | where CPU time goes during N seconds (`pprof.StartCPUProfile`) | an app that is doing work; an idle app gives an empty profile |
| `heap` | live memory by allocation site as of the last completed garbage collection; sample types `inuse_space` (default), `inuse_objects`, `alloc_space`, `alloc_objects` | nothing |
| `goroutine` | stacks of all goroutines now | nothing |
| `mutex` | lock contention | the app calls `runtime.SetMutexProfileFraction(5)` (or another n) at startup |
| `block` | time blocked on channels, locks, select | the app calls `runtime.SetBlockProfileRate(1000)` (nanoseconds; 1 records every event) at startup |

Mutex and block profiling is off by default in Go. When the profiler has recorded no event the SDK answers with an error that names the call to add, and the dashboard shows it. These settings add overhead to the whole app, which is why pm2go does not switch them on for you.

## Safety and privacy

- **Profiles can contain sensitive data**: function names, source paths, package paths and sometimes values that appear in stack frames. Heap and goroutine profiles reveal how the app is built. Anyone with the viewer role can view and download stored profiles, so treat the hub like the apps it watches. Keep retention short (see below) and delete profiles you no longer need (admin).
- Capturing costs CPU (CPU profiling samples at 100 Hz, the block and mutex settings slow lock-heavy code). The UI asks for confirmation. The hub refuses a second capture of the same process while one runs (`409`), and refuses to start when the host CPU in the latest snapshot is above 85 % unless the request carries `"force": true` (the UI asks again and then sends it).
- The SDK runs one capture at a time per process (a second `profile_call` gets a `profile_error`), and the daemon one per connection.
- A profile is capped at **64 MB** everywhere: SDK, daemon and hub. A larger one fails with a clear error.

## Roles and audit

| Action | Role | Audit |
|--------|------|-------|
| list, view, download (`GET /api/profiles...`) | viewer | `profile.download` for downloads |
| capture (`POST /api/servers/{name}/profile`) | operator | `profile.capture` (target `server/process`, detail kind, seconds, instance and capture id); `profile.failed` when the capture fails |
| delete (`DELETE /api/profiles/{id}`) | admin | `profile.delete` |
| upload (`PUT /agent/profiles`) | agent key, not a user | none (the capture was audited when it was started) |

## Flow

```
browser --POST /api/servers/{name}/profile--> hub (job in memory, returns 202 + id)
hub --command "profile" {target, kind=Name, seconds=Count, instance, job}--> agent (WebSocket)
agent --Manager.CaptureProfile--> daemon --profile_call--> app (SDK socket)
app --profile_chunk x N (256 KB each, base64)--> daemon (reassembles, 64 MB cap)
agent --PUT /agent/profiles?job=...  (agent key, body = pprof)--> hub (validates, stores, inserts row)
agent --command result (ok, id)--> hub (job done)        browser polls GET /api/profiles/jobs
```

- The big body goes over plain HTTP, not the WebSocket, so a 64 MB upload cannot hold up snapshots, logs or commands (no head-of-line blocking). The upload uses the agent key (`Authorization: Bearer`) and the CA from `link.json` for https hubs. The hub only accepts it for a capture it started: the job id, the machine name, the process and the kind must all match, and each job accepts one upload.
- The hub waits `seconds + 4 min` for the agent. The job ends `failed` with the error text when the agent reports one, when the app disconnects (`app disconnected during the capture: profile truncated ...`), or on timeout.
- `Command` has a new field `job`; the agent action is `profile`. Older agents answer `unknown action "profile"`, which shows up as a failed capture.

## SDK protocol additions (additive, still `v` 1)

An old daemon answers `unknown_type` and the capture fails with an error; an old app ignores `profile_call` (the daemon then waits for the timeout). Documented here because the protocol document is edited by several features at once.

Daemon to app:

```json
{"type":"profile_call","id":"p3","kind":"cpu","seconds":30}
```

`kind` is `cpu`, `heap`, `goroutine`, `mutex` or `block`; `seconds` (1 to 60) only matters for `cpu`. The app must answer every call, with chunks or with an error.

App to daemon:

```json
{"type":"profile_chunk","id":"p3","seq":0,"data":"<base64>","last":false}
{"type":"profile_chunk","id":"p3","seq":1,"data":"<base64>","last":true}
{"type":"profile_error","id":"p3","message":"no mutex events recorded: the app must call runtime.SetMutexProfileFraction(5) at startup (it is off by default)"}
```

- The payload is the **gzip-compressed pprof protobuf** (what `pprof.Profile.WriteTo(w, 0)` and `StopCPUProfile` produce), cut into chunks of at most **256 KB** raw (about 350 KB encoded, well below the 1 MB line limit). `seq` starts at 0. The chunk flagged `last` closes the transfer; an empty profile is one empty last chunk.
- Reassembly (`profileAssembler`): chunks may arrive in any order and more than once. An identical duplicate is ignored; a duplicate with other content, a chunk past the last one, two different last chunks, a chunk over 256 KB, a sequence number outside 0..`maxProfileChunks`, or a total over 64 MB end the capture with an error. If the connection closes or the wait ends before every chunk up to the last is present, the error says `profile truncated: N of M chunks received, missing chunk K`.
- Rate limits on the daemon: `profile_chunk` burst 600, 600/s (a full 64 MB capture is 256 chunks); `profile_error` burst 5, 1/s. Chunks of an unknown or finished capture are ignored.
- The daemon allows one capture per connection and waits `seconds + 3 min`.

A Node or Python SDK implements the same two messages with its own profiler (the payload is then a pprof file the app produces itself); the hub does not care where the profile comes from.

## Storage and retention

- Files: `<hub home>/profiles/<id>.pprof.gz`, mode 0600, stored exactly as uploaded (gzip; an uncompressed upload is gzipped). Metadata: table `profiles(id, ts, server, proc, instance, pid, kind, seconds, size, created_by)`, migration **8**.
- Retention: at most `profile_max_count` profiles (default 100) and none older than `profile_max_days` (default 14), set in the hub `config.json`. It runs after every upload and hourly, deleting the file first and then the row. Files without a row older than an hour (a crash between the two steps) are removed too. Deleting a profile removes both.
- Jobs (captures in flight and the last 50 finished) live in memory only; a hub restart forgets a running capture and its late upload is refused with 404.

## Parsing and the UI data

`GET /api/profiles/{id}?sample=` parses the file with `github.com/google/pprof/profile` (pure Go; `go.mod` gained this one direct requirement) and returns:

- `meta`, `sample` (the sample type shown), `unit` (`nanoseconds`, `bytes`, `count`), `samples` (all sample types), `total`;
- `flame`: a tree of `{n: function name, v: value, c: children}`, children sorted by value. Frames below 1/5000 of the total are dropped from the tree (their value stays in the parent, which is how self time looks) and stacks are cut at depth 200, so the answer stays small;
- `top`: up to 100 rows `{name, file, line, flat, cum}` sorted by flat. `cum` counts a function once per sample, even with recursion, like `go tool pprof`.

Default sample type per kind: cpu `cpu` (nanoseconds), heap `inuse_space`, goroutine `goroutine`, mutex and block `delay` (nanoseconds). The UI offers the others in a select.

## Decisions

- **Job model instead of one long command**: a CPU capture takes up to 60 s plus the transfer, longer than the hub's command wait for other actions, so `POST` returns `202` with a job and the page polls `GET /api/profiles/jobs`. The profile id is the job id.
- **Upload before the command result**, so when the hub sees the result the profile is already stored. If only the result is lost (timeout) but the profile arrived, the job is marked done.
- **One capture per process on the hub** (`server` + process name, any instance), because the agent is the bottleneck and users should not stack CPU load.
- **No second gzip, no re-encoding**: the stored file is the SDK's output, so the download is byte-identical to what `go tool pprof` would fetch from `/debug/pprof`.
- **SDK handler lives in the SDK, always on**: no registration, no new dependency (`runtime/pprof`).
- **Protocol messages documented here, not in `pm2go-sdk-protocol.md`**: tracing (#104) and profiling are developed in parallel and both extend that file; the coordinator can merge the section into it later.

## Tests

- `sdk/profile_test.go`: every kind returns a valid pprof through a fake daemon, bad kind and seconds, size cap, the mutex and block hints, one at a time, cancellation, chunking at 256 KB.
- `daemon/sdkprofile_test.go`: the assembler (in order, out of order, duplicates, conflicting duplicates, truncated, past the last chunk, size cap), the chunk handler, and a real app (`testdata/profapp`, hot function `main.burn`) for every kind, instance picking, errors, one at a time, and an app dying mid capture.
- `agent/profile_test.go`: the upload request (method, path, key, query, body) and refusals.
- `hub/profiles_test.go`: migration 8, conversion (flat and cum, recursion, depth cut, sample choice), **`go tool pprof -top` agrees with the converted top frame** on a CPU profile of the busy app, storage, retention by count and age with files, orphan sweep, upload auth (no key, wrong key, a user session are 401; unknown job, other machine, process or kind are 404), the whole flow through a fake agent that uploads over HTTP, refusals (offline, bad input, busy process, busy host with and without force), failures and timeout, role matrix of every new route, audit rows.
- Not automated: the dashboard (checked by hand against a real hub, daemon, agent and the busy test app: capture with progress, flamegraph zoom, search, tooltip, top table, download compared with `go tool pprof -top`).
- None of the tests depends on timing: waits poll for a condition, durations are only the capture lengths the test itself asks for, and socket buffer sizes are not assumed.

## Known gaps

- Go apps only. The profile kinds are fixed (no `allocs`, `threadcreate` or execution trace).
- Only the first connected instance is profiled unless an instance is chosen; there is no "all instances" capture.
- A capture of an app that does not call `sdk.Init` fails with `the app is not connected to pm2go`.
- The CPU gate looks at the host CPU of the latest snapshot (2 s old), not at the process.
