# @rpsoftech/pm2go-sdk

Node.js client for the pm2go daemon: custom metrics, dashboard actions, error reports, runtime metrics and request statistics. CommonJS, type definitions included, Node 18 or newer, **no dependencies**. Outside pm2go (`PMGO_SDK_SOCKET` unset) every call is a cheap no-op, so the same code runs on a laptop.

The wire protocol is in `docs/knowledge-base/pm2go-sdk-protocol.md`; design notes in `docs/knowledge-base/pm2go-sdks.md`.

## Install from a checkout

The package is not published. Use it from the repository:

```bash
npm install /path/to/GolangServers/servers/pm2go/sdk-node
```

or copy the folder into your project and `require('./pm2go-sdk')`.

## Use

```js
const pm2go = require('@rpsoftech/pm2go-sdk');

const queue = pm2go.gauge('queue_len');          // goes up and down
const jobs = pm2go.counter('jobs_total');        // only goes up
const rate = pm2go.meter('jobs');                // events per second over the last minute
const latency = pm2go.histogram('latency_ms');   // reported as .count .mean .p50 .p95 .p99
pm2go.gauge('open_handles', () => process._getActiveHandles().length); // read at every send

pm2go.registerAction('clear-cache', 'Drop the in-memory cache', [{ name: 'scope', type: 'string' }],
  async (args, { signal }) => ({ dropped: await cache.clear(args.scope) }));

pm2go.init({ runtimeMetrics: true, captureUncaught: true });

try { await work(); } catch (err) { pm2go.notifyError(err, { fingerprint: 'work-failed' }); }
```

- `init(options)` returns at once and never throws. Options: `socket`, `name`, `metricsIntervalMs` (default 5000, minimum 1000), `runtimeMetrics`, `captureUncaught`. Metrics and actions may be created before or after `init`.
- Runtime metrics: `node.eventloop_lag_ms`, `node.eventloop_lag_p99_ms`, `node.heap_used`, `node.rss`, `node.gc_count`, `node.gc_pause_ms`.
- `captureUncaught` reports uncaught exceptions and unhandled rejections as `fatal` (Node still behaves as before).
- Actions get `(args, { signal })`; the signal aborts after 30 s, when the daemon gives up. Return any JSON value (below 1 MB); a thrown error becomes the operator-visible error text.
- `notifyError(err, { level: 'error'|'warning'|'fatal', fingerprint })`.

## HTTP statistics and traces

```js
const app = express();
app.use(pm2go.middleware());            // Express and connect: before the routes
// plain http:   http.createServer(pm2go.wrapHandler(handler))
// Fastify:      await app.register(pm2go.fastifyPlugin)
```

Every request goes into the route statistics (rate, errors, latency percentiles) of the Requests page. The route label is the Express route pattern (`/users/:id`), the Fastify route URL, or the path with id-like segments replaced by `:id`. Traces: only the root span is recorded (no database or outgoing HTTP child spans). Failed (5xx, thrown) and slow requests are always kept, others at `configureTracing({ sampleRate })` (default 0.1).

## Behaviour

Reconnects with exponential backoff (0.5 s to 10 s, one minute after `forbidden`), never blocks the event loop, keeps all timers `unref`ed so it never holds the process open, bounds its queues (64 error reports, 512 trace messages) and drops what does not fit, respects the daemon's line size and rate limits, and sends no more than 200 metric names.

## Test

```bash
npm test
```

Uses `node:test` and a fake daemon; no network. The conformance test (real daemon, Go) is `go test ./servers/pm2go/sdk/conformance`.

## Publishing (manual, not automated)

Not done by CI. When the owner decides to publish: remove `"private": true` and set a real licence in `package.json`, bump `version` (and `VERSION` in `lib/client.js`), run `npm test`, `npm pack --dry-run` to check the file list, then `npm publish --access public` from this directory with an npm token of the owning scope. Tag releases by hand if wanted.
