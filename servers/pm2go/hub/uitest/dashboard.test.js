'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { ui } = require('./env.js');
const tags = ui('tags.js');
const search = ui('search.js');
const theme = ui('theme.js');
const core = ui('core.js');
const pt = ui('proc-table.js');

// ---------- tags and groups ----------
const servers = [
  { name: 'web-1', hostname: 'ams-web-1' }, { name: 'web-2', hostname: 'fra-web-2' },
  { name: 'db-1', hostname: 'ams-db-1' }, { name: 'lab', hostname: 'laptop' },
];
const labels = tags.labelMap([
  { server: 'web-1', group: 'EU', tags: ['prod', 'eu', 'web'] },
  { server: 'web-2', group: 'EU', tags: ['staging', 'web'] },
  { server: 'db-1', group: 'US', tags: ['prod', 'db'] },
]);

test('parseTagInput lowercases, splits on spaces and commas, drops duplicates', () => {
  assert.deepEqual(tags.parseTagInput(' Prod, eu  db,prod '), ['prod', 'eu', 'db']);
  assert.deepEqual(tags.parseTagInput(''), []);
  assert.deepEqual(tags.parseTagInput(null), []);
});

test('badTag finds the first tag the hub would refuse', () => {
  assert.equal(tags.badTag(['ok', 'a.b-c_d:e/f', 'x']), undefined);
  assert.equal(tags.badTag(['ok', '-no']), '-no');
  assert.equal(tags.badTag(['a'.repeat(33)]), 'a'.repeat(33));
  assert.equal(tags.badTag(['<b>']), '<b>');
});

test('allTags and allGroups are sorted and unique', () => {
  assert.deepEqual(tags.allTags(labels), ['db', 'eu', 'prod', 'staging', 'web']);
  assert.deepEqual(tags.allGroups(labels), ['EU', 'US']);
});

test('filterServers: text, tags (all must match) and group', () => {
  const names = v => tags.filterServers(servers, labels, { q: '', tags: [], group: '', ...v }).map(s => s.name);
  assert.deepEqual(names({}), ['web-1', 'web-2', 'db-1', 'lab']);
  assert.deepEqual(names({ tags: ['prod'] }), ['web-1', 'db-1']);
  assert.deepEqual(names({ tags: ['prod', 'web'] }), ['web-1']);
  assert.deepEqual(names({ group: 'EU' }), ['web-1', 'web-2']);
  assert.deepEqual(names({ q: 'ams' }), ['web-1', 'db-1'], 'matches the host name');
  assert.deepEqual(names({ q: 'WEB staging' }), ['web-2'], 'every word must match, case-insensitive');
  assert.deepEqual(names({ q: 'us' }), ['db-1'], 'matches the group');
  assert.deepEqual(names({ q: 'nothing' }), []);
});

test('groupServers puts servers without a group last', () => {
  const g = tags.groupServers(servers, labels);
  assert.deepEqual(g.map(x => x.name), ['EU', 'US', '']);
  assert.deepEqual(g[0].servers.map(s => s.name), ['web-1', 'web-2']);
  assert.deepEqual(g[2].servers.map(s => s.name), ['lab']);
});

test('view state round trips through the hash query', () => {
  const v = { q: 'web 1', tags: ['prod', 'eu'], group: 'EU' };
  const q = tags.viewQuery(v);
  assert.equal(q, 'q=web+1&tag=prod%2Ceu&group=EU');
  assert.deepEqual(tags.parseView(new URLSearchParams(q)), v);
  assert.equal(tags.viewQuery({ q: '', tags: [], group: '' }), '');
  assert.deepEqual(tags.parseView(new URLSearchParams('')), { q: '', tags: [], group: '' });
});

