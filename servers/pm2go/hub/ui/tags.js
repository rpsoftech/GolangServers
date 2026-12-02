'use strict';
// Server tags and groups: pure helpers (unit tested in hub/uitest), filter bar, tag editor.
// Data comes from GET /api/tags: [{ server, group, tags }]. Write access: operator.

const NO_GROUP = '';
const TAG_RE = /^[a-z0-9][a-z0-9._:/-]{0,31}$/;

// parseTagInput turns "Prod, eu db" into ["prod", "eu", "db"] (lower case, unique, order kept).
function parseTagInput(text) {
  const out = [];
  for (const t of String(text || '').toLowerCase().split(/[\s,]+/)) if (t && !out.includes(t)) out.push(t);
  return out;
}
const badTag = list => list.find(t => !TAG_RE.test(t));

// labelMap indexes the API list by server name.
function labelMap(list) {
  const m = {};
  for (const l of list || []) m[l.server] = { group: l.group || NO_GROUP, tags: l.tags || [] };
  return m;
}
const labelOf = (labels, name) => labels[name] || { group: NO_GROUP, tags: [] };

function allTags(labels) {
  const set = new Set();
  for (const l of Object.values(labels)) for (const t of l.tags) set.add(t);
  return [...set].sort();
}
function allGroups(labels) {
  return [...new Set(Object.values(labels).map(l => l.group).filter(Boolean))].sort((a, b) => a.localeCompare(b));
}

// view state lives in the URL hash: #/?q=text&tag=prod,eu&group=EU
function parseView(params) {
  return { q: params.get('q') || '', tags: (params.get('tag') || '').split(',').filter(Boolean), group: params.get('group') || '' };
}
function viewQuery(v) {
  const p = new URLSearchParams();
  if (v.q) p.set('q', v.q);
  if (v.tags && v.tags.length) p.set('tag', v.tags.join(','));
  if (v.group) p.set('group', v.group);
  return p.toString();
}
// setHashQuery rewrites the query part of the hash without a route change (no redraw, no history entry).
function setHashQuery(query) {
  const path = location.hash.split('?')[0] || '#/';
  history.replaceState(null, '', path + (query ? '?' + query : ''));
}

// filterServers keeps servers that match the text (name, host name, group, tags), carry every selected tag and are in the group.
function filterServers(servers, labels, view) {
  const q = (view.q || '').trim().toLowerCase();
  return servers.filter(s => {
    const l = labelOf(labels, s.name);
    if (view.group && l.group !== view.group) return false;
    if ((view.tags || []).some(t => !l.tags.includes(t))) return false;
    if (!q) return true;
    const hay = [s.name, s.hostname, l.group, ...l.tags].join(' ').toLowerCase();
    return q.split(/\s+/).every(w => hay.includes(w));
  });
}

// groupServers returns [{ name, servers }] in group name order; servers without a group come last under ''.
function groupServers(servers, labels) {
  const by = new Map();
  for (const s of servers) {
    const g = labelOf(labels, s.name).group;
    if (!by.has(g)) by.set(g, []);
    by.get(g).push(s);
  }
  return [...by.entries()].sort((a, b) => a[0] === NO_GROUP ? 1 : b[0] === NO_GROUP ? -1 : a[0].localeCompare(b[0])).map(([name, list]) => ({ name, servers: list }));
}

// ---------- DOM ----------
async function fetchLabels() {
  try { return labelMap(await api('/api/tags')); } catch (e) { if (e.message === 'unauthorized') throw e; return {}; }
}
function tagChips(label, onPick) {
  const l = label || { group: NO_GROUP, tags: [] };
  const kids = l.tags.map(t => onPick ? h('button', { class: 'tag', title: 'Filter by this tag', on: { click: ev => { ev.stopPropagation(); onPick(t); } } }, t) : h('span', { class: 'tag' }, t));
  return h('div', { class: 'tags' }, l.group ? h('span', { class: 'tag grp', title: 'Group' }, l.group) : null, kids);
}

// tagEditor edits the group and tags of one server (operator). done(labels) runs after a save.
function tagEditor(server, label, done) {
  const group = h('input', { value: label.group, maxlength: 40, placeholder: 'Group, for example EU', 'aria-label': 'Group' });
  const tags = h('input', { value: label.tags.join(' '), placeholder: 'Tags, separated by spaces: prod eu db', 'aria-label': 'Tags' });
  const msg = h('span', { class: 'sub', style: 'margin:0' });
  const save = async () => {
    const list = parseTagInput(tags.value), bad = badTag(list);
    if (bad) { msg.textContent = `Bad tag "${bad}": use a-z 0-9 . _ : / - (1 to 32 characters)`; return; }
    try {
      const r = await api(`/api/servers/${encodeURIComponent(server)}/tags`, { method: 'PUT', body: { group: group.value.trim(), tags: list } });
      toast('Tags saved'); done({ group: r.group || NO_GROUP, tags: r.tags || [] });
    } catch (e) { msg.textContent = e.message; }
  };
  const submit = ev => { if (ev.key === 'Enter') save(); };
  group.addEventListener('keydown', submit); tags.addEventListener('keydown', submit);
  return h('div', { class: 'row', style: 'margin:8px 0' }, group, tags, h('button', { class: 'primary sm', on: { click: save } }, 'Save'),
    h('button', { class: 'sm', on: { click: () => done(null) } }, 'Cancel'), msg);
}

// tagFilterBar draws the group select and tag chips; change(view) runs on every click. Returns { el, update(labels, view) }.
function tagFilterBar(change) {
  const el = h('div', { class: 'chips' });
  function update(labels, view) {
    const groups = allGroups(labels), tags = allTags(labels);
    const kids = [];
    if (groups.length) kids.push(h('select', { 'aria-label': 'Group', on: { change: ev => change({ ...view, group: ev.target.value }) } },
      h('option', { value: '' }, 'All groups'), groups.map(g => h('option', { value: g, selected: g === view.group }, g))));
    for (const t of tags) kids.push(h('button', { class: 'tag' + (view.tags.includes(t) ? ' on' : ''), 'aria-pressed': String(view.tags.includes(t)),
      on: { click: () => change({ ...view, tags: view.tags.includes(t) ? view.tags.filter(x => x !== t) : [...view.tags, t] }) } }, t));
    if (view.tags.length || view.group) kids.push(h('button', { class: 'sm', on: { click: () => change({ ...view, tags: [], group: '' }) } }, 'Clear filters'));
    el.replaceChildren(...kids);
  }
  return { el, update };
}

if (typeof module !== 'undefined' && module.exports) module.exports = { parseTagInput, badTag, labelMap, labelOf, allTags, allGroups, parseView, viewQuery, filterServers, groupServers, NO_GROUP };
