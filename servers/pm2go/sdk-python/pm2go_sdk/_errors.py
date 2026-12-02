"""Error reports (Issues in the dashboard)."""

import traceback

from . import _client

_LEVELS = ("error", "warning", "fatal")


def notify_error(err, level="error", fingerprint=""):
    """Report err (an exception or a string). Never raises, never blocks, no-op outside pm2go."""
    try:
        if err is None or not _client.enabled():
            return
        if isinstance(err, BaseException):
            name = type(err).__name__
            message = "%s: %s" % (name, err) if str(err) else name
            stack = "".join(traceback.format_exception(type(err), err, err.__traceback__))
        else:
            message = str(err)
            stack = "".join(traceback.format_stack()[:-1])
        _client.enqueue_error({
            "message": message, "stack": stack,
            "fingerprint": fingerprint if isinstance(fingerprint, str) else "",
            "level": level if level in _LEVELS else "error",
        })
    except Exception:
        pass
