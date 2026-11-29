# Copyright (c) rpsoftech. Part of github.com/rpsoftech/golang-servers (servers/pm2go). All rights reserved.
"""Client for the pm2go daemon (pure standard library).

Under pm2go (``PMGO_SDK_SOCKET`` set) :func:`init` connects in a background
thread; elsewhere everything is a cheap no-op. Nothing here raises into the
application or blocks it.
"""

from ._client import VERSION, close, connected, enabled, flush, init
from ._actions import action, register_action
from ._errors import notify_error
from ._metrics import counter, gauge, histogram, meter
from ._runtime import enable_runtime_metrics
from ._stats import configure_tracing
from .asgi import ASGIMiddleware
from .wsgi import WSGIMiddleware

__version__ = VERSION

__all__ = [
    "VERSION", "init", "close", "enabled", "connected", "flush",
    "gauge", "counter", "meter", "histogram",
    "register_action", "action", "notify_error", "enable_runtime_metrics",
    "configure_tracing", "WSGIMiddleware", "ASGIMiddleware",
]
