'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { ui, core } = require('./env.js');
globalThis.statusCls = core.statusCls || (s => 'st-' + s);
const { osName, osBadge, isMonitor, procStatusText, procStatusCls, monitorNote } = ui('host-os.js');
const { addServerBody } = ui('add-server.js');

test('osName and osBadge: Linux is the default and has no badge', () => {
  assert.strictEqual(osName('windows'), 'Windows');
  assert.strictEqual(osName('darwin'), 'macOS');
  assert.strictEqual(osName('plan9'), 'plan9');
  assert.strictEqual(osName(undefined), '');
  assert.strictEqual(osBadge('linux'), null);
  assert.strictEqual(osBadge(''), null);
  assert.deepStrictEqual(osBadge('windows'), { badge: 'Windows', cls: 'os' });
});

test('an offline monitor-only entry reads offline, a normal errored process still reads errored', () => {
  const off = { monitor: 'process', status: 'errored' };
  assert.ok(isMonitor(off));
  assert.ok(!isMonitor({ status: 'online' }) && !isMonitor(null));
  assert.strictEqual(procStatusText(off), 'offline');
  assert.strictEqual(procStatusCls(off), 'errored');
  assert.strictEqual(procStatusText({ monitor: 'process', status: 'online' }), 'online');
  assert.strictEqual(procStatusText({ status: 'errored' }), 'errored');
  assert.strictEqual(procStatusCls({ status: 'online' }), globalThis.statusCls('online'));
});

test('monitorNote names the kind and the reason it is offline', () => {
  assert.strictEqual(monitorNote({ status: 'online' }), '');
  assert.strictEqual(monitorNote({ monitor: 'process', status: 'online', monitor_detail: 'x' }), 'monitor-only');
  assert.strictEqual(monitorNote({ monitor: 'service', status: 'online' }), 'Windows service');
  assert.strictEqual(monitorNote({ monitor: 'process', status: 'errored', monitor_detail: 'no process matches' }), 'monitor-only: no process matches');
});

test('addServerBody sends os only for Windows', () => {
  assert.deepStrictEqual(addServerBody('win-1', 0, false, 'windows').body, { machine: 'win-1', expires_days: 0, sudo: false, os: 'windows' });
  assert.ok(!('os' in addServerBody('web-1', 0, false, 'linux').body));
  assert.ok(!('os' in addServerBody('web-1', 0, false).body));
});
