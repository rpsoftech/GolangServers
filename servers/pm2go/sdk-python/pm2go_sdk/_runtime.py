"""Runtime metrics."""

import gc
import threading

from . import _metrics

_enabled = False


def enable_runtime_metrics():
    """Report python.threads, python.max_rss (bytes), python.gc_collections (counter) and python.gc_objects_tracked."""
    global _enabled
    if _enabled:
        return
    _enabled = True

    class _Runtime:
        kind = "python.runtime"

        def collect(self, emit):
            emit("python.threads", float(threading.active_count()), "gauge")
            emit("python.gc_collections", float(sum(s.get("collections", 0) for s in gc.get_stats())), "counter")
            emit("python.gc_objects_tracked", float(sum(gc.get_count())), "gauge")
            rss = _max_rss()
            if rss is not None:
                emit("python.max_rss", rss, "gauge")

    _metrics.register_collector("python.runtime", _Runtime())


def _max_rss():
    try:
        import resource
        import sys
        v = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
        return float(v if sys.platform == "darwin" else v * 1024)
    except Exception:
        return None
