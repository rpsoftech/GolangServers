'use strict';

const test = require('node:test');
const assert = require('node:assert');
const http = require('http');
const sdk = require('..');
const { registry } = require('../lib/metrics');
const { startFake, waitFor } = require('./fake');

const FAST = { minBackoffMs: 20, maxBackoffMs: 100, metricsIntervalMs: 1000 };

test('init without a socket does nothing', () => {
  delete process.env.PMGO_SDK_SOCKET;
  sdk.init();
  assert.strictEqual(sdk.enabled(), false);
  assert.strictEqual(sdk.connected(), false);
  // the API stays usable and never throws
  const g = sdk.gauge('noop.g');
  g.set(1);
  sdk.counter('noop.c').inc();
  sdk.notifyError(new Error('ignored'));
  sdk.registerAction('noop', 'x', () => 1);
  sdk.flush();
  sdk.close();
});

test('hello, metrics, actions, errors, reconnect', async (t) => {
  const f = await startFake();
  t.after(() => { sdk.close(); return f.close(); });
  process.env.PMGO_NAME = 'svc';
  process.env.PMGO_ID = '3';
  process.env.PMGO_INSTANCE_ID = '1';

  sdk.gauge('app.value').set(42);
  sdk.counter('app.requests').add(3);
  const h = sdk.histogram('app.latency');
  for (let i = 1; i <= 10; i++) h.observe(i);
  sdk.meter('app.rate').mark(5);
  sdk.gauge('app.fn', () => 7);
  sdk.gauge('app.throws', () => { throw new Error('boom'); });
  sdk.counter('app.requests').add(-5); // ignored
  sdk.gauge('app.nan').set(NaN); // ignored
  sdk.registerAction('echo', 'Echo', [{ name: 'msg', type: 'string' }], (args) => ({ args }));
  sdk.registerAction('fail', 'Fails', () => { throw new Error('failed on purpose'); });
  sdk.registerAction('async', 'Async', async () => 'later');
  sdk.registerAction('big', 'Too big', () => 'x'.repeat(1 << 20));
  sdk.registerAction('slow', 'Never answers in time', (_a, { signal }) => new Promise((res) => signal.addEventListener('abort', () => res('aborted'))));

  sdk.init({ ...FAST, socket: f.path, actionTimeoutMs: 300 });
  assert.strictEqual(sdk.enabled(), true);
  await waitFor('connected metrics', () => f.of('metrics')[0]);

  const hello = f.lines[0];
  assert.strictEqual(hello.type, 'hello');
  assert.deepStrictEqual([hello.v, hello.name, hello.id, hello.instance, hello.language], [1, 'svc', 3, 1, 'node']);
  assert.strictEqual(hello.pid, process.pid);

  const m = f.of('metrics')[0];
  assert.strictEqual(m.values['app.value'], 42);
  assert.strictEqual(m.types['app.value'], 'gauge');
  assert.strictEqual(m.values['app.requests'], 3);
  assert.strictEqual(m.types['app.requests'], 'counter');
  assert.strictEqual(m.values['app.latency.count'], 10);
  assert.strictEqual(m.values['app.latency.p50'], 5);
  assert.strictEqual(m.values['app.latency.p95'], 10);
  assert.strictEqual(m.values['app.latency.mean'], 5.5);
  assert.strictEqual(m.types['app.latency.p99'], 'histogram');
  assert.ok(m.values['app.rate'] > 0);
  assert.strictEqual(m.types['app.rate'], 'meter');
  assert.strictEqual(m.values['app.fn'], 7);
  assert.ok(!('app.throws' in m.values));
  assert.strictEqual(m.values['app.nan'], 0); // NaN was ignored

  const reg = f.of('action_register')[0];
  assert.deepStrictEqual(reg.actions.find((a) => a.name === 'echo'), { name: 'echo', description: 'Echo', args: [{ name: 'msg', type: 'string' }] });

  const call = async (id, name, args) => {
    f.send({ type: 'action_call', id, name, args });
    return waitFor('result ' + id, () => f.of('action_result').find((r) => r.id === id));
  };
  assert.deepStrictEqual(await call('a1', 'echo', { msg: 'hi' }), { type: 'action_result', id: 'a1', ok: true, result: { args: { msg: 'hi' } } });
  assert.deepStrictEqual((await call('a2', 'fail', {})).error, 'failed on purpose');
  assert.strictEqual((await call('a3', 'nope', {})).error, 'unknown action "nope"');
  assert.strictEqual((await call('a4', 'async', {})).result, 'later');
  const big = await call('a5', 'big', {});
  assert.strictEqual(big.ok, false);
  assert.match(big.error, /larger than 1 MB/);
  const slow = await call('a6', 'slow', {});
  assert.strictEqual(slow.ok, false);
  assert.match(slow.error, /timed out/);

  sdk.notifyError(new TypeError('bad thing 42'), { fingerprint: 'fp', level: 'warning' });
  sdk.notifyError('plain string');
  const e = await waitFor('error', () => f.of('error')[0]);
  assert.strictEqual(e.message, 'TypeError: bad thing 42');
  assert.strictEqual(e.fingerprint, 'fp');
  assert.strictEqual(e.level, 'warning');
  assert.match(e.stack, /sdk\.test\.js/);
  await waitFor('second error', () => f.of('error')[1]);
  assert.strictEqual(f.of('error')[1].level, 'error');

  // late registration is re-sent (coalesced)
  sdk.registerAction('late', 'Late', () => 1);
  await waitFor('second action_register', () => f.of('action_register')[1]);
  assert.ok(f.of('action_register')[1].actions.some((a) => a.name === 'late'));

  // the daemon restarts: the client reconnects and repeats hello and metrics
  const before = f.of('hello').length;
  f.conns.forEach((c) => c.destroy());
  await waitFor('second hello', () => f.of('hello').length > before);
  await waitFor('metrics after reconnect', () => f.lines.slice(f.lines.lastIndexOf(f.of('hello').at(-1))).some((l) => l.type === 'metrics'));
});

