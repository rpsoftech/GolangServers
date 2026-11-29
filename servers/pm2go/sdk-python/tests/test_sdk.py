import asyncio
import io
import os
import sys
import time
import unittest
import wsgiref.util

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
sys.path.insert(0, os.path.dirname(__file__))

import pm2go_sdk as sdk  # noqa: E402
from pm2go_sdk import _metrics  # noqa: E402
from fake import Fake, wait_for  # noqa: E402

FAST = dict(min_backoff=0.02, max_backoff=0.1, _allow_fast=True, metrics_interval=1.0)


class Base(unittest.TestCase):
    def setUp(self):
        os.environ.pop("PMGO_SDK_SOCKET", None)
        _metrics._registry.clear()
        self.fake = None

    def tearDown(self):
        sdk.close()
        if self.fake:
            self.fake.close()

    def start(self, **kw):
        self.fake = Fake()
        sdk.init(socket_path=self.fake.path, **{**FAST, **kw})
        return self.fake


class NoOp(Base):
    def test_init_without_socket_does_nothing(self):
        import threading
        before = threading.active_count()
        sdk.init()
        self.assertFalse(sdk.enabled())
        self.assertFalse(sdk.connected())
        self.assertEqual(threading.active_count(), before)  # no thread at all
        sdk.gauge("noop.g").set(1)
        sdk.counter("noop.c").inc()
        sdk.notify_error(RuntimeError("ignored"))
        sdk.register_action("noop", "x", None, lambda a: 1)
        sdk.flush()
        sdk.close()


