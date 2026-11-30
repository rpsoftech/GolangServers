'use strict';

// Request statistics (route_stats) for every request and root-span traces for
// the requests worth keeping (failed, slow, or sampled). Only the root span is
// recorded: child spans (database, outgoing HTTP) are not supported.

const crypto = require('crypto');
const client = require('./client');
const { bucketOf, normalizePath, normalizeMethod } = require('./routes');

const MAX_ROUTES = 200;
const MAX_PENDING = 3000; // finished entries kept while the daemon is away
const PER_MESSAGE = 100;
const MAX_MESSAGES = 10;
const MAX_TRACES_PER_SEC = 50;

const cfg = { sampleRate: 0.1, slowMs: 1000, statsEveryMs: 10000, flushEveryMs: 2000 };

let routes = new Map(); // "METHOD route" -> accumulator
let finished = []; // finished route entries not sent yet
let traces = [];
let tokens = MAX_TRACES_PER_SEC * 2;
let tokenAt = Date.now();
let timers = [];

// configureTracing({sampleRate, slowMs, statsEveryMs, flushEveryMs}); call before serving.
function configureTracing(o) {
  const c = o || {};
  if (typeof c.sampleRate === 'number') cfg.sampleRate = Math.min(Math.max(c.sampleRate, 0), 1);
  if (typeof c.slowMs === 'number' && c.slowMs > 0) cfg.slowMs = c.slowMs;
  if (typeof c.statsEveryMs === 'number' && c.statsEveryMs >= 50) cfg.statsEveryMs = c.statsEveryMs;
  if (typeof c.flushEveryMs === 'number' && c.flushEveryMs >= 50) cfg.flushEveryMs = c.flushEveryMs;
}

function ensureTimers() {
  if (timers.length || !client.enabled()) return;
  const a = setInterval(sendStats, cfg.statsEveryMs);
  const b = setInterval(sendTraces, cfg.flushEveryMs);
  a.unref();
  b.unref();
  timers = [a, b];
  client.onClose(() => {
    timers.forEach(clearInterval);
    timers = [];
    routes = new Map();
    finished = [];
    traces = [];
  });
}

function newAcc(method, route) { return { method, route, cur: null }; }

function observe(method, route, nowMs, durUs, isErr) {
  const key = method + ' ' + route;
  let acc = routes.get(key);
  if (!acc) {
    if (routes.size >= MAX_ROUTES) {
      route = '(other)';
      acc = routes.get(method + ' (other)');
      if (!acc) { acc = newAcc(method, route); routes.set(method + ' (other)', acc); }
    } else {
      acc = newAcc(method, route);
      routes.set(key, acc);
    }
  }
  const minute = Math.floor(nowMs / 60000) * 60000;
  if (acc.cur && acc.cur.ts !== minute) rotate(acc);
  const startMs = nowMs - Math.floor(durUs / 1000);
  let d = acc.cur;
  if (!d) {
    d = acc.cur = { route: acc.route, method: acc.method, ts: minute, count: 0, errors: 0, sum_us: 0, max_us: 0, first: startMs, last: nowMs, buckets: {} };
  } else if (startMs < d.first) d.first = startMs;
  d.count++;
  d.sum_us += durUs;
  if (durUs > d.max_us) d.max_us = durUs;
  if (isErr) d.errors++;
  d.last = nowMs;
  const b = bucketOf(durUs);
  d.buckets[b] = (d.buckets[b] || 0) + 1;
}

function rotate(acc) {
  if (!acc.cur) return;
  finished.push(acc.cur);
  acc.cur = null;
  if (finished.length > MAX_PENDING) finished.splice(0, finished.length - MAX_PENDING);
}

function sendStats() {
  try {
    for (const acc of routes.values()) rotate(acc);
    if (!finished.length || !client.enabled()) return;
    let sent = 0;
    while (finished.length && sent < MAX_MESSAGES) {
      const batch = finished.slice(0, PER_MESSAGE);
      const ok = client.publish({ type: 'route_stats', ts: Date.now(), window_ms: 60000, routes: batch });
      if (!ok) break; // keep the rest for the next round
      finished.splice(0, batch.length);
      sent++;
    }
  } catch (_) { /* never throw into the app */ }
}