test('a fatal forbidden notice backs off for the long delay', async (t) => {
  const f = await startFake();
  f.autoAck = false;
  f.onConn = (c) => { c.write(JSON.stringify({ type: 'notice', code: 'forbidden', message: 'no', fatal: true }) + '\n'); setTimeout(() => c.destroy(), 20); };
  t.after(() => { sdk.close(); return f.close(); });
  sdk.init({ ...FAST, socket: f.path, forbidDelayMs: 60000 });
  await waitFor('first hello', () => f.of('hello')[0]);
  await new Promise((r) => setTimeout(r, 600)); // many retries would have happened with the short backoff
  assert.strictEqual(f.of('hello').length, 1);
});

test('daemon absent: init is harmless and it connects when the daemon appears', async (t) => {
  const f0 = await startFake();
  const p = f0.path;
  await f0.stop();
  t.after(() => sdk.close());
  sdk.gauge('late.g').set(1);
  sdk.init({ ...FAST, socket: p });
  await new Promise((r) => setTimeout(r, 150));
  assert.strictEqual(sdk.connected(), false);
  const f = await startFake(p);
  t.after(() => f.close());
  await waitFor('hello after the daemon appears', () => f.of('hello')[0]);
  await waitFor('connected', () => sdk.connected());
});

test('slow daemon and error storm: the app is never blocked and queues stay bounded', async (t) => {
  const f = await startFake();
  f.paused = true; // reads nothing, answers nothing
  t.after(() => { sdk.close(); return f.close(); });
  sdk.init({ ...FAST, socket: f.path });
  await waitFor('connection', () => f.conns[0]);
  f.conns[0].pause();
  const start = Date.now();
  for (let i = 0; i < 20000; i++) sdk.notifyError(new Error('storm ' + i));
  for (let i = 0; i < 200; i++) { sdk.counter('c' + (i % 150)).inc(); sdk.flush(); }
  assert.ok(Date.now() - start < 30000);
  // resume: at most the queue bound reaches the daemon, not 20000 reports
  f.paused = false;
  f.conns[0].resume();
  await new Promise((r) => setTimeout(r, 1500));
  assert.ok(f.of('error').length <= 64 + 20, 'errors delivered: ' + f.of('error').length);
});

