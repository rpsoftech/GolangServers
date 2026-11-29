# pm2go transaction tracing

Status: implemented (issue #104). Wire format: `pm2go-sdk-protocol.md` (messages `trace` and `route_stats`). Code: `servers/pm2go/sdk/trace` (app side), `daemon/sdktrace.go` (daemon), `common/trace.go` (types), `hub/tracing.go` (storage, queries, alert observation), `hub/api_traces.go` (routes), `hub/ui/page-requests.js` (Requests section and trace page). Example: `servers/pm2go/sdk/trace/example`. Tests: `sdk/trace/trace_test.go`, `daemon/sdktrace_test.go` (real example app, real daemon), `hub/tracing_test.go`.

## Use

```go
sdk.Init()                      // tracing sends over the SDK connection
defer sdk.Close()
trace.Configure(trace.WithSampleRate(0.1), trace.WithSlowThreshold(time.Second)) // optional, these are the defaults

mux := http.NewServeMux()
mux.HandleFunc("GET /users/{id}", getUser)
http.ListenAndServe(":8080", trace.Middleware(mux))   // wrap the whole router

db, _ := trace.OpenDB("pgx", dsn)                      // database/sql; or sql.OpenDB(trace.WrapConnector(connector))
client := &http.Client{Transport: trace.Transport(nil)} // outbound HTTP
db.QueryRowContext(r.Context(), ...)                   // use the Context methods so the request context reaches the driver
req = req.WithContext(r.Context())

ctx, span := trace.StartSpan(r.Context(), "cache.lookup", trace.A("key", "user"))
defer span.End()                                       // span.SetError(err), span.SetAttr(k, v)
trace.SpanFromContext(r.Context()).SetError(err)       // marks the request itself as failed
trace.SetRoute(ctx, "/files/{name}")                   // for routers that do not set r.Pattern (chi, gorilla)
```

- **Outside pm2go** (`PMGO_SDK_SOCKET` unset or `sdk.Init` not called) the middleware calls the next handler directly, spans are nil (every method of a nil `*Span` is a no-op), no goroutine starts.
- The background sender starts on the first traced request: kept traces every 2 s, route statistics every 10 s. `trace.Flush()` sends now, `trace.Shutdown()` flushes and stops it (it restarts on the next request). Options: `WithSampleRate`, `WithSlowThreshold`, `WithMaxSpans`, `WithMaxRoutes`, `WithFlushInterval`, `WithStatsInterval`, `WithSQL`.
- A handler panic is recorded as an error and **raised again**, so the server's own recovery (or `sdk.RecoverMiddleware` outside) still runs.

## What is recorded

- **Root span** per request: method, route label, status, duration. 5xx and panics are errors; 4xx are not.
- **Route label** (bounded cardinality): the `http.ServeMux` pattern path (`/users/{id}`), else the label set with `SetRoute`, else the URL path with numeric, UUID and 16+ character hex segments replaced by `:id`. Unmatched `ServeMux` requests (404 without a pattern) use `(unmatched)`. Hard cap of 200 distinct (method, route) per process, the rest is counted as `(other)`; methods outside the standard set are `OTHER`. Tested with 10 000 distinct ids.
- **Child spans**: `trace.StartSpan`, `trace.OpenDB` (one span per statement, `BEGIN` and `COMMIT`/`ROLLBACK` too) and `trace.Transport` (one span per outbound request, ending when the response body is closed or read to the end). Nested by context. At most 100 spans per trace (default); the rest only increments `dropped_spans`.
- **Database privacy**: a database span has the statement **kind** (`db.operation=SELECT`) and never the arguments. `WithSQL(trace.SQLRedacted)` also records the statement with string and number literals replaced by `?`, cut at 300 bytes. The span covers the driver call, not the iteration over rows.
- **Sampling**: head based, default 10 percent of requests. Spans are recorded for every request (they are cheap), and the keep decision is made when the request ends: sampled, or status 500 and over, or a panic, or duration at or above the slow threshold (default 1 s) is kept. At most 50 kept traces per second are sent (burst 100); the rest are counted by `trace.Dropped()`. A storm of errors therefore cannot flood the link, and statistics are never affected by the cap.
- **Route statistics are unsampled**: per route and minute: count, errors, sum, max, first and last time, and a latency histogram (bucket `i` is `1.05^(i-1) < us <= 1.05^i`, so percentiles are within 2.4 percent). The hub adds up what several instances and several messages report.

## Hub

- Migration 7: `route_stats_1m(server, proc, route, method, ts, count, errors, sum_us, max_us, first_ts, last_ts, buckets)` (one row per route and minute, instances combined, buckets as sparse JSON) and `traces(id, trace_id, server, proc, inst, ts, duration_us, route, method, status, error, nspans, enc, spans)`.
- **Statistics** follow `retention_days` (`Store.Prune`). They are merged in memory per minute (the last 70 minutes stay in memory for alert rules) and written every 5 s; a hub restart inside a minute reloads the stored row before adding. Reports older than 30 days or more than 10 minutes in the future are ignored.
- **Traces**: queued (at most 5000, extra ones counted in `Tracing.Dropped()`), written in batches. Retention **24 h** and a cap of **20 000 rows**, oldest first (`Tracing.TraceRetention`, `Tracing.MaxTraces`, pruned every minute and after each batch). Span JSON larger than 4 KB is gzipped (`enc` column).
- **API** (all viewer, see `pm2go-accounts.md`):
  - `GET /api/servers/{name}/routes?proc=&range=15m|1h|6h|24h|7d` (or `from=&to=` in Unix ms; optional `route=&method=` narrows the series) returns `routes` (route, method, count, errors, error_rate, rps, mean, p50, p95, p99, max in ms) and `series` (per bucket: count, errors, rps, p50, p95, p99), plus `from`, `to`, `seconds`.
  - `GET /api/traces?server=&proc=&route=&method=&min_ms=&status=error|ok|<code>&range=&limit=&before=<id>` returns the list (newest first, no spans); `GET /api/traces/{id}` one trace with `spans`.
- **rps** is `count / seconds`, where `seconds` runs from the first request the process reported in the range (or `from`) until `to` (at most now), at least 1 s. So a process that started 5 minutes ago does not look 12 times slower in a 1 h view.
- Cost note: a route table over 7 days reads every minute row of the process (routes x 10 080 rows); fine for tens of routes, slow for hundreds.

## Dashboard

Process page, section **Requests** (`page-requests.js`): throughput (requests and errors per second) and latency (p50, p95, p99) charts, a route table sortable by any column (click a header; p95 and error rate included), a click on a route filters charts and list to it, and the list of kept requests (errors and slow by default, with a filter). A row opens `#/trace/<id>`: the SVG waterfall (bars by start and duration, nested by parent, coloured by kind, red for errors) and the attributes of the span you click.

## Alert rules

- `route_latency`: p95 (ms) of a route over `window_s` (default 300, at most 3600) above `threshold` for `duration_s`.
- `route_error_rate`: share of 5xx responses (percent, at most 100) of a route over `window_s` above `threshold` for `duration_s`.
- `route` limits the rule to one route label (empty or `*` = every route), `count` is the fewest requests the window must hold (default 10) so one slow request on a quiet route does not alert.
- One alert per (server, process): it names the worst route and its value. A process with too little traffic in the window has no observation, so its alert **resolves** when traffic stops. Rules read the in-memory minute rows; after a hub restart the window refills as new reports arrive. Rule editing is admin (existing rule routes).

## Decisions

- **Spans are recorded for every request, the keep decision is made at the end.** Head sampling alone would drop the spans of the slow or failing requests that matter most. Cost: about 0.5 us and 700 bytes per request plus about 150 bytes per span; an unsampled, successful, fast request touches shared state only to add to its route's statistics (a lock on one of four shards).
- **Statistics come from the SDK, not from the traces**, so p95 and rates stay exact with 10 percent sampling.
- **Histogram instead of exact values** (DDSketch-style buckets, gamma 1.05): small messages, mergeable across instances and minutes, error under 2.4 percent.
- **One minute rows keyed by process name**, not instance: instances of one app are one service. Per-instance traces still carry the instance number.
- **The span record pool** (`sync.Pool`) cuts allocation per request; every `*Span` carries the generation of the request it was issued for, so a goroutine that keeps a span or context after the request ended can never write into another request (`TestStaleHandleCannotTouchAReusedState`).
- **Transport**: the SDK has one new exported function, `sdk.Publish(line)`; the `trace` package uses it instead of opening a second connection (a second connection would replace the first).
- **No automatic trace-id propagation** to downstream services yet.

## Overhead

`go test -run XXX -bench Overhead -benchtime 3s -count 5 ./servers/pm2go/sdk/trace` compares the same handler (two child spans, 512 byte response) behind a loopback HTTP server, bare and wrapped, at the defaults (10 percent sampling, 1 s slow threshold), with every core busy (client and server on one machine): **about 4.6 percent** more time per request (11.8 us against 12.4 us on an Apple M1 with 8 cores), on a handler that does no work. The middleware alone costs about 1.1 us of CPU per request on one thread (`BenchmarkMiddlewareOnly -cpu 1`). A handler that does real work (a database query, a template) pays proportionally less. The benchmark is not a test, because timing assertions are flaky on shared CI machines.

## Limits and known gaps

- One SDK connection per process: tracing is one more consumer of it. Reports raised while the agent is offline are dropped on the daemon (the SDK keeps unsent route statistics only while the daemon connection is down).
- A database span ends when the driver call returns, not when the rows are read. Apps that use `*sql.DB` without the `Context` methods have no parent span.
- No distributed tracing across services, no span events or logs, no trace search by attribute, no top-level view over several processes.
- Statistics resolution is one minute. The route table of long ranges reads all rows of the range.
- Only Go apps have an SDK; other languages can follow the two messages in the protocol document.
