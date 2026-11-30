'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { ui } = require('./env.js');
const upd = ui('page-updates.js');

// the env stub builds plain nodes {tag, attrs, kids}; flatten them to their text
const text = n => (n == null ? '' : typeof n !== 'object' ? String(n) : n.kids.map(text).join(' '));

test('versionChip shows a skew badge for an older agent protocol', () => {
  const chip = upd.versionChip({ version: '3', skew: 'older', skew_text: 'agent protocol 1 is older than the hub minimum 2' });
  assert.match(text(chip), /protocol outdated/);
  assert.match(text(chip), /v3/);
});

test('versionChip flags an agent newer than the hub', () => {
  assert.match(text(upd.versionChip({ version: '9', skew: 'newer' })), /agent newer than hub/);
});

test('versionChip shows no skew badge for a compatible agent and nothing without data', () => {
  assert.doesNotMatch(text(upd.versionChip({ version: '9' })), /protocol|newer than hub/);
  assert.equal(upd.versionChip({}), null);
});
