"""ASGI middleware: request statistics and traces for any ASGI app."""

from . import _client, _stats


class ASGIMiddleware:
    """Wrap an ASGI app: ``app = ASGIMiddleware(app)``.

    The route label is the matched route template when the framework puts it
    in ``scope["route"]`` (Starlette, FastAPI), otherwise the path with
    id-like segments replaced by ``:id``.
    """

    def __init__(self, app):
        self.app = app

    async def __call__(self, scope, receive, send):
        if scope.get("type") != "http" or not _client.enabled():
            return await self.app(scope, receive, send)
        start = _stats.begin()
        box = {"status": 200, "error": None}

        async def send_wrapper(message):
            if message.get("type") == "http.response.start":
                box["status"] = int(message.get("status", 200))
            await send(message)

        try:
            await self.app(scope, receive, send_wrapper)
        except BaseException as e:
            box["status"], box["error"] = 500, "%s: %s" % (type(e).__name__, e)
            raise
        finally:
            route = getattr(scope.get("route"), "path", None) or _stats.normalize_path(scope.get("path", "/"))
            _stats.record(start, scope.get("method", ""), route, box["status"], box["error"])
