'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { ui } = require('./env.js');
const { statusPageBody, statusChoices, statusItemText } = ui('status-page.js');

test('body trims text and keeps only the fields of each kind', () => {
  const b = statusPageBody({ enabled: 1, title: ' Acme ', incident: ' down soon \n', items: [
    { kind: 'process', server: 's1', name: 'web', group: 'x', label: ' Website ' },
    { kind: 'group', server: 's1', name: 'web', group: 'prod', label: 'Prod' }] });
  assert.strictEqual(b.enabled, true);
  assert.strictEqual(b.title, 'Acme');
  assert.strictEqual(b.incident, 'down soon');
  assert.deepStrictEqual(b.items[0], { kind: 'process', server: 's1', name: 'web', group: undefined, label: 'Website' });
  assert.deepStrictEqual(b.items[1], { kind: 'group', server: undefined, name: undefined, group: 'prod', label: 'Prod' });
});

test('empty form means disabled with no items', () => {
  assert.deepStrictEqual(statusPageBody({}), { enabled: false, title: '', incident: '', items: [] });
});

test('choices list processes once per server and each group once', () => {
  const c = statusChoices([{ name: 'b', snapshot: { processes: [{ name: 'x' }, { name: 'x' }, { name: 'a' }] } }, { name: 'c' }],
    [{ server: 'b', group: 'prod' }, { server: 'c', group: 'prod' }, { server: 'd', group: '' }]);
  assert.deepStrictEqual(c.map(i => i.text), ['b / a', 'b / x', 'Group: prod']);
  assert.strictEqual(statusItemText(c[2]), 'Group prod');
  assert.strictEqual(statusItemText(c[0]), 'b / a');
});