function sendTraces() {
  try {
    if (!traces.length || !client.enabled()) return;
    const batch = traces;
    traces = [];
    for (const t of batch) client.publish(t);
  } catch (_) { /* ignore */ }
}

function keepTrace(t, failed, durMs) {
  if (!failed && durMs < cfg.slowMs && Math.random() >= cfg.sampleRate) return;
  const n = Date.now();
  tokens = Math.min(MAX_TRACES_PER_SEC * 2, tokens + ((n - tokenAt) / 1000) * MAX_TRACES_PER_SEC);
  tokenAt = n;
  if (tokens < 1 || traces.length >= 500) return;
  tokens -= 1;
  traces.push(t);
}

// record is the single entry point of all adapters.
function record({ method, route, status, startNs, startMs, error }) {
  try {
    if (!client.enabled()) return;
    ensureTimers();
    const durUs = Math.max(0, Math.round(Number(process.hrtime.bigint() - startNs) / 1000));
    const m = normalizeMethod(method);
    const failed = status >= 500 || !!error;
    observe(m, route, Date.now(), durUs, failed);
    const root = { id: 1, parent: 0, name: `${m} ${route}`, kind: 'server', start_us: 0, dur_us: durUs, attrs: { 'http.status': String(status) } };
    if (error) root.error = String(error).slice(0, 500);
    keepTrace({
      type: 'trace', trace_id: crypto.randomBytes(16).toString('hex'), ts: startMs, duration_us: durUs,
      method: m, route, status, error: error ? String(error).slice(0, 500) : '', dropped_spans: 0, spans: [root],
    }, failed, durUs / 1000);
  } catch (_) { /* never throw into the app */ }
}

function begin() { return { startNs: process.hrtime.bigint(), startMs: Date.now() }; }

function routeOf(req) {
  // Express: the matched pattern; Fastify: routeOptions.url; else the path with ids replaced.
  if (req.route && typeof req.route.path === 'string') return (req.baseUrl || '') + req.route.path;
  if (req.routeOptions && req.routeOptions.url) return req.routeOptions.url;
  if (typeof req.routerPath === 'string' && req.routerPath) return req.routerPath;
  const url = req.originalUrl || req.url || '/';
  const q = url.indexOf('?');
  return normalizePath(q >= 0 ? url.slice(0, q) : url);
}

// middleware() returns Express/connect style middleware. Register it before the routes.
function middleware() {
  return function pm2goMiddleware(req, res, next) {
    if (!client.enabled()) return next();
    const t = begin();
    let done = false;
    const end = (aborted) => {
      if (done) return;
      done = true;
      record({ ...t, method: req.method, route: routeOf(req), status: aborted ? 499 : res.statusCode, error: res.pm2goError });
    };
    res.on('finish', () => end(false));
    res.on('close', () => end(!res.writableFinished));
    next();
  };
}

// wrapHandler(handler) wraps a plain http.createServer handler.
function wrapHandler(handler) {
  const mw = middleware();
  return function pm2goHandler(req, res) {
    mw(req, res, () => handler(req, res));
  };
}

// fastifyPlugin is a plain function: await app.register(pm2go.fastifyPlugin)
// (it does not use encapsulation, so the hooks apply to every route).
function fastifyPlugin(app, _opts, done) {
  app.addHook('onRequest', (request, reply, next) => { request.pm2goStart = begin(); next(); });
  app.addHook('onResponse', (request, reply, next) => {
    if (request.pm2goStart) {
      record({ ...request.pm2goStart, method: request.method, route: routeOf(request), status: reply.statusCode });
    }
    next();
  });
  if (done) done();
}
fastifyPlugin[Symbol.for('skip-override')] = true;

module.exports = { middleware, wrapHandler, fastifyPlugin, configureTracing, _internal: { observe, sendStats, sendTraces, routes: () => routes } };
