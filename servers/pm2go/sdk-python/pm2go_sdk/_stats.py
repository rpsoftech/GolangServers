"""Route statistics (route_stats) for every request and root-span traces for
the requests worth keeping (failed, slow or sampled). Only the root span is
recorded; child spans (database, outgoing HTTP) are not supported."""

import math
import os
import random
import re
import threading
import time

from . import _client

GAMMA = 1.05
MAX_IDX = 511
_LOG_GAMMA = math.log(GAMMA)
MAX_ROUTES = 200
MAX_PENDING = 3000
PER_MESSAGE = 100
MAX_MESSAGES = 10
MAX_TRACES_PER_SEC = 50

_cfg = {"sample_rate": 0.1, "slow_ms": 1000.0, "stats_every": 10.0, "flush_every": 2.0}
_lock = threading.Lock()
_routes = {}  # (method, route) -> current delta dict
_known = set()  # every label seen, bounded by MAX_ROUTES
_finished = []
_traces = []
_tokens = float(MAX_TRACES_PER_SEC * 2)
_token_at = time.monotonic()
_thread = None
_stop = threading.Event()

_UUID = re.compile(r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
_HEX = re.compile(r"^[0-9a-fA-F]+$")
_METHODS = {"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE"}


def configure_tracing(sample_rate=None, slow_ms=None, stats_every=None, flush_every=None):
    """Tune what is kept: failed and slow requests are always kept, others at sample_rate (default 0.1)."""
    if sample_rate is not None:
        _cfg["sample_rate"] = min(max(float(sample_rate), 0.0), 1.0)
    if slow_ms:
        _cfg["slow_ms"] = float(slow_ms)
    if stats_every and stats_every >= 0.05:
        _cfg["stats_every"] = float(stats_every)
    if flush_every and flush_every >= 0.05:
        _cfg["flush_every"] = float(flush_every)


def bucket_of(us):
    if us <= 1:
        return 0
    return min(int(math.ceil(math.log(us) / _LOG_GAMMA)), MAX_IDX)


def _id_like(s):
    if s == "":
        return False
    if s.isdigit() and s.isascii():
        return True
    if _UUID.match(s):
        return True
    return len(s) >= 16 and _HEX.match(s) is not None


def normalize_path(p):
    if not p:
        return "/"
    return "/".join(":id" if _id_like(s) else s for s in p[:256].split("/"))


def normalize_method(m):
    return m if m in _METHODS else "OTHER"


def _observe(method, route, now_ms, dur_us, is_err):
    key = (method, route)
    with _lock:
        if key not in _known:
            if len(_known) >= MAX_ROUTES:
                key = (method, "(other)")
                route = "(other)"
            _known.add(key)
        d = _routes.get(key)
        minute = now_ms // 60000 * 60000
        if d is not None and d["ts"] != minute:
            _finish(key)
            d = None
        start = now_ms - dur_us // 1000
        if d is None:
            d = _routes[key] = {"route": route, "method": method, "ts": minute, "count": 0, "errors": 0,
                                "sum_us": 0, "max_us": 0, "first": start, "last": now_ms, "buckets": {}}
        elif start < d["first"]:
            d["first"] = start
        d["count"] += 1
        d["sum_us"] += dur_us
        d["max_us"] = max(d["max_us"], dur_us)
        if is_err:
            d["errors"] += 1
        d["last"] = now_ms
        b = str(bucket_of(dur_us))
        d["buckets"][b] = d["buckets"].get(b, 0) + 1


def _finish(key):  # caller holds _lock
    d = _routes.pop(key, None)
    if d is not None:
        _finished.append(d)
        if len(_finished) > MAX_PENDING:
            del _finished[: len(_finished) - MAX_PENDING]


def _send_stats():
    with _lock:
        for key in list(_routes):
            _finish(key)
        batches = []
        while _finished and len(batches) < MAX_MESSAGES:
            batches.append(_finished[:PER_MESSAGE])
            del _finished[:PER_MESSAGE]
    for i, batch in enumerate(batches):
        if not _client.publish({"type": "route_stats", "ts": int(time.time() * 1000), "window_ms": 60000, "routes": batch}):
            with _lock:  # queue full: keep this and the rest for the next round
                rest = [e for b in batches[i:] for e in b]
                _finished[0:0] = rest
            break


def _send_traces():
    with _lock:
        batch = _traces[:]
        del _traces[:]
    for t in batch:
        _client.publish(t)


def _loop():
    last_stats = last_traces = time.monotonic()
    while not _stop.wait(0.05):
        now = time.monotonic()
        try:
            if now - last_traces >= _cfg["flush_every"]:
                last_traces = now
                _send_traces()
            if now - last_stats >= _cfg["stats_every"]:
                last_stats = now
                _send_stats()
        except Exception:
            pass


def _ensure_thread():
    global _thread
    if _thread is not None and _thread.is_alive():
        return
    _stop.clear()
    _thread = threading.Thread(target=_loop, name="pm2go-sdk-stats", daemon=True)
    _thread.start()
    _client.on_close(_reset)


def _reset():
    global _thread
    _stop.set()
    t, _thread = _thread, None
    if t is not None and t is not threading.current_thread():
        t.join(timeout=1.0)
    with _lock:
        _routes.clear()
        _known.clear()
        del _finished[:]
        del _traces[:]


def begin():
    return time.perf_counter(), int(time.time() * 1000)


def record(start, method, route, status, error=None):
    """The single entry point of all adapters. Never raises."""
    global _tokens, _token_at
    try:
        if not _client.enabled():
            return
        _ensure_thread()
        t0, start_ms = start
        dur_us = max(0, int((time.perf_counter() - t0) * 1e6))
        m = normalize_method(method)
        failed = status >= 500 or bool(error)
        _observe(m, route, int(time.time() * 1000), dur_us, failed)
        if not (failed or dur_us / 1000.0 >= _cfg["slow_ms"] or random.random() < _cfg["sample_rate"]):
            return
        now = time.monotonic()
        with _lock:
            _tokens = min(MAX_TRACES_PER_SEC * 2.0, _tokens + (now - _token_at) * MAX_TRACES_PER_SEC)
            _token_at = now
            if _tokens < 1 or len(_traces) >= 500:
                return
            _tokens -= 1
            root = {"id": 1, "parent": 0, "name": "%s %s" % (m, route), "kind": "server", "start_us": 0,
                    "dur_us": dur_us, "attrs": {"http.status": str(status)}}
            if error:
                root["error"] = str(error)[:500]
            _traces.append({"type": "trace", "trace_id": os.urandom(16).hex(), "ts": start_ms, "duration_us": dur_us,
                            "method": m, "route": route, "status": status, "error": str(error)[:500] if error else "",
                            "dropped_spans": 0, "spans": [root]})
    except Exception:
        pass