// ---------- search ----------
test('buildSearchItems makes server, process and issue entries with deep links', () => {
  const items = search.buildSearchItems({
    servers: [{ name: 'web 1', hostname: 'h1' }], labels: { 'web 1': { group: 'EU', tags: ['prod'] } },
    procs: { 'web 1': [{ name: 'api', status: 'online', namespace: 'shop' }, { name: 'api', status: 'online' }, { name: 'worker', status: 'errored' }] },
    issues: [{ server: 'web 1', name: 'api', sample: 'TypeError: x is undefined', fingerprint: 'fp1' }],
  });
  assert.equal(items.filter(i => i.kind === 'Process').length, 2, 'instances of one app count once');
  assert.equal(items[0].href, '#/server/web%201');
  assert.equal(items.find(i => i.text === 'worker').href, '#/server/web%201/proc/worker');
  const issue = items.find(i => i.kind === 'Issue');
  assert.match(issue.href, /^#\/logs\?server=web\+1&proc=api&fp=fp1&range=all$/);
});

test('searchMatch ranks prefix matches first and limits each kind', () => {
  const items = [
    { kind: 'Server', text: 'api-gateway', extra: '' }, { kind: 'Server', text: 'old-api', extra: '' }, { kind: 'Server', text: 'db', extra: 'api tag' },
    { kind: 'Process', text: 'api', extra: 'web' }, { kind: 'Issue', text: 'api crashed', extra: 'web api' },
  ];
  const r = search.searchMatch(items, 'API');
  assert.deepEqual(r.Server.map(i => i.text), ['api-gateway', 'old-api', 'db']);
  assert.equal(r.Process.length, 1);
  assert.equal(r.Issue.length, 1);
  assert.deepEqual(search.searchMatch(items, '   '), { Server: [], Process: [], Issue: [] });
  assert.equal(search.searchMatch(items, 'api', 1).Server.length, 1);
  assert.deepEqual(search.searchMatch(items, 'api tag').Server.map(i => i.text), ['db'], 'all words must match');
});

test('shortcuts do not fire while typing', () => {
  const key = (k, extra = {}) => ({ key: k, ...extra });
  assert.equal(search.shortcutAction(key('/'), false), 'search');
  assert.equal(search.shortcutAction(key('/'), true), '');
  assert.equal(search.shortcutAction(key('?'), false), 'help');
  assert.equal(search.shortcutAction(key('t'), false), 'theme');
  assert.equal(search.shortcutAction(key('t', { ctrlKey: true }), false), '');
  assert.equal(search.shortcutAction(key('Escape'), true), 'escape');
  assert.equal(search.shortcutAction(key('x'), false), '');
  assert.equal(search.isTypingTarget({ tagName: 'INPUT' }), true);
  assert.equal(search.isTypingTarget({ tagName: 'DIV', isContentEditable: true }), true);
  assert.equal(search.isTypingTarget({ tagName: 'BUTTON' }), false);
  assert.equal(search.isTypingTarget(null), false);
});

// ---------- process filter ----------
test('procMatches needs every word in name, namespace, status, health or revision', () => {
  const p = { name: 'api', namespace: 'shop', status: 'online', health: 'healthy', git: { revision: 'ABC123', branch: 'main' } };
  assert.equal(pt.procMatches(p, pt.procWords('')), true);
  assert.equal(pt.procMatches(p, pt.procWords('API shop')), true);
  assert.equal(pt.procMatches(p, pt.procWords('abc1 main')), true);
  assert.equal(pt.procMatches(p, pt.procWords('errored')), false);
  assert.equal(pt.procMatches({ name: 'x' }, pt.procWords('x')), true);
});

// ---------- theme ----------
test('nextTheme cycles system, light, dark', () => {
  assert.deepEqual(['system', 'light', 'dark'].map(theme.nextTheme), ['light', 'dark', 'system']);
  assert.equal(theme.nextTheme('bogus'), 'system');
});

test('theme choice is stored in localStorage and survives a broken storage', () => {
  const store = {};
  globalThis.localStorage = { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = v; }, removeItem: k => { delete store[k]; } };
  const attrs = {};
  globalThis.document.documentElement = { setAttribute: (k, v) => { attrs[k] = v; }, removeAttribute: k => { delete attrs[k]; } };
  try {
    assert.equal(theme.storedTheme(), 'system');
    theme.setTheme('dark');
    assert.equal(store['pm2go-theme'], 'dark');
    assert.equal(attrs['data-theme'], 'dark');
    assert.equal(theme.storedTheme(), 'dark');
    theme.setTheme('system');
    assert.equal('pm2go-theme' in store, false);
    assert.equal('data-theme' in attrs, false);
    store['pm2go-theme'] = 'neon';
    assert.equal(theme.storedTheme(), 'system', 'an unknown value is ignored');
    globalThis.localStorage = { getItem() { throw new Error('blocked'); }, setItem() { throw new Error('blocked'); }, removeItem() { throw new Error('blocked'); } };
    assert.equal(theme.storedTheme(), 'system');
    theme.setTheme('light'); // must not throw
    assert.equal(attrs['data-theme'], 'light');
  } finally {
    delete globalThis.localStorage;
    delete globalThis.document.documentElement;
  }
});

test('readCssVar falls back without a browser', () => {
  assert.equal(theme.readCssVar('--x', 'fallback'), 'fallback');
});

// ---------- CSV links ----------
test('csvHref keeps the filters, drops empty ones and adds format=csv', () => {
  assert.equal(core.csvHref('/api/audit', { user: 'bob', action: '', failed: true }), '/api/audit?user=bob&failed=1&format=csv');
  assert.equal(core.csvHref('/api/issues', { status: '' }), '/api/issues?format=csv');
  assert.equal(core.csvHref('/api/servers/a%20b/metrics', { range: '1h', series: 'procs' }), '/api/servers/a%20b/metrics?range=1h&series=procs&format=csv');
});

