"""Connection to the pm2go daemon, run by one background thread.

All socket I/O happens in that thread, so a slow or absent daemon can only
delay the thread, never the application. Application threads only append to
bounded queues.
"""

import json
import os
import selectors
import socket
import threading
import time
from collections import deque

from . import _actions, _metrics

VERSION = "0.1.0"
PROTOCOL = 1
MAX_LINE = 1 << 20
MAX_ERR_QUEUE = 64
MAX_PUB_QUEUE = 512
MAX_RUNNING_ACTIONS = 32
WRITE_TIMEOUT = 10.0
ACTION_TIMEOUT = 30.0

_state = None
_state_lock = threading.Lock()
_close_hooks = []


def _env_int(k):
    try:
        return int(os.environ.get(k, ""))
    except ValueError:
        return None


class _Client:
    def __init__(self, opts):
        self.o = opts
        self.stop = threading.Event()
        self.connected = threading.Event()
        self.lock = threading.Lock()  # guards the queues
        self.errs = deque()
        self.pub = deque()
        self.out = deque()  # action results
        self.flush_req = False
        self.actions_req = False
        self.wake_r, self.wake_w = socket.socketpair()
        self.wake_r.setblocking(False)
        self.wake_w.setblocking(False)
        self.max_line = MAX_LINE
        self.running = 0
        self.tokens = 20.0
        self.token_at = time.monotonic()
        self.last_flush = 0.0
        self.last_actions = 0.0
        self.thread = threading.Thread(target=self._run, name="pm2go-sdk", daemon=True)

    # ---- called by the application: never block ----

    def wake(self):
        try:
            self.wake_w.send(b"x")
        except (BlockingIOError, OSError):
            pass

    def enqueue_error(self, r):
        r["message"] = r["message"][:8192]
        r["stack"] = r["stack"][:32768]
        with self.lock:
            if len(self.errs) >= MAX_ERR_QUEUE:
                return  # an error storm must not grow memory
            self.errs.append(r)
        self.wake()

    def publish(self, obj):
        with self.lock:
            if len(self.pub) >= MAX_PUB_QUEUE:
                return False
            self.pub.append(obj)
        self.wake()
        return True

    # ---- the SDK thread ----

    def _run(self):
        backoff = self.o["min_backoff"]
        while not self.stop.is_set():
            forbidden = False
            lived = 0.0
            sock = None
            try:
                sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                sock.settimeout(5.0)
                sock.connect(self.o["socket"])
                sock.settimeout(WRITE_TIMEOUT)
                started = time.monotonic()
                try:
                    forbidden = self._session(sock)
                finally:
                    lived = time.monotonic() - started
            except Exception:
                pass
            finally:
                self.connected.clear()
                if sock is not None:
                    try:
                        sock.close()
                    except OSError:
                        pass
            if lived > 30:
                backoff = self.o["min_backoff"]
            delay = self.o["forbid_delay"] if forbidden else backoff
            if self.stop.wait(delay):
                return
            backoff = min(backoff * 2, self.o["max_backoff"])

    def _send(self, sock, obj):
        data = (json.dumps(obj, separators=(",", ":"), allow_nan=False) + "\n").encode("utf-8")
        if len(data) > self.max_line:
            return False  # never send a line the daemon would answer with a fatal notice
        sock.sendall(data)  # bounded by WRITE_TIMEOUT: a stuck daemon ends the session
        return True

    def _hello(self):
        m = {"type": "hello", "v": PROTOCOL, "pid": os.getpid(), "sdk_version": VERSION, "language": "python"}
        name = self.o["name"] or os.environ.get("PMGO_NAME")
        if name:
            m["name"] = name
        for key, env in (("id", "PMGO_ID"), ("instance", "PMGO_INSTANCE_ID")):
            v = _env_int(env)
            if v is not None:
                m[key] = v
        return m

    def _send_metrics(self, sock):
        values, types = _metrics.collect_all()
        if values:
            self.last_flush = time.monotonic()
            self._send(sock, {"type": "metrics", "ts": int(time.time() * 1000), "values": values, "types": types})

    def _send_actions(self, sock):
        lst = _actions.action_list()
        if lst:
            self.last_actions = time.monotonic()
            self._send(sock, {"type": "action_register", "actions": lst})

    def _session(self, sock):
        """Runs one connection; returns True when the daemon said 'forbidden'."""
        sel = selectors.DefaultSelector()
        sel.register(sock, selectors.EVENT_READ, "sock")
        sel.register(self.wake_r, selectors.EVENT_READ, "wake")
        buf = b""
        try:
            self._send(sock, self._hello())
            self._send_actions(sock)
            self._send_metrics(sock)
            self.connected.set()
            next_metrics = time.monotonic() + self.o["interval"]
            while not self.stop.is_set():
                now = time.monotonic()
                timeout = max(0.0, next_metrics - now)
                with self.lock:
                    pending_errs = bool(self.errs)
                if pending_errs:
                    timeout = min(timeout, 0.25)
                if self.actions_req:
                    timeout = min(timeout, max(0.0, self.last_actions + 2.0 - now))
                for key, _ in sel.select(timeout):
                    if key.data == "wake":
                        try:
                            self.wake_r.recv(4096)
                        except (BlockingIOError, OSError):
                            pass
                        continue
                    chunk = sock.recv(65536)
                    if not chunk:
                        return False
                    buf += chunk
                    while True:
                        i = buf.find(b"\n")
                        if i < 0:
                            break
                        line, buf = buf[:i], buf[i + 1:]
                        if len(line) + 1 > self.max_line:
                            return False
                        fatal = self._on_line(line)
                        if fatal:
                            return fatal == "forbidden"
                    if len(buf) > self.max_line:
                        return False
                now = time.monotonic()
                if now >= next_metrics:
                    next_metrics = now + self.o["interval"]
                    self._send_metrics(sock)
                if self.flush_req:
                    self.flush_req = False
                    if now - self.last_flush >= 1.0:
                        self._send_metrics(sock)
                if self.actions_req and now >= self.last_actions + 2.0:
                    self.actions_req = False
                    self._send_actions(sock)
                self._drain(sock)
        finally:
            sel.close()
        return False

    def _drain(self, sock):
        now = time.monotonic()
        self.tokens = min(20.0, self.tokens + (now - self.token_at) * 5.0)
        self.token_at = now
        while True:  # action results first
            with self.lock:
                if not self.out:
                    break
                msg = self.out.popleft()
            self._send(sock, msg)
        while True:
            with self.lock:
                if not self.errs or self.tokens < 1:
                    break
                r = self.errs.popleft()
            self.tokens -= 1
            self._send(sock, {"type": "error", "message": r["message"], "stack": r["stack"],
                              "fingerprint": r["fingerprint"], "level": r["level"]})
        while True:
            with self.lock:
                if not self.pub:
                    break
                msg = self.pub.popleft()
            self._send(sock, msg)

    def _on_line(self, line):
        try:
            m = json.loads(line.decode("utf-8"))
        except Exception:
            return None
        if not isinstance(m, dict):
            return None
        t = m.get("type")
        if t == "hello_ack":
            lim = m.get("limits")
            if isinstance(lim, dict) and isinstance(lim.get("max_line"), int) and lim["max_line"] > 1024:
                self.max_line = min(MAX_LINE, lim["max_line"])
        elif t == "action_call":
            self._start_action(m)
        elif t == "notice" and m.get("fatal"):
            # forbidden and unsupported_version are not fixed by retrying soon
            return "forbidden" if m.get("code") in ("forbidden", "unsupported_version") else "fatal"
        return None

    # ---- actions ----

    def _reply(self, cid, ok, result=None, error=""):
        msg = {"type": "action_result", "id": cid, "ok": ok}
        if ok:
            try:
                s = json.dumps(result, allow_nan=False)
                if len(s.encode("utf-8")) > self.max_line - 4096:
                    msg["ok"], msg["error"] = False, "result is larger than 1 MB"
                else:
                    msg["result"] = json.loads(s)
            except (TypeError, ValueError) as e:
                msg["ok"], msg["error"] = False, "result is not JSON: %s" % e
        else:
            msg["error"] = str(error)
        with self.lock:
            self.out.append(msg)
        self.wake()

    def _start_action(self, m):
        cid, name = m.get("id"), m.get("name")
        a = _actions.find_action(name)
        if a is None:
            return self._reply(cid, False, error='unknown action "%s"' % name)
        with self.lock:
            if self.running >= MAX_RUNNING_ACTIONS:
                busy = True
            else:
                busy = False
                self.running += 1
        if busy:
            return self._reply(cid, False, error="too many actions running")
        args = m.get("args") if isinstance(m.get("args"), dict) else {}
        threading.Thread(target=self._run_action, args=(cid, name, a, args), name="pm2go-action", daemon=True).start()

    def _run_action(self, cid, name, a, args):
        box = {}

        def work():
            try:
                res = a["handler"](args)
                if hasattr(res, "__await__"):
                    import asyncio

                    async def await_it():
                        return await res

                    res = asyncio.run(await_it())
                box["ok"], box["res"] = True, res
            except BaseException as e:  # noqa: BLE001 - an action must never take the SDK down
                box["ok"], box["err"] = False, str(e) or type(e).__name__

        w = threading.Thread(target=work, name="pm2go-action-" + str(name), daemon=True)
        w.start()
        w.join(self.o["action_timeout"])
        try:
            if w.is_alive():
                self._reply(cid, False, error='action "%s" timed out after 30s' % name)
            elif box.get("ok"):
                self._reply(cid, True, box.get("res"))
            else:
                self._reply(cid, False, error=box.get("err", "action failed"))
        finally:
            with self.lock:
                self.running -= 1

    def close(self):
        self.stop.set()
        self.wake()
        if self.thread.is_alive() and self.thread is not threading.current_thread():
            self.thread.join(timeout=2.0)
        for s in (self.wake_r, self.wake_w):
            try:
                s.close()
            except OSError:
                pass


