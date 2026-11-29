'use strict';

const net = require('net');
const metrics = require('./metrics');
const actions = require('./actions');

const VERSION = '0.1.0';
const PROTOCOL = 1;
const MAX_LINE = 1 << 20; // longest message in either direction, newline included
const MAX_BUFFERED = 4 << 20; // unsent bytes we tolerate before dropping messages
const STALL_MS = 10000; // the daemon has not read for this long: drop the connection
const ACTION_TIMEOUT_MS = 30000;
const MAX_RUNNING_ACTIONS = 32;
const MAX_ERR_QUEUE = 64;
const MAX_PUB_QUEUE = 512;

let state = null; // the running client, null when not under pm2go or after close()
const closeHooks = [];

function envInt(k) {
  const n = parseInt(process.env[k] || '', 10);
  return Number.isFinite(n) ? n : undefined;
}

class Client {
  constructor(opts) {
    this.opts = opts;
    this.socketPath = opts.socket;
    this.sock = null;
    this.isConnected = false;
    this.closed = false;
    this.maxLine = MAX_LINE;
    this.backoff = opts.minBackoffMs;
    this.reconnectTimer = null;
    this.metricsTimer = null;
    this.stallTimer = null;
    this.actionsTimer = null;
    this.errTimer = null;
    this.lastActionsSent = 0;
    this.lastFlush = 0;
    this.stallSince = 0;
    this.sessionStart = 0;
    this.errQueue = [];
    this.pubQueue = [];
    this.tokens = 20; // error report limiter: burst 20, 5 per second
    this.tokenAt = Date.now();
    this.running = 0;
    this.forbidden = false;
  }

  start() { this.connect(); }

  // ---- connection ----

  connect() {
    if (this.closed) return;
    let sock;
    try {
      sock = net.createConnection({ path: this.socketPath });
    } catch (_) {
      this.scheduleReconnect(false);
      return;
    }
    this.sock = sock;
    sock.unref();
    let buf = Buffer.alloc(0);
    let failedFatal = false;
    sock.on('connect', () => {
      if (this.closed || this.sock !== sock) return sock.destroy();
      this.sessionStart = Date.now();
      this.stallSince = 0;
      this.isConnected = true;
      this.maxLine = MAX_LINE;
      this.writeObj(this.helloMsg());
      this.sendActions();
      this.sendMetrics();
      this.drainQueues();
      this.metricsTimer = setInterval(() => this.sendMetrics(), this.opts.intervalMs);
      this.metricsTimer.unref();
      this.stallTimer = setInterval(() => this.checkStall(), 1000);
      this.stallTimer.unref();
    });
    sock.on('data', (chunk) => {
      buf = buf.length ? Buffer.concat([buf, chunk]) : chunk;
      let i;
      while ((i = buf.indexOf(0x0a)) >= 0) {
        const line = buf.subarray(0, i);
        buf = buf.subarray(i + 1);
        if (line.length + 1 > this.maxLine) { sock.destroy(); return; }
        this.onLine(line, (fatal) => { failedFatal = failedFatal || fatal; });
      }
      if (buf.length > this.maxLine) sock.destroy(); // a line that is too long cannot be valid
    });
    sock.on('drain', () => { this.stallSince = 0; this.drainQueues(); });
    sock.on('error', () => { /* 'close' follows */ });
    sock.on('close', () => {
      if (this.sock !== sock) return;
      this.sock = null;
      this.isConnected = false;
      clearInterval(this.metricsTimer);
      clearInterval(this.stallTimer);
      const lived = this.sessionStart ? Date.now() - this.sessionStart : 0;
      this.sessionStart = 0;
      if (lived > 30000) this.backoff = this.opts.minBackoffMs;
      this.scheduleReconnect(this.forbidden);
      this.forbidden = false;
    });
  }

  scheduleReconnect(long) {
    if (this.closed) return;
    const delay = long ? this.opts.forbidDelayMs : this.backoff;
    this.backoff = Math.min(this.backoff * 2, this.opts.maxBackoffMs);
    this.reconnectTimer = setTimeout(() => this.connect(), delay);
    this.reconnectTimer.unref();
  }

  checkStall() {
    if (this.sock && this.stallSince && Date.now() - this.stallSince > STALL_MS) this.sock.destroy();
  }

