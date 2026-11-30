'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { ui } = require('./env.js');
const { ssoErrorText, parseRoleMap, formatRoleMap, splitList } = ui('sso.js');

test('role map text round trips and rejects bad lines', () => {
  const m = parseRoleMap('admins = admin\n\n  ops=operator \nweird = name = viewer');
  assert.deepStrictEqual(m, { admins: 'admin', ops: 'operator', 'weird = name': 'viewer' });
  assert.strictEqual(formatRoleMap({ a: 'viewer', b: 'admin' }), 'a = viewer\nb = admin');
  assert.throws(() => parseRoleMap('no equals sign'), /group = role/);
  assert.throws(() => parseRoleMap('= admin'), /group = role/);
});

test('lists split on lines and commas', () => {
  assert.deepStrictEqual(splitList('a.com, b.com\n\n c.com '), ['a.com', 'b.com', 'c.com']);
});

test('every error code has a message, unknown codes are generic and never echoed', () => {
  assert.match(ssoErrorText('unverified'), /not verified/);
  assert.strictEqual(ssoErrorText('<script>'), 'Single sign-on failed.');
  assert.strictEqual(ssoErrorText('constructor'), 'Single sign-on failed.');
});
