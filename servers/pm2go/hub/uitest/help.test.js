'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { ui } = require('./env.js');
const { HELP_URL, HELP_RUNBOOK_URL, helpLink } = ui('help.js');

test('help link opens the operator guide on GitHub in a new tab without opener', () => {
  const a = helpLink();
  assert.strictEqual(a.tag, 'a');
  assert.strictEqual(a.attrs.href, HELP_URL);
  assert.match(HELP_URL, /^https:\/\/github\.com\/.+\/pm2go-operator-guide\.md$/);
  assert.match(HELP_RUNBOOK_URL, /pm2go-runbook\.md$/);
  assert.strictEqual(a.attrs.target, '_blank');
  assert.match(a.attrs.rel, /noopener/);
  assert.match(a.attrs.title, /runbook/i);
  assert.strictEqual(a.textContent, 'Help');
});