class Protocol(Base):
    def test_everything(self):
        os.environ.update(PMGO_NAME="svc", PMGO_ID="3", PMGO_INSTANCE_ID="1")
        sdk.gauge("app.value").set(42)
        sdk.counter("app.requests").add(3)
        sdk.counter("app.requests").add(-5)
        h = sdk.histogram("app.latency")
        for i in range(1, 11):
            h.observe(i)
        sdk.meter("app.rate").mark(5)
        sdk.gauge("app.fn", lambda: 7)
        sdk.gauge("app.throws", lambda: 1 / 0)
        sdk.gauge("app.nan").set(float("nan"))
        sdk.register_action("echo", "Echo", [{"name": "msg", "type": "string"}], lambda a: {"args": a})
        sdk.register_action("fail", "Fails", None, lambda a: 1 / 0)
        sdk.register_action("big", "Too big", None, lambda a: "x" * (1 << 20))

        async def acoro(args):
            await asyncio.sleep(0)
            return "async " + str(args.get("n"))

        sdk.register_action("coro", "Coroutine", None, acoro)

        @sdk.action("deco", "Decorated")
        def deco(args):
            return "decorated"

        import threading
        gate = threading.Event()
        sdk.register_action("slow", "Never answers in time", None, lambda a: gate.wait(5))
        f = self.start(action_timeout=0.3)
        self.assertTrue(sdk.enabled())
        wait_for("metrics", lambda: f.of("metrics"))

        hello = f.lines[0]
        self.assertEqual(hello["type"], "hello")
        self.assertEqual((hello["v"], hello["name"], hello["id"], hello["instance"], hello["language"]), (1, "svc", 3, 1, "python"))
        self.assertEqual(hello["pid"], os.getpid())
        m = f.of("metrics")[0]
        v, t = m["values"], m["types"]
        self.assertEqual(v["app.value"], 42)
        self.assertEqual((v["app.requests"], t["app.requests"]), (3, "counter"))
        self.assertEqual((v["app.latency.count"], v["app.latency.p50"], v["app.latency.p95"], v["app.latency.mean"]), (10, 5, 10, 5.5))
        self.assertEqual(t["app.latency.p99"], "histogram")
        self.assertGreater(v["app.rate"], 0)
        self.assertEqual(t["app.rate"], "meter")
        self.assertEqual(v["app.fn"], 7)
        self.assertNotIn("app.throws", v)
        self.assertEqual(v["app.nan"], 0)

        reg = f.of("action_register")[0]
        self.assertIn({"name": "echo", "description": "Echo", "args": [{"name": "msg", "type": "string"}]}, reg["actions"])

        def call(cid, name, args=None):
            f.send({"type": "action_call", "id": cid, "name": name, "args": args or {}})
            return wait_for("result " + cid, lambda: next((r for r in f.of("action_result") if r["id"] == cid), None))

        self.assertEqual(call("a1", "echo", {"msg": "hi"}), {"type": "action_result", "id": "a1", "ok": True, "result": {"args": {"msg": "hi"}}})
        r = call("a2", "fail")
        self.assertFalse(r["ok"])
        self.assertIn("division by zero", r["error"])
        self.assertEqual(call("a3", "nope")["error"], 'unknown action "nope"')
        self.assertEqual(call("a4", "coro", {"n": 5})["result"], "async 5")
        self.assertEqual(call("a5", "deco")["result"], "decorated")
        big = call("a6", "big")
        self.assertFalse(big["ok"])
        self.assertIn("larger than 1 MB", big["error"])
        slow = call("a7", "slow")
        self.assertFalse(slow["ok"])
        self.assertIn("timed out", slow["error"])
        gate.set()

        sdk.notify_error(ValueError("bad thing 42"), level="warning", fingerprint="fp")
        sdk.notify_error("plain string")
        e = wait_for("error", lambda: f.of("error")[:1])[0]
        self.assertEqual((e["message"], e["fingerprint"], e["level"]), ("ValueError: bad thing 42", "fp", "warning"))
        wait_for("second error", lambda: len(f.of("error")) > 1)
        self.assertEqual(f.of("error")[1]["level"], "error")

        sdk.register_action("late", "Late", None, lambda a: 1)
        wait_for("second action_register", lambda: len(f.of("action_register")) > 1)
        self.assertTrue(any(a["name"] == "late" for a in f.of("action_register")[1]["actions"]))

        # daemon restart: reconnect repeats hello and metrics
        n = len(f.of("hello"))
        f.drop_connections()
        wait_for("second hello", lambda: len(f.of("hello")) > n)
        last = max(i for i, l in enumerate(f.lines) if l["type"] == "hello")
        wait_for("metrics after reconnect", lambda: any(l["type"] == "metrics" for l in f.lines[last:]))


class Failure(Base):
    def test_forbidden_backs_off_long(self):
        f = Fake()
        self.fake = f
        f.auto_ack = False
        f.on_conn = lambda c: f.send_to(c, {"type": "notice", "code": "forbidden", "message": "no", "fatal": True})
        sdk.init(socket_path=f.path, forbid_delay=60.0, **FAST)
        wait_for("hello", lambda: f.of("hello"))
        time.sleep(0.6)
        self.assertEqual(len(f.of("hello")), 1)

    def test_daemon_absent_then_appears(self):
        f0 = Fake()
        path = f0.path
        f0.stop()
        self.fake = f0
        sdk.gauge("late.g").set(1)
        sdk.init(socket_path=path, **FAST)
        time.sleep(0.15)
        self.assertFalse(sdk.connected())
        f = Fake(path)
        self.fake = f
        f.dir = f0.dir
        wait_for("hello", lambda: f.of("hello"))
        wait_for("connected", sdk.connected)

    def test_slow_daemon_and_error_storm(self):
        f = Fake()
        self.fake = f
        f.paused = True
        sdk.init(socket_path=f.path, **FAST)
        wait_for("connection", lambda: f.conns)
        start = time.time()
        for i in range(20000):
            sdk.notify_error(RuntimeError("storm %d" % i))
        for i in range(200):
            sdk.counter("c%d" % (i % 150)).inc()
            sdk.flush()
        self.assertLess(time.time() - start, 30)  # the app was never blocked
        f.paused = False
        time.sleep(1.5)
        self.assertLessEqual(len(f.of("error")), 64 + 20)

    def test_oversized_and_too_many(self):
        for i in range(300):
            sdk.gauge("many.%d" % i).set(i)
        f = self.start()
        sdk.notify_error(RuntimeError("m" * 100000))
        e = wait_for("error", lambda: f.of("error")[:1])[0]
        self.assertLessEqual(len(e["message"]), 8192)
        m = wait_for("metrics", lambda: f.of("metrics")[:1])[0]
        self.assertLessEqual(len(m["values"]), 200)
        self.assertIsNotNone(sdk.gauge("x" * 200))  # invalid name: detached gauge, no error


