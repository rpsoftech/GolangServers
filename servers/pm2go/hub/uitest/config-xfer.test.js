'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { ui } = require('./env.js');
const { planLine, planCounts, errorLine } = ui('config-xfer.js');

test('diff lines show the action, the item and the changed fields', () => {
  assert.strictEqual(planLine({ action: 'add', section: 'rules', key: 'cpu' }), '+ rules cpu');
  assert.strictEqual(planLine({ action: 'update', section: 'channels', key: 'slack-1', fields: ['name', 'url'] }), '~ channels slack-1 (name, url)');
  assert.strictEqual(planLine({ action: 'remove', section: 'labels', key: 'web1', fields: [] }), '- labels web1');
});

test('counts are listed per section in a stable order', () => {
  const out = planCounts({ counts: { rules: { add: 1, same: 4 }, channels: { update: 2 } } });
  assert.deepStrictEqual(out, ['channels: 0 added, 2 changed, 0 removed, 0 unchanged', 'rules: 1 added, 0 changed, 0 removed, 4 unchanged']);
  assert.deepStrictEqual(planCounts({}), []);
});

test('errors carry the path and the line when known', () => {
  assert.strictEqual(errorLine({ path: 'rules[2].level', line: 31, message: 'bad' }), 'rules[2].level (line 31): bad');
  assert.strictEqual(errorLine({ message: 'the file is empty' }), 'file: the file is empty');
});