  // ---- writing ----

  // writeObj sends one message. It never throws and never blocks: it returns
  // false when the message was dropped (not connected, too large, backed up).
  writeObj(obj) {
    const sock = this.sock;
    if (!sock || !this.isConnected || sock.destroyed) return false;
    let line;
    try {
      line = JSON.stringify(obj) + '\n';
    } catch (_) {
      return false;
    }
    if (Buffer.byteLength(line) > this.maxLine) return false;
    if (sock.writableLength > MAX_BUFFERED) return false;
    try {
      const ok = sock.write(line);
      if (!ok && !this.stallSince) this.stallSince = Date.now();
    } catch (_) {
      return false;
    }
    return true;
  }

  helloMsg() {
    const m = { type: 'hello', v: PROTOCOL, pid: process.pid, sdk_version: VERSION, language: 'node' };
    const name = this.opts.name || process.env.PMGO_NAME;
    if (name) m.name = name;
    const id = envInt('PMGO_ID');
    if (id !== undefined) m.id = id;
    const inst = envInt('PMGO_INSTANCE_ID');
    if (inst !== undefined) m.instance = inst;
    return m;
  }

  sendMetrics() {
    const { values, types } = metrics.collectAll();
    if (Object.keys(values).length === 0) return;
    this.lastFlush = Date.now();
    this.writeObj({ type: 'metrics', ts: Date.now(), values, types });
  }

  sendActions() {
    const list = actions.actionList();
    if (list.length === 0) return;
    this.lastActionsSent = Date.now();
    this.writeObj({ type: 'action_register', actions: list });
  }

  // The daemon allows one action_register per 2 s: coalesce changes.
  wakeActions() {
    if (!this.isConnected || this.actionsTimer) return;
    const wait = Math.max(0, this.lastActionsSent + 2000 - Date.now());
    this.actionsTimer = setTimeout(() => { this.actionsTimer = null; this.sendActions(); }, wait);
    this.actionsTimer.unref();
  }

  refill() {
    const t = Date.now();
    this.tokens = Math.min(20, this.tokens + ((t - this.tokenAt) / 1000) * 5);
    this.tokenAt = t;
  }

  enqueueError(r) {
    if (r.message.length > 8192) r.message = r.message.slice(0, 8192);
    if (r.stack.length > 32768) r.stack = r.stack.slice(0, 32768);
    if (this.errQueue.length >= MAX_ERR_QUEUE) return; // an error storm must not grow memory
    this.errQueue.push(r);
    this.drainQueues();
  }

  publish(obj) {
    if (this.isConnected && this.pubQueue.length === 0 && this.writeObj(obj)) return true;
    if (this.pubQueue.length >= MAX_PUB_QUEUE) return false;
    this.pubQueue.push(obj);
    return true;
  }

  drainQueues() {
    if (!this.isConnected) return;
    this.refill();
    while (this.errQueue.length && this.tokens >= 1 && this.sock.writableLength <= MAX_BUFFERED) {
      this.tokens -= 1;
      const r = this.errQueue.shift();
      this.writeObj({ type: 'error', message: r.message, stack: r.stack, fingerprint: r.fingerprint, level: r.level });
    }
    while (this.pubQueue.length && this.sock.writableLength <= MAX_BUFFERED) this.writeObj(this.pubQueue.shift());
    if (this.errQueue.length && !this.errTimer) {
      this.errTimer = setTimeout(() => { this.errTimer = null; this.drainQueues(); }, 250);
      this.errTimer.unref();
    }
  }

  // ---- reading ----

  onLine(line, markFatal) {
    let m;
    try { m = JSON.parse(line.toString('utf8')); } catch (_) { return; }
    if (!m || typeof m !== 'object') return;
    switch (m.type) {
      case 'hello_ack':
        if (m.limits && Number.isInteger(m.limits.max_line) && m.limits.max_line > 1024) {
          this.maxLine = Math.min(MAX_LINE, m.limits.max_line);
        }
        break;
      case 'action_call':
        this.runAction(m);
        break;
      case 'notice':
        if (m.fatal) {
          markFatal(true);
          // forbidden and unsupported_version cannot be fixed by retrying soon
          if (m.code === 'forbidden' || m.code === 'unsupported_version') this.forbidden = true;
        }
        break;
      default:
        break; // unknown types are ignored
    }
  }