def init(socket_path=None, name=None, metrics_interval=5.0, runtime_metrics=False, capture_uncaught=False,
         min_backoff=0.5, max_backoff=10.0, forbid_delay=60.0, action_timeout=ACTION_TIMEOUT,
         _allow_fast=False):
    """Connect to the pm2go daemon in the background. Returns at once, never raises,
    and does nothing at all when PMGO_SDK_SOCKET is unset (the app is not under pm2go)."""
    global _state
    try:
        if runtime_metrics:
            from ._runtime import enable_runtime_metrics
            enable_runtime_metrics()
        if capture_uncaught:
            _capture_uncaught()
        path = socket_path or os.environ.get("PMGO_SDK_SOCKET", "")
        if not path:
            return
        with _state_lock:
            if _state is not None:
                return
            c = _Client({
                "socket": path, "name": name or "",
                "interval": max(float(metrics_interval), 0.05 if _allow_fast else 1.0),
                "min_backoff": min_backoff, "max_backoff": max_backoff,
                "forbid_delay": forbid_delay, "action_timeout": action_timeout,
            })
            _state = c
        _actions.set_change_hook(_on_actions_changed)
        c.thread.start()
    except Exception:
        pass


def _on_actions_changed():
    c = _state
    if c is not None:
        c.actions_req = True
        c.wake()


