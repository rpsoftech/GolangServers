# Copyright (c) rpsoftech. Part of github.com/rpsoftech/golang-servers (servers/pm2go). All rights reserved.
"""Example app for pm2go: run it with `pm2go start examples/app.py --interpreter python3`
(or directly: without pm2go the SDK does nothing). The conformance test in
servers/pm2go/sdk/conformance starts it under a real daemon."""

import os
import signal
import sys
import threading
import socketserver
from wsgiref.simple_server import WSGIRequestHandler, WSGIServer, make_server

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

import pm2go_sdk as pm2go  # noqa: E402

pm2go.gauge("app.value").set(float(os.environ.get("APP_VALUE") or 0))
pm2go.counter("app.requests").add(3)
latency = pm2go.histogram("app.latency")
for i in range(1, 11):
    latency.observe(i)
pm2go.meter("app.jobs").mark(10)


@pm2go.action("echo", "Returns its arguments and the pid", args=[{"name": "msg", "type": "string"}])
def echo(args):
    return {"args": args, "pid": os.getpid(), "instance": os.environ.get("PMGO_INSTANCE_ID")}


@pm2go.action("fail", "Always fails")
def fail(args):
    raise RuntimeError("action failed on purpose")


@pm2go.action("report", "Reports an error")
def report(args):
    pm2go.notify_error(RuntimeError("reported from action: %s" % args.get("msg")), fingerprint="test-report")
    return "reported"


pm2go.init(runtime_metrics=True, capture_uncaught=True)

if os.environ.get("APP_PORT"):
    def app(environ, start_response):
        start_response("200 OK", [("Content-Type", "text/plain")])
        return [b"hello\n"]

    class Quiet(WSGIRequestHandler):
        def log_message(self, *args):
            pass

    class Server(WSGIServer):
        def server_bind(self):  # skip the reverse DNS lookup of the default implementation
            socketserver.TCPServer.server_bind(self)
            self.server_name, self.server_port = "127.0.0.1", self.server_address[1]
            self.setup_environ()

    server = make_server("127.0.0.1", int(os.environ["APP_PORT"]), pm2go.WSGIMiddleware(app),
                         server_class=Server, handler_class=Quiet)
    threading.Thread(target=server.serve_forever, daemon=True).start()

stop = threading.Event()
signal.signal(signal.SIGTERM, lambda *_: stop.set())
signal.signal(signal.SIGINT, lambda *_: stop.set())
stop.wait()
pm2go.close()