  runAction(m) {
    const reply = (ok, result, error) => {
      const msg = { type: 'action_result', id: m.id, ok };
      if (ok) {
        let s;
        try { s = JSON.stringify(result === undefined ? null : result); } catch (e) { s = undefined; msg.ok = false; msg.error = 'result is not JSON: ' + e.message; }
        if (s !== undefined && Buffer.byteLength(s) > this.maxLine - 4096) { msg.ok = false; msg.error = 'result is larger than 1 MB'; } else if (s !== undefined) msg.result = JSON.parse(s);
      } else {
        msg.error = String(error);
      }
      this.writeObj(msg);
    };
    const a = actions.findAction(m.name);
    if (!a) return reply(false, null, `unknown action "${m.name}"`);
    if (this.running >= MAX_RUNNING_ACTIONS) return reply(false, null, 'too many actions running');
    const args = m.args && typeof m.args === 'object' && !Array.isArray(m.args) ? m.args : {};
    this.running++;
    const ac = new AbortController();
    let done = false;
    const finish = (fn) => { if (done) return; done = true; clearTimeout(timer); this.running--; fn(); };
    const timer = setTimeout(() => {
      finish(() => { ac.abort(); reply(false, null, `action "${m.name}" timed out after 30s`); });
    }, this.opts.actionTimeoutMs);
    timer.unref();
    let p;
    try { p = Promise.resolve(a.handler(args, { signal: ac.signal })); } catch (e) { p = Promise.reject(e); }
    p.then(
      (res) => finish(() => reply(true, res)),
      (e) => finish(() => reply(false, null, e && e.message ? e.message : String(e))),
    );
  }

  close() {
    this.closed = true;
    for (const t of [this.reconnectTimer, this.actionsTimer, this.errTimer]) clearTimeout(t);
    clearInterval(this.metricsTimer);
    clearInterval(this.stallTimer);
    if (this.sock) this.sock.destroy();
    this.isConnected = false;
  }
}

// init connects to the pm2go daemon in the background. It returns at once,
// never throws and does nothing at all when the app does not run under pm2go
// (PMGO_SDK_SOCKET unset). Calling it again is harmless.
function init(options) {
  try {
    const o = options || {};
    if (o.runtimeMetrics) require('./runtime').enableRuntimeMetrics();
    if (o.captureUncaught) captureUncaught();
    const socket = o.socket || process.env.PMGO_SDK_SOCKET || '';
    if (!socket || state) return;
    const opts = {
      socket,
      name: o.name || '',
      intervalMs: Math.max(Number(o.metricsIntervalMs) || 5000, o.allowFastIntervals ? 50 : 1000),
      minBackoffMs: o.minBackoffMs || 500,
      maxBackoffMs: o.maxBackoffMs || 10000,
      forbidDelayMs: o.forbidDelayMs || 60000,
      actionTimeoutMs: o.actionTimeoutMs || ACTION_TIMEOUT_MS,
    };
    state = new Client(opts);
    actions.setChangeHook(() => { if (state) state.wakeActions(); });
    state.start();
  } catch (_) { /* never throw into the app */ }
}

let uncaughtHooked = false;
function captureUncaught() {
  if (uncaughtHooked) return;
  uncaughtHooked = true;
  // The monitor event observes without changing what Node does next.
  process.on('uncaughtExceptionMonitor', (err) => {
    require('./errors').notifyError(err, { level: 'fatal' });
  });
}

function close() {
  const c = state;
  state = null;
  actions.setChangeHook(() => {});
  while (closeHooks.length) { try { closeHooks.pop()(); } catch (_) { /* ignore */ } }
  if (c) c.close();
}

const enabled = () => state !== null;
const connected = () => state !== null && state.isConnected;

// flush sends the metrics now instead of at the next tick (at most once a second).
function flush() {
  if (state && state.isConnected && Date.now() - state.lastFlush >= 1000) state.sendMetrics();
}

function enqueueError(r) { if (state) state.enqueueError(r); }
function publish(obj) { return state ? state.publish(obj) : false; }
function onClose(fn) { closeHooks.push(fn); }

module.exports = { VERSION, init, close, enabled, connected, flush, enqueueError, publish, onClose };