_uncaught_hooked = False


def _capture_uncaught():
    global _uncaught_hooked
    if _uncaught_hooked:
        return
    _uncaught_hooked = True
    import sys

    from ._errors import notify_error

    prev_exc = sys.excepthook

    def hook(tp, val, tb):
        try:
            if val is not None and not issubclass(tp, KeyboardInterrupt):
                val.__traceback__ = tb
                notify_error(val, level="fatal")
                time.sleep(0.2)  # give the SDK thread a moment to send before the interpreter exits
        finally:
            prev_exc(tp, val, tb)

    sys.excepthook = hook
    prev_thr = threading.excepthook

    def thook(args):
        try:
            if args.exc_value is not None and args.exc_type is not SystemExit:
                notify_error(args.exc_value, level="fatal")
        finally:
            prev_thr(args)

    threading.excepthook = thook


def close():
    global _state
    with _state_lock:
        c, _state = _state, None
    _actions.set_change_hook(lambda: None)
    while _close_hooks:
        try:
            _close_hooks.pop()()
        except Exception:
            pass
    if c is not None:
        c.close()


def enabled():
    return _state is not None


def connected():
    c = _state
    return c is not None and c.connected.is_set()


def flush():
    """Send the metrics now instead of at the next tick (at most once a second)."""
    c = _state
    if c is not None:
        c.flush_req = True
        c.wake()


def enqueue_error(r):
    c = _state
    if c is not None:
        c.enqueue_error(r)


def publish(obj):
    c = _state
    return c.publish(obj) if c is not None else False


def on_close(fn):
    _close_hooks.append(fn)
