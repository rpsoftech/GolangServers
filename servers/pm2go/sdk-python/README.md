# pm2go-sdk (Python)

Python client for the pm2go daemon: custom metrics, dashboard actions, error reports, runtime metrics and request statistics. Pure standard library, Python 3.9 or newer, **no dependencies**. Outside pm2go (`PMGO_SDK_SOCKET` unset) every call is a cheap no-op and no thread starts.

The wire protocol is in `docs/knowledge-base/pm2go-sdk-protocol.md`; design notes in `docs/knowledge-base/pm2go-sdks.md`.

## Install from a checkout

The package is not published. Use it from the repository:

```bash
pip install /path/to/GolangServers/servers/pm2go/sdk-python
```

or put the `pm2go_sdk` folder on `PYTHONPATH`.

## Use

```python
import pm2go_sdk as pm2go

queue = pm2go.gauge("queue_len")             # goes up and down
jobs = pm2go.counter("jobs_total")           # only goes up
rate = pm2go.meter("jobs")                   # events per second over the last minute
latency = pm2go.histogram("latency_ms")      # reported as .count .mean .p50 .p95 .p99
pm2go.gauge("open_files", lambda: count_open_files())   # read at every send

@pm2go.action("clear-cache", "Drop the in-memory cache", args=[{"name": "scope", "type": "string"}])
def clear_cache(args):                       # or: async def
    return {"dropped": cache.clear(args.get("scope"))}

pm2go.init(runtime_metrics=True, capture_uncaught=True)

try:
    work()
except Exception as exc:
    pm2go.notify_error(exc, fingerprint="work-failed")
```

- `init(...)` returns at once and never raises. Arguments: `socket_path`, `name`, `metrics_interval` (seconds, default 5, minimum 1), `runtime_metrics`, `capture_uncaught` (hooks `sys.excepthook` and `threading.excepthook` and keeps calling the previous hooks).
- Everything is thread based: the SDK owns one background thread for the socket, each action call runs in its own short-lived thread (at most 32 at a time, 30 s limit). Metrics, errors and counters are safe to use from any thread and from coroutines (they never block). Action handlers may be plain functions or coroutine functions (each call gets its own event loop).
- Runtime metrics: `python.threads`, `python.max_rss`, `python.gc_collections`, `python.gc_objects_tracked`.
- `notify_error(exc_or_text, level="error"|"warning"|"fatal", fingerprint="")`.

## WSGI and ASGI statistics

```python
app = pm2go.WSGIMiddleware(app)     # Flask, Django, ...: app.wsgi_app = pm2go.WSGIMiddleware(app.wsgi_app)
app = pm2go.ASGIMiddleware(app)     # Starlette, FastAPI, ...
```

Every request goes into the route statistics of the Requests page. The route label is `environ["pm2go.route"]` (WSGI, if your app sets it) or `scope["route"].path` (Starlette and FastAPI) or the path with id-like segments replaced by `:id`. Traces: only the root span is recorded. Failed (5xx, raised) and slow requests are always kept, others at `configure_tracing(sample_rate=...)` (default 0.1).

## Behaviour

Reconnects with exponential backoff (0.5 s to 10 s, one minute after `forbidden`), never blocks the caller (all socket I/O is in the SDK thread, with a 10 s write deadline against a stuck daemon), bounds its queues (64 error reports, 512 trace messages) and drops what does not fit, respects the daemon's line size and rate limits, and sends no more than 200 metric names. Under `fork` or `multiprocessing`, call `init()` in the process that should report (one connection per managed process).

## Test

```bash
python -I -m unittest discover -s tests -v
```

Uses `unittest` and a fake daemon; no network. The conformance test (real daemon, Go) is `go test ./servers/pm2go/sdk/conformance`.

## Publishing (manual, not automated)

Not done by CI. When the owner decides to publish: set a real licence in `pyproject.toml`, bump `version` (and `VERSION` in `pm2go_sdk/_client.py`), run the tests, then `python -m pip install build twine`, `python -m build`, `twine check dist/*` and `twine upload dist/*` with a PyPI token. Do this in a throwaway environment: the SDK itself needs nothing beyond the standard library.
