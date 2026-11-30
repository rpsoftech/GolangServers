"""Metric registry: gauge, counter, meter and histogram (thread safe)."""

import math
import threading
import time

MAX_NAME = 128
MAX_METRICS = 200
HIST_RESERVOIR = 1024
METER_WINDOW = 60

_lock = threading.Lock()
_registry = {}
_now = time.time  # replaced in tests


def _finite(v):
    try:
        return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)
    except Exception:
        return False


def _register(name, collector, kind=None):
    if not isinstance(name, str) or name == "" or len(name.encode("utf-8")) > MAX_NAME:
        return collector
    with _lock:
        old = _registry.get(name)
        if old is not None:
            if kind is not None and old.kind == kind:
                return old
            _registry[name] = collector
            return collector
        if len(_registry) >= MAX_METRICS:
            return collector  # detached: works, but is never reported
        _registry[name] = collector
        return collector


class Gauge:
    kind = "gauge"

    def __init__(self, name):
        self.name, self._v, self._lock = name, 0.0, threading.Lock()

    def set(self, v):
        if _finite(v):
            with self._lock:
                self._v = float(v)

    def add(self, d):
        if _finite(d):
            with self._lock:
                self._v += d

    def collect(self, emit):
        with self._lock:
            v = self._v
        emit(self.name, v, "gauge")


class _GaugeFn:
    kind = "gaugefn"

    def __init__(self, name, fn):
        self.name, self.fn = name, fn

    def collect(self, emit):
        try:
            v = self.fn()
        except Exception:
            return  # a failing callback must not stop the report
        if _finite(v):
            emit(self.name, v, "gauge")


class Counter:
    kind = "counter"

    def __init__(self, name):
        self.name, self._v, self._lock = name, 0.0, threading.Lock()

    def inc(self):
        with self._lock:
            self._v += 1

    def add(self, d):
        if _finite(d) and d > 0:
            with self._lock:
                self._v += d

    def collect(self, emit):
        with self._lock:
            v = self._v
        emit(self.name, v, "counter")


class Meter:
    kind = "meter"

    def __init__(self, name):
        self.name = name
        self._lock = threading.Lock()
        self._b = [0.0] * METER_WINDOW
        self._last = 0
        self._born = int(_now())

    def _advance(self, s):
        if self._last == 0 or s - self._last >= METER_WINDOW:
            self._b = [0.0] * METER_WINDOW
            self._last = s
            return
        while self._last < s:
            self._b[(self._last + 1) % METER_WINDOW] = 0.0
            self._last += 1

    def mark(self, n=1):
        if not _finite(n) or n <= 0:
            return
        s = int(_now())
        with self._lock:
            if s >= self._last:
                self._advance(s)
                self._b[s % METER_WINDOW] += n

    def rate(self):
        s = int(_now())
        with self._lock:
            if s > self._last:
                self._advance(s)
            total = sum(self._b)
        w = min(max(s - self._born + 1, 1), METER_WINDOW)
        return total / w

    def collect(self, emit):
        emit(self.name, self.rate(), "meter")


class Histogram:
    kind = "histogram"

    def __init__(self, name):
        self.name = name
        self._lock = threading.Lock()
        self._vals = []
        self._next = 0
        self._count = 0

    def observe(self, v):
        if not _finite(v):
            return
        with self._lock:
            if len(self._vals) < HIST_RESERVOIR:
                self._vals.append(v)
            else:
                self._vals[self._next] = v
                self._next = (self._next + 1) % HIST_RESERVOIR
            self._count += 1

    def collect(self, emit):
        with self._lock:
            vals = sorted(self._vals)
            count = self._count
        if not vals:
            return

        def pct(p):
            return vals[math.ceil(p * len(vals)) - 1]

        emit(self.name + ".count", count, "histogram")
        emit(self.name + ".mean", sum(vals) / len(vals), "histogram")
        emit(self.name + ".p50", pct(0.50), "histogram")
        emit(self.name + ".p95", pct(0.95), "histogram")
        emit(self.name + ".p99", pct(0.99), "histogram")


def gauge(name, fn=None):
    """gauge(name) returns a settable Gauge; gauge(name, fn) reports fn() at every send."""
    if callable(fn):
        _register(name, _GaugeFn(name, fn))
        return None
    return _register(name, Gauge(name), "gauge")


def counter(name):
    return _register(name, Counter(name), "counter")


def meter(name):
    return _register(name, Meter(name), "meter")


def histogram(name):
    return _register(name, Histogram(name), "histogram")


def register_collector(name, collector):
    _register(name, collector, collector.kind)


def collect_all():
    with _lock:
        cs = list(_registry.values())
    values, types = {}, {}

    def emit(name, v, typ):
        if name and len(name.encode("utf-8")) <= MAX_NAME + len(".count") and _finite(v):
            if name in values or len(values) < MAX_METRICS:
                values[name], types[name] = v, typ

    for c in cs:
        try:
            c.collect(emit)
        except Exception:
            pass  # never raise into the app
    return values, types
