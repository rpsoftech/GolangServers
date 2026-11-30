'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { core } = require('./env.js');

test('fmtBytes picks the unit and rounds', () => {
  assert.equal(core.fmtBytes(0), '0 B');
  assert.equal(core.fmtBytes(undefined), '0 B');
  assert.equal(core.fmtBytes(1023), '1023 B');
  assert.equal(core.fmtBytes(1024), '1 KB');
  assert.equal(core.fmtBytes(1536), '2 KB');
  assert.equal(core.fmtBytes(2 ** 20), '1 MB');
  assert.equal(core.fmtBytes(5 * 2 ** 30), '5.0 GB');
});

test('fmtRate appends /s', () => assert.equal(core.fmtRate(2048), '2 KB/s'));

test('fmtDur switches units at minute, hour and two days', () => {
  const cases = [[0, '0s'], [59999, '59s'], [60000, '1m'], [3599000, '59m'], [3600000, '1h 0m'],
    [5400000, '1h 30m'], [172799000, '47h 59m'], [172800000, '2d'], [10 * 86400000, '10d']];
  for (const [ms, want] of cases) assert.equal(core.fmtDur(ms), want, `fmtDur(${ms})`);
});

test('level thresholds are 70 and 90 percent', () => {
  assert.equal(core.level(69.9), '');
  assert.equal(core.level(70), 'w');
  assert.equal(core.level(89.9), 'w');
  assert.equal(core.level(90), 'c');
});

test('statusCls maps the one status whose name is not a CSS class', () => {
  assert.equal(core.statusCls('waiting restart'), 'waiting');
  assert.equal(core.statusCls('online'), 'online');
});

test('router: most specific pattern wins, arguments are captured, "" is the fallback', () => {
  const hit = [];
  const page = name => (...args) => hit.push([name, args]);
  core.PAGES.length = 0;
  core.registerPage('server/:name', page('server'));
  core.registerPage('server/:name/proc/:proc', page('proc'));
  core.registerPage('', page('fallback'));

  const run = parts => { hit.length = 0; core.matchPage(parts).fn(...core.matchPage(parts).args); return hit[0]; };
  assert.deepEqual(run(['server', 'box', 'proc', 'web']), ['proc', ['box', 'web']]);
  assert.deepEqual(run(['server', 'box']), ['server', ['box']]);
  assert.deepEqual(run(['server', 'box', 'extra']), ['server', ['box']], 'a pattern matches a prefix of the path');
  assert.deepEqual(run(['server']), ['fallback', []], 'too short for the server pattern');
  assert.deepEqual(run(['nope']), ['fallback', []]);

  core.PAGES.length = 0;
  assert.equal(core.matchPage(['x']), null, 'no pages registered: no match');
});

// A scripted fetch: each call takes the next reply and records the request.
function scriptFetch(replies) {
  const calls = [];
  globalThis.fetch = async (path, init = {}) => {
    calls.push({ path, init });
    const r = replies.shift();
    const headers = new Map(Object.entries(r.headers || {}));
    const text = r.text !== undefined ? r.text : JSON.stringify(r.json === undefined ? {} : r.json);
    return { status: r.status, ok: r.status < 400, statusText: '', headers: { get: k => headers.get(k) || null },
      text: async () => text, json: async () => JSON.parse(text), clone() { return this; } };
  };
  return calls;
}

test('api: state-changing calls send the CSRF token, reads and login do not', async () => {
  globalThis.showLogin = () => {};
  const calls = scriptFetch([
    { status: 200, json: [] },                       // GET /api/servers
    { status: 200, json: { token: 'tok1' } },        // GET /api/csrf
    { status: 200, json: { ok: 1 } },                // POST /api/issues/status
    { status: 200, json: { ok: 1 } },                // POST /api/issues/status again: token is cached
    { status: 200, json: {} },                       // POST /api/login
  ]);
  await core.api('/api/servers');
  assert.equal(calls[0].init.headers, undefined);
  await core.api('/api/issues/status', { method: 'POST', body: { a: 1 } });
  assert.equal(calls[1].path, '/api/csrf');
  assert.equal(calls[2].init.headers['X-CSRF-Token'], 'tok1');
  assert.equal(calls[2].init.headers['Content-Type'], 'application/json');
  await core.api('/api/issues/status', { method: 'POST', body: { a: 2 } });
  assert.equal(calls.length, 4, 'the token is fetched once');
  await core.api('/api/login', { method: 'POST', body: { username: 'a', password: 'b' } });
  assert.equal(calls[4].init.headers['X-CSRF-Token'], undefined);
});

test('api: a rejected CSRF token is refreshed and the call retried once', async () => {
  globalThis.showLogin = () => {};
  const calls = scriptFetch([
    { status: 200, json: { token: 'fresh' } },       // token is null after the login above
    { status: 403, text: '{"error":"csrf token missing or wrong: reload the page"}' },
    { status: 200, json: { token: 'newer' } },
    { status: 200, json: { ok: 1 } },
  ]);
  const out = await core.api('/api/issues/status', { method: 'POST', body: {} });
  assert.deepEqual(out, { ok: 1 });
  assert.equal(calls[3].init.headers['X-CSRF-Token'], 'newer');
});

test('api: 429 reports Retry-After', async () => {
  scriptFetch([{ status: 429, headers: { 'Retry-After': '7' }, text: '{"error":"x"}' }]);
  await assert.rejects(core.api('/api/servers'), /retry in 7 s/);
});
