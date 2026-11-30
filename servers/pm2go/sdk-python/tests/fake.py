"""A fake pm2go daemon: a unix socket server that records every line."""

import json
import os
import shutil
import socket
import tempfile
import threading
import time


class Fake:
    def __init__(self, path=None):
        self.dir = None
        if path is None:
            self.dir = tempfile.mkdtemp(prefix="pgsdk")
            path = os.path.join(self.dir, "s.sock")
        self.path = path
        self.lines = []
        self.conns = []
        self.auto_ack = True
        self.on_conn = None
        self.paused = False
        self.lock = threading.Lock()
        self.srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.srv.bind(path)
        self.srv.listen(8)
        self.stopped = False
        threading.Thread(target=self._accept, daemon=True).start()

    def _accept(self):
        while True:
            try:
                c, _ = self.srv.accept()
            except OSError:
                return
            self.conns.append(c)
            threading.Thread(target=self._serve, args=(c,), daemon=True).start()

    def _serve(self, c):
        if self.on_conn:
            self.on_conn(c)
        buf = b""
        while True:
            try:
                d = c.recv(65536)
            except OSError:
                return
            if not d:
                return
            while self.paused:
                time.sleep(0.01)
            buf += d
            while b"\n" in buf:
                line, buf = buf.split(b"\n", 1)
                try:
                    m = json.loads(line)
                except ValueError:
                    continue
                with self.lock:
                    self.lines.append(m)
                if m.get("type") == "hello" and self.auto_ack:
                    self.send_to(c, {"type": "hello_ack", "v": 1, "limits": {"max_line": 1048576, "max_metrics": 200,
                                                                              "max_metric_name": 160, "max_actions": 100}})

    @staticmethod
    def send_to(c, obj):
        try:
            c.sendall((json.dumps(obj) + "\n").encode())
        except OSError:
            pass

    def send(self, obj):
        for c in list(self.conns):
            self.send_to(c, obj)

    def of(self, typ):
        with self.lock:
            return [l for l in self.lines if l.get("type") == typ]

    def drop_connections(self):
        for c in self.conns:
            try:
                c.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass
            c.close()
        self.conns = []

    def stop(self):
        """Close the server but keep the socket path free for a new Fake."""
        self.drop_connections()
        self.srv.close()
        try:
            os.unlink(self.path)
        except OSError:
            pass

    def close(self):
        self.stop()
        if self.dir:
            shutil.rmtree(self.dir, ignore_errors=True)


def wait_for(what, cond, timeout=60.0):
    """Poll until cond() is truthy. The limit only bounds a broken test."""
    end = time.time() + timeout
    while time.time() < end:
        v = cond()
        if v:
            return v
        time.sleep(0.01)
    raise AssertionError("timed out waiting for " + what)