class Http(Base):
    def test_wsgi_route_stats_and_trace(self):
        sdk.configure_tracing(sample_rate=0, stats_every=0.1, flush_every=0.1)
        f = self.start()
        wait_for("connected", sdk.connected)

        def app(environ, start_response):
            boom = environ["PATH_INFO"].startswith("/boom")
            start_response("500 Internal Server Error" if boom else "200 OK", [("Content-Type", "text/plain")])
            return [b"x"]

        wrapped = sdk.WSGIMiddleware(app)

        def get(path):
            env = {}
            wsgiref.util.setup_testing_defaults(env)
            env.update(PATH_INFO=path, REQUEST_METHOD="GET")
            it = wrapped(env, lambda s, h, e=None: None)
            list(it)
            it.close()

        get("/users/123")
        get("/users/456")
        get("/boom")

        def stats():
            allr = [r for s in f.of("route_stats") for r in s["routes"]]
            return allr if sum(r["count"] for r in allr if r["route"] == "/users/:id") == 2 else None

        allr = wait_for("route_stats", stats)
        boom = next(r for r in allr if r["route"] == "/boom")
        self.assertEqual((boom["errors"], boom["method"]), (1, "GET"))
        self.assertTrue(boom["buckets"] and boom["sum_us"] > 0 and boom["ts"] % 60000 == 0)
        tr = wait_for("trace", lambda: f.of("trace")[:1])[0]
        self.assertEqual((tr["route"], tr["status"], len(tr["trace_id"])), ("/boom", 500, 32))
        self.assertEqual((tr["spans"][0]["id"], tr["spans"][0]["parent"]), (1, 0))
        time.sleep(0.3)
        self.assertEqual(len(f.of("trace")), 1)

    def test_asgi(self):
        sdk.configure_tracing(sample_rate=0, stats_every=0.1, flush_every=0.1)
        f = self.start()
        wait_for("connected", sdk.connected)

        async def app(scope, receive, send):
            await send({"type": "http.response.start", "status": 200, "headers": []})
            await send({"type": "http.response.body", "body": b"x"})

        wrapped = sdk.ASGIMiddleware(app)

        async def run():
            async def send(m):
                pass
            await wrapped({"type": "http", "method": "GET", "path": "/items/9"}, None, send)

        asyncio.run(run())
        allr = wait_for("route_stats", lambda: [r for s in f.of("route_stats") for r in s["routes"]])
        self.assertEqual((allr[0]["route"], allr[0]["count"], allr[0]["errors"]), ("/items/:id", 1, 0))


class Runtime(Base):
    def test_runtime_metrics(self):
        f = self.start(runtime_metrics=True)
        m = wait_for("metrics", lambda: f.of("metrics")[:1])[0]
        for k in ("python.threads", "python.gc_collections"):
            self.assertIn(k, m["values"])


class Overhead(Base):
    def test_hot_path(self):
        c, h = sdk.counter("bench.c"), sdk.histogram("bench.h")
        t0 = time.time()
        for i in range(200000):
            c.inc()
            h.observe(i)
        # generous bound for loaded CI runners; laptops need well under a second
        self.assertLess(time.time() - t0, 60)


if __name__ == "__main__":
    unittest.main()
