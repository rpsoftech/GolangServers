'use strict';
// Deployment tracking helpers: revision chip, deploy markers for charts, deployments table.
const RANGE_MS = { '15m': 9e5, '1h': 36e5, '6h': 216e5, '24h': 864e5, '7d': 6048e5 };
const shortRev = r => (r || '').slice(0, 7);

// gitChip is the short revision plus branch, with the details in the tooltip. Nothing when git is unknown.
function gitChip(g) {
  if (!g || !g.revision) return h('span', { class: 'sub' }, '–');
  const tip = [g.revision, g.subject, g.author && 'by ' + g.author, g.committed_at && 'committed ' + dt(g.committed_at),
    g.remote, g.dirty && 'uncommitted changes in tracked files'].filter(Boolean).join('\n');
  return h('span', { class: 'chip', title: tip }, h('b', { class: 'mono' }, shortRev(g.revision)),
    g.branch ? h('span', {}, g.branch) : null, g.dirty ? h('span', { class: 'dirty' }, 'dirty') : null);
}

// deployMarks turns deployments into lineChart marks.
const deployMarks = list => (list || []).map(d => ({ t: d.ts, label: `${shortRev(d.revision)} ${d.name}${d.subject ? ': ' + d.subject : ''}\n${dt(d.ts)}${d.author ? ' · ' + d.author : ''}` }));

// fetchDeployments loads deployments for a server (optionally one process) inside a chart range.
async function fetchDeployments(server, range, name) {
  const q = new URLSearchParams({ server, since: String(Date.now() - (RANGE_MS[range] || RANGE_MS['1h'])), limit: '200' });
  if (name) q.set('name', name);
  try { return await api('/api/deployments?' + q); } catch (e) { return []; }
}

function deploymentsTable(list, { showName = true } = {}) {
  if (!list.length) return h('div', { class: 'empty card' }, 'No deployments recorded yet. A deployment is logged when a process starts running a different git revision.');
  return h('div', { class: 'tablewrap' }, h('table', {},
    h('tr', {}, ['Time', showName ? 'Process' : null, 'Revision', 'Branch', 'Subject', 'Author', 'Previous'].filter(Boolean).map(x => h('th', {}, x))),
    list.map(d => h('tr', {}, h('td', {}, dt(d.ts)), showName ? h('td', {}, h('a', { href: `#/server/${encodeURIComponent(d.server)}/proc/${encodeURIComponent(d.name)}` }, d.name)) : null,
      h('td', { class: 'mono' }, shortRev(d.revision), d.dirty ? h('span', { class: 'dirty' }, ' dirty') : null), h('td', {}, d.branch || ''), h('td', {}, d.subject || ''),
      h('td', {}, d.author || ''), h('td', { class: 'mono' }, shortRev(d.prev_revision))))));
}
if (typeof module !== 'undefined' && module.exports) module.exports = { shortRev, deployMarks };