// ---------- colours: WCAG AA for text, light and dark ----------
const css = fs.readFileSync(path.join(__dirname, '..', 'ui', 'style.css'), 'utf8');
function vars(block) {
  const out = {};
  for (const m of block.matchAll(/--([a-z0-9-]+):\s*([^;}]+)/g)) out[m[1]] = m[2].trim();
  return out;
}
const dark = vars(css.match(/^:root\{([^}]*)\}/m)[1]);
const light = vars(css.match(/:root\[data-theme=light\]\{([^}]*)\}/)[1]);
const lightMedia = vars(css.match(/@media \(prefers-color-scheme:light\)\{:root:not\(\[data-theme\]\)\{([^}]*)\}/)[1]);
const darkAttr = vars(css.match(/:root\[data-theme=dark\]\{([^}]*)\}/)[1]);
const lum = hex => {
  const n = parseInt(hex.slice(1), 16), ch = [(n >> 16) & 255, (n >> 8) & 255, n & 255].map(v => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; });
  return 0.2126 * ch[0] + 0.7152 * ch[1] + 0.0722 * ch[2];
};
const ratio = (a, b) => { const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05); };

test('the system light block, the light attribute block and the dark blocks agree', () => {
  assert.deepEqual(lightMedia, light, 'prefers-color-scheme light block must equal [data-theme=light]');
  const { mono, ...darkRest } = dark;
  assert.deepEqual(darkAttr, darkRest, '[data-theme=dark] must equal the default dark block');
  for (const k of Object.keys(light)) assert.ok(k in dark || k === 'mono', `--${k} is defined for light but not for dark`);
  for (const k of Object.keys(dark)) if (k !== 'mono') assert.ok(k in light, `--${k} is defined for dark but not for light`);
});

for (const [name, v] of [['dark', dark], ['light', light]]) {
  test(`${name} theme: text colours reach contrast 4.5:1 (WCAG AA)`, () => {
    const pairs = [];
    for (const fg of ['text', 'dim']) for (const bg of ['bg', 'panel', 'panel2']) pairs.push([fg, bg]);
    for (const fg of ['accent', 'ok', 'warn', 'crit', 'info']) for (const bg of ['bg', 'panel', 'panel2']) pairs.push([fg, bg]);
    for (const fg of ['err', 'ts', 'src', 'dim']) pairs.push([fg, 'code']);
    for (const fg of ['text']) pairs.push([fg, 'pick'], [fg, 'hover']);
    pairs.push(['marktx', 'markbg']);
    const bad = [];
    for (const [fg, bg] of pairs) if (ratio(v[fg], v[bg]) < 4.5) bad.push(`${fg} on ${bg}: ${ratio(v[fg], v[bg]).toFixed(2)}`);
    for (const bg of ['accent-bg', 'sev-crit', 'sev-info']) if (ratio('#ffffff', v[bg]) < 4.5) bad.push(`white on ${bg}: ${ratio('#ffffff', v[bg]).toFixed(2)}`);
    if (ratio('#1a1200', '#d29922') < 4.5) bad.push('badge text on the warning fill');
    assert.deepEqual(bad, []);
  });
  test(`${name} theme: chart colours are visible on the panel (3:1)`, () => {
    const bad = ['c-blue', 'c-green', 'c-amber', 'c-red', 'c-purple'].filter(c => ratio(v[c], v.panel) < 3);
    assert.deepEqual(bad, []);
  });
}

test('the stylesheet has no hard-coded colours outside the variable blocks, except the few fixed ones', () => {
  const body = css.split('\n').slice(4).join('\n'); // drop the four variable lines
  const found = [...new Set(body.match(/#[0-9a-fA-F]{3,8}\b/g) || [])].sort();
  assert.deepEqual(found, ['#111', '#1a1200', '#d29922', '#fff'], 'use a CSS variable for any other colour');
});

test('every script in index.html exists and the page needs no inline script', () => {
  const html = fs.readFileSync(path.join(__dirname, '..', 'ui', 'index.html'), 'utf8');
  assert.ok(!/<script(?![^>]*\bsrc=)[^>]*>/.test(html), 'inline script found');
  assert.ok(!/\son[a-z]+=/i.test(html), 'inline event handler found');
  for (const m of html.matchAll(/<script src="([^"]+)"/g)) assert.ok(fs.existsSync(path.join(__dirname, '..', 'ui', m[1])), m[1]);
  assert.ok(html.indexOf('theme.js') < html.indexOf('core.js'), 'theme.js loads first so the theme is set before the first paint');
});

test('no UI file puts data into innerHTML', () => {
  const dir = path.join(__dirname, '..', 'ui');
  for (const f of fs.readdirSync(dir).filter(x => x.endsWith('.js'))) {
    const src = fs.readFileSync(path.join(dir, f), 'utf8');
    assert.ok(!/\.innerHTML\s*[+]?=|insertAdjacentHTML|document\.write\(/.test(src), `${f} writes HTML`);
  }
});
