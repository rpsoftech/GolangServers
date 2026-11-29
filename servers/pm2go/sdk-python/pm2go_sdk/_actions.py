"""Actions the dashboard may call."""

import threading

from . import _metrics

MAX_ACTIONS = 100
MAX_DESC = 500
MAX_ARGS = 20
_ARG_TYPES = ("string", "number", "bool", "json")

_lock = threading.Lock()
_actions = {}
_on_change = lambda: None  # noqa: E731


def set_change_hook(fn):
    global _on_change
    _on_change = fn


def register_action(name, description="", args=None, handler=None):
    """Register handler(args: dict) under name; returns handler.

    handler may be a plain function or a coroutine function and returns any
    JSON value. args is a list of {"name": ..., "type": ...} that drives the
    form in the dashboard. Usable as a decorator through :func:`action`.
    """
    if not isinstance(name, str) or not name or len(name.encode("utf-8")) > _metrics.MAX_NAME or not callable(handler):
        return handler
    lst = []
    for a in (args or [])[:MAX_ARGS]:
        if isinstance(a, dict) and isinstance(a.get("name"), str) and a["name"]:
            lst.append({"name": a["name"], "type": a.get("type") if a.get("type") in _ARG_TYPES else "string"})
    with _lock:
        if name not in _actions and len(_actions) >= MAX_ACTIONS:
            return handler
        _actions[name] = {"name": name, "description": str(description or "")[:MAX_DESC], "args": lst, "handler": handler}
    _on_change()
    return handler


def action(name, description="", args=None):
    """Decorator form of :func:`register_action`."""

    def deco(fn):
        register_action(name, description, args, fn)
        return fn

    return deco


def action_list():
    with _lock:
        return [{"name": a["name"], "description": a["description"], "args": a["args"]} for a in _actions.values()]


def find_action(name):
    with _lock:
        return _actions.get(name)
