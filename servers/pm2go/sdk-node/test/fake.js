'use strict';

// A fake pm2go daemon: a unix socket server that records every line.
const net = require('net');
const fs = require('fs');
const os = require('os');
const path = require('path');

async function startFake(socketPath) {
  const dir = socketPath ? null : fs.mkdtempSync(path.join(os.tmpdir(), 'pgsdk'));
  const sock = socketPath || path.join(dir, 's.sock');
  const f = { path: sock, lines: [], conns: [], onConn: null, autoAck: true };
  const server = net.createServer((c) => {
    f.conns.push(c);
    let buf = '';
    c.on('data', (d) => {
      if (f.paused) return;
      buf += d.toString('utf8');
      let i;
      while ((i = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, i);
        buf = buf.slice(i + 1);
        let m;
        try { m = JSON.parse(line); } catch (_) { continue; }
        f.lines.push(m);
        if (m.type === 'hello' && f.autoAck) {
          c.write(JSON.stringify({ type: 'hello_ack', v: 1, limits: { max_line: 1048576, max_metrics: 200, max_metric_name: 160, max_actions: 100 } }) + '\n');
        }
      }
    });
    c.on('error', () => {});
    if (f.onConn) f.onConn(c);
  });
  await new Promise((r) => server.listen(sock, r));
  f.send = (obj) => { for (const c of f.conns) if (!c.destroyed) c.write(JSON.stringify(obj) + '\n'); };
  f.of = (type) => f.lines.filter((l) => l.type === type);
  f.close = async () => {
    for (const c of f.conns) c.destroy();
    await new Promise((r) => server.close(r));
    if (dir) fs.rmSync(dir, { recursive: true, force: true });
  };
  // stop() closes the server but keeps the socket path so a new fake can take it over
  f.stop = async () => {
    for (const c of f.conns) c.destroy();
    f.conns = [];
    await new Promise((r) => server.close(r));
  };
  return f;
}

// waitFor polls until cond() is truthy. The limit only bounds a broken test.
async function waitFor(what, cond, ms = 60000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const v = cond();
    if (v) return v;
    await new Promise((r) => setTimeout(r, 10));
  }
  throw new Error('timed out waiting for ' + what);
}

module.exports = { startFake, waitFor };
