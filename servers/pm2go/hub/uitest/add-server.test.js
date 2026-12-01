'use strict';
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const { ui } = require('./env.js');
const { addServerBody, ADD_MACHINE_RE } = ui('add-server.js');

test('addServerBody accepts a host name and rejects shell characters', () => {
  assert.deepStrictEqual(addServerBody(' web-1 ', '30', true), { body: { machine: 'web-1', expires_days: 30, sudo: true } });
  assert.deepStrictEqual(addServerBody('db.eu_2', '', false).body, { machine: 'db.eu_2', expires_days: 0, sudo: false });
  for (const bad of ['', 'a b', "a';id;'", '-x', '.x', 'a/b', 'x'.repeat(64), '$(id)', 'a\nb']) assert.ok(addServerBody(bad, 0, true).error, JSON.stringify(bad));
  for (const d of ['-1', '3651', '1.5', 'abc']) assert.ok(addServerBody('ok', d, true).error, d);
});

test('machine pattern matches the hub (api_install.go)', () => {
  const go = fs.readFileSync(path.join(__dirname, '..', 'api_install.go'), 'utf8');
  assert.ok(go.includes('`' + ADD_MACHINE_RE.source + '`'), 'regexp differs between add-server.js and api_install.go');
});

test('the dialog never writes data with innerHTML and the key is not stored', () => {
  const src = fs.readFileSync(path.join(__dirname, '..', 'ui', 'add-server.js'), 'utf8');
  assert.ok(!/innerHTML|insertAdjacentHTML|document\.write|localStorage|sessionStorage/.test(src));
});
