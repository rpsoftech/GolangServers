# pm2go Node.js and Python SDKs

Status: implemented for issue #140 (protocol version 1, SDK version 0.1.0). Directories: `servers/pm2go/sdk-node` (`@rpsoftech/pm2go-sdk`) and `servers/pm2go/sdk-python` (`pm2go-sdk`, import name `pm2go_sdk`). Both speak the protocol in `pm2go-sdk-protocol.md` and mirror the Go SDK (`pm2go-sdk.md`). Usage is in each directory's README; this note records design decisions and how it is tested.

## Scope

| Feature | Go | Node | Python |
|---------|----|------|--------|
| gauge, counter, meter, histogram | yes | yes | yes |
| actions (`action_register`, `action_call`, `action_result`) | yes | yes | yes (sync and coroutine handlers, decorator) |
| error reports (`error`) with level and fingerprint | yes | yes | yes |
| runtime metrics | yes | event loop lag, heap, rss, GC | threads, max rss, GC |
| request statistics (`route_stats`) | yes | Express, connect, `http`, Fastify | WSGI, ASGI |
| traces (`trace`) | full spans | **root span only** | **root span only** |
| profiling (`profile_call`) | yes | no | no |

Tracing: the protocol is stable, so the SDKs send `route_stats` for every request (exact rates and percentiles, same histogram constants) and a `trace` with one root span for failed, slow (1 s) and sampled (10 %) requests. Child spans (database, outgoing HTTP) are not recorded: the waterfall shows one bar. Profiling is Go specific (`pprof`) and is not implemented; a `profile_call` is ignored (the daemon times it out).

## Design

- **No-op outside pm2go.** `PMGO_SDK_SOCKET` unset: `init()` returns, starts no thread or timer, metrics objects still work (and cost a few operations). Nothing is reported, nothing raises.
- **Never blocks, never throws.** Node: all work is on the event loop with non-blocking writes, timers are `unref`ed, every public entry point is wrapped. Python: one background thread owns the socket; application threads only append to bounded queues (`wake` through a socketpair). A write that makes no progress for 10 s (Python: `sendall` deadline, Node: stall check) drops the connection and reconnects.
- **Bounded.** Error queue 64 (new reports dropped when full), trace and stats message queue 512, route entries 3000 pending and 200 labels (the rest folded into `(other)`), at most 200 metric names, 32 running actions, message text cut at 8 KB and stack at 32 KB, no line over the `max_line` of `hello_ack` (default 1 MB; a larger action result is answered with `result is larger than 1 MB`).
- **Rate limits** are kept on the client so the daemon never sends `rate_limited`: metrics every 5 s (minimum interval 1 s, `flush()` at most once a second), errors 5 per second with burst 20 (the rest waits in the queue), `action_register` at most every 2 s (changes are coalesced).
- **Reconnect.** Backoff 0.5 s doubling to 10 s, reset after a connection that lived 30 s, one minute after a fatal `forbidden` or `unsupported_version`. Every connection starts with `hello`, `action_register`, `metrics`.
- **Version negotiation.** `hello.v` is 1. The SDKs read `limits.max_line` from `hello_ack`, ignore unknown message types and unknown notice codes, and treat a fatal `unsupported_version` like `forbidden` (retrying soon is pointless).
- **Actions.** Node handlers get `(args, { signal })` and may be async; Python handlers get `args` and may be `async def` (run with `asyncio.run` in the action's own thread). The SDK enforces the 30 s limit: it answers with `action "x" timed out after 30s` (Node also aborts the signal; a Python thread cannot be killed and is left to finish, daemon thread).
- **Hello.** `name`, `id`, `instance` are sent only when the environment variable is set (the daemon checks them against the peer process).
- **No dependencies.** Node uses `net`, `perf_hooks`, `crypto`; Python uses `socket`, `selectors`, `threading`, `json`. The CI job `no dependencies, no Go files` enforces it. The package licence is unset (`UNLICENSED` / `Proprietary`, private) because the repository has no licence file; each source file carries a copyright header.
- **Platforms.** Unix domain sockets: Linux and macOS (the daemon's own platforms for peer checks). Windows is not supported by the SDKs.

## Tests

- `servers/pm2go/sdk-node/test` (`npm test`, `node:test`) and `servers/pm2go/sdk-python/tests` (`unittest`) run against a fake daemon: hello, metrics values and types, actions (success, error, unknown, async, oversized result, timeout), error reports, rate and queue bounds under an error storm with a paused daemon, daemon absent then appearing, reconnect after the connection drops, long backoff after `forbidden`, the 200 name cap, route statistics and traces through the middleware, and a hot-path overhead check with a deliberately generous bound.
- `servers/pm2go/sdk/conformance` (Go, `!windows`) starts a real `daemon.Manager` with the SDK server, runs `sdk-node/examples/app.js` and `sdk-python/examples/app.py` as managed processes (skips a language when its interpreter is missing or older than Node 18 / Python 3.9) and checks: hello accepted (peer check), metrics and types, action list, action round trip, app error text, unknown action, error report with fingerprint and stack, route statistics through the example's HTTP server (`/users/N` becomes `/users/:id`), and reconnect after `CloseSDK` and `ServeSDK` on the same path. It never touches the network beyond loopback.
- CI: `.github/workflows/pm2go-sdks.yml` (path filtered, Node 18 and 22, Python 3.9 and 3.12, the conformance test with Node 18 and Python 3.9, a no-dependencies check). The main pm2go workflow runs the conformance test as part of `go test ./servers/pm2go/...` with the runner's own node and python3.

## Protocol observations

Nothing in the protocol needed a fix. Points the document leaves open, as implemented here:

- `hello` `name`, `id`, `instance`: absent when unknown (the Go SDK sends `""` and `0`).
- The shape of `stack` is free text; the SDKs send the native stack of the language.
- A meter's rate in its first minute divides by the age of the meter (as the Go SDK does), not by 60.
- Metric names count bytes (UTF-8), 128 at most.

## Publishing

Not automated. Manual steps are in the READMEs (npm and PyPI); nothing in CI publishes or tags.
