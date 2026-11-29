"""WSGI middleware: request statistics and traces for any WSGI app."""

from . import _client, _stats


class WSGIMiddleware:
    """Wrap a WSGI app: ``app = WSGIMiddleware(app)``.

    The route label is ``environ["pm2go.route"]`` when the app sets it (for
    example "/users/<id>"), otherwise the path with id-like segments replaced
    by ``:id``.
    """

    def __init__(self, app):
        self.app = app

    def __call__(self, environ, start_response):
        if not _client.enabled():
            return self.app(environ, start_response)
        start = _stats.begin()
        box = {"status": 200, "error": None}

        def sr(status, headers, exc_info=None):
            try:
                box["status"] = int(str(status).split(" ", 1)[0])
            except ValueError:
                box["status"] = 500
            return start_response(status, headers, exc_info) if exc_info else start_response(status, headers)

        def done():
            route = environ.get("pm2go.route") or _stats.normalize_path(environ.get("PATH_INFO", "/"))
            _stats.record(start, environ.get("REQUEST_METHOD", ""), route, box["status"], box["error"])

        try:
            result = self.app(environ, sr)
        except BaseException as e:
            box["status"], box["error"] = 500, "%s: %s" % (type(e).__name__, e)
            done()
            raise
        return _Closing(result, done)


class _Closing:
    def __init__(self, result, done):
        self._result, self._done, self._called = result, done, False

    def __iter__(self):
        return iter(self._result)

    def close(self):
        try:
            if hasattr(self._result, "close"):
                self._result.close()
        finally:
            if not self._called:
                self._called = True
                self._done()