test('oversized report text is cut, metrics beyond 200 names are not sent', async (t) => {
  const f = await startFake();
  t.after(() => { sdk.close(); registry.clear(); return f.close(); });
  for (let i = 0; i < 300; i++) sdk.gauge('many.' + i).set(i);
  sdk.init({ ...FAST, socket: f.path });
  sdk.notifyError(new Error('m'.repeat(100000)));
  const e = await waitFor('error', () => f.of('error')[0]);
  assert.ok(e.message.length <= 8192);
  const m = await waitFor('metrics', () => f.of('metrics')[0]);
  assert.ok(Object.keys(m.values).length <= 200);
  assert.strictEqual(sdk.gauge('x'.repeat(200)).set(1), undefined); // invalid name: detached gauge
});

test('http middleware sends route statistics and a trace for a failed request', async (t) => {
  const f = await startFake();
  t.after(() => { sdk.close(); return f.close(); });
  sdk.configureTracing({ statsEveryMs: 100, flushEveryMs: 100, sampleRate: 0 });
  sdk.init({ ...FAST, socket: f.path });
  await waitFor('connected', () => sdk.connected());
  const server = http.createServer(sdk.wrapHandler((req, res) => {
    res.statusCode = req.url.startsWith('/boom') ? 500 : 200;
    res.end('x');
  }));
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  t.after(() => server.close());
  const get = (p) => new Promise((resolve) => http.get({ port: server.address().port, host: '127.0.0.1', path: p }, (r) => { r.resume(); r.on('end', resolve); }));
  await get('/users/123');
  await get('/users/456');
  await get('/boom');
  const stats = await waitFor('route_stats', () => {
    const all = f.of('route_stats').flatMap((s) => s.routes);
    return all.filter((r) => r.route === '/users/:id').reduce((n, r) => n + r.count, 0) === 2 ? all : null;
  });
  const boom = stats.find((r) => r.route === '/boom');
  assert.strictEqual(boom.errors, 1);
  assert.strictEqual(boom.method, 'GET');
  assert.ok(Object.keys(boom.buckets).length > 0 && boom.sum_us > 0 && boom.ts % 60000 === 0);
  const tr = await waitFor('trace', () => f.of('trace')[0]);
  assert.strictEqual(tr.route, '/boom');
  assert.strictEqual(tr.status, 500);
  assert.strictEqual(tr.trace_id.length, 32);
  assert.strictEqual(tr.spans[0].id, 1);
  assert.strictEqual(tr.spans[0].parent, 0);
  assert.strictEqual(f.of('trace').length, 1); // successful requests are not sampled at rate 0
});

test('runtime metrics', async (t) => {
  const f = await startFake();
  t.after(() => { sdk.close(); return f.close(); });
  sdk.init({ ...FAST, socket: f.path, runtimeMetrics: true });
  const m = await waitFor('metrics', () => f.of('metrics')[0]);
  for (const k of ['node.eventloop_lag_ms', 'node.heap_used', 'node.rss', 'node.gc_count']) assert.ok(k in m.values, k);
  assert.ok(m.values['node.heap_used'] > 0);
});

test('overhead of the hot path', () => {
  const c = sdk.counter('bench.c');
  const h = sdk.histogram('bench.h');
  const t0 = process.hrtime.bigint();
  for (let i = 0; i < 1e6; i++) { c.inc(); h.observe(i); }
  const ms = Number(process.hrtime.bigint() - t0) / 1e6;
  // generous bound for loaded CI runners; typical laptops need well under 100 ms
  assert.ok(ms < 20000, 'took ' + ms + ' ms');
});
