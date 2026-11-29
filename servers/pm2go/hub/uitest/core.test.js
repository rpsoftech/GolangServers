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
