'use strict';
// Global search (servers, processes, open issues) and keyboard shortcuts.
// The index is built in the browser from the same API routes the pages use, so a viewer finds exactly what the viewer may see.
// Pure helpers (buildSearchItems, searchMatch, isTypingTarget) are unit tested in hub/uitest.
const SEARCH_TTL_MS = 15000, SEARCH_PER_KIND = 6, SEARCH_MAX_SERVERS = 40;
const SEARCH_KINDS = ['Server', 'Process', 'Issue'];

const clipText = (s, n) => { s = String(s || ''); return s.length > n ? s.slice(0, n - 1) + '…' : s; };

// buildSearchItems makes one flat list: { kind, text, extra, sub, href }.
// procs maps a server name to its process list (snapshot.processes); labels is labelMap output.
function buildSearchItems({ servers = [], labels = {}, procs = {}, issues = [] }) {
  const items = [];
  for (const s of servers) {
    const l = labels[s.name] || { group: '', tags: [] };
    items.push({ kind: 'Server', text: s.name, extra: [s.hostname, l.group, ...l.tags].filter(Boolean).join(' '), sub: s.hostname || '', href: '#/server/' + encodeURIComponent(s.name) });
    const seen = new Set();
    for (const p of procs[s.name] || []) {
      if (seen.has(p.name)) continue; // instances of one app are one result
      seen.add(p.name);
      items.push({ kind: 'Process', text: p.name, extra: [p.namespace, p.status, s.name].filter(Boolean).join(' '), sub: s.name + (p.status ? ' · ' + p.status : ''),
        href: `#/server/${encodeURIComponent(s.name)}/proc/${encodeURIComponent(p.name)}` });
    }
  }
  for (const i of issues) {
    items.push({ kind: 'Issue', text: clipText(i.sample, 120), extra: [i.server, i.name].join(' '), sub: `${i.server} / ${i.name}`,
      href: '#/logs?' + new URLSearchParams({ server: i.server, proc: i.name, fp: i.fingerprint, range: 'all' }) });
  }
  return items;
}

// searchMatch: every word of q must appear in the text or the extra fields. Rank: text starts with the first word, text contains it, other.
// Returns { Server: [...], Process: [...], Issue: [...] }, at most `per` of each kind.
function searchMatch(items, q, per = SEARCH_PER_KIND) {
  const words = String(q || '').trim().toLowerCase().split(/\s+/).filter(Boolean);
  const out = { Server: [], Process: [], Issue: [] };
  if (!words.length) return out;
  const scored = [];
  for (const it of items) {
    const text = it.text.toLowerCase(), hay = text + ' ' + (it.extra || '').toLowerCase();
    if (!words.every(w => hay.includes(w))) continue;
    scored.push({ it, score: text.startsWith(words[0]) ? 0 : text.includes(words[0]) ? 1 : 2 });
  }
  scored.sort((a, b) => a.score - b.score || a.it.text.localeCompare(b.it.text));
  for (const { it } of scored) if (out[it.kind].length < per) out[it.kind].push(it);
  return out;
}

// isTypingTarget: shortcuts must not fire while the user types in a field.
function isTypingTarget(el) {
  if (!el) return false;
  const tag = String(el.tagName || '').toLowerCase();
  return tag === 'input' || tag === 'textarea' || tag === 'select' || !!el.isContentEditable;
}

// shortcutAction maps a key event to an action name, or '' for none.
function shortcutAction(ev, typing) {
  if (ev.ctrlKey || ev.metaKey || ev.altKey) return '';
  if (ev.key === 'Escape') return 'escape';
  if (typing) return '';
  if (ev.key === '/') return 'search';
  if (ev.key === '?') return 'help';
  if (ev.key === 't') return 'theme';
  return '';
}

// ---------- DOM ----------
let searchCache = { at: 0, items: [], loading: null };
async function loadSearchItems() {
  if (Date.now() - searchCache.at < SEARCH_TTL_MS) return searchCache.items;
  if (searchCache.loading) return searchCache.loading;
  searchCache.loading = (async () => {
    const [servers, labels, issues] = await Promise.all([api('/api/servers').catch(() => []), fetchLabels().catch(() => ({})), api('/api/issues?status=open').catch(() => [])]);
    const procs = {};
    await Promise.all(servers.slice(0, SEARCH_MAX_SERVERS).map(async s => {
      try { procs[s.name] = ((await api('/api/servers/' + encodeURIComponent(s.name))).snapshot || {}).processes || []; } catch (e) { /* offline or no access */ }
    }));
    searchCache = { at: Date.now(), items: buildSearchItems({ servers, labels, procs, issues }), loading: null };
    return searchCache.items;
  })();
  try { return await searchCache.loading; } finally { searchCache.loading = null; }
}

function searchBox() {
  const input = h('input', { id: 'gsearch', class: 'gsearch', type: 'search', placeholder: 'Search  /', 'aria-label': 'Search servers, processes and issues', autocomplete: 'off' });
  const panel = h('div', { class: 'sresults', style: 'display:none', role: 'listbox' });
  let sel = -1, token = 0;
  const links = () => [...panel.querySelectorAll('a')];
  const close = () => { panel.style.display = 'none'; sel = -1; };
  function mark() { links().forEach((a, i) => a.classList.toggle('sel', i === sel)); const a = links()[sel]; if (a && a.scrollIntoView) a.scrollIntoView({ block: 'nearest' }); }
  async function run() {
    const mine = ++token, q = input.value;
    if (!q.trim()) { close(); return; }
    const items = await loadSearchItems();
    if (mine !== token) return;
    const res = searchMatch(items, q);
    const kids = [];
    for (const k of SEARCH_KINDS) if (res[k].length) kids.push(h('h3', {}, k + (k === 'Process' ? 'es' : 's')), ...res[k].map(it => h('a', { href: it.href, role: 'option', on: { click: close } }, h('span', {}, it.text), h('span', { class: 'what' }, it.sub))));
    panel.replaceChildren(...(kids.length ? kids : [h('div', { class: 'empty' }, 'No match')]));
    panel.style.display = ''; sel = -1;
  }
  input.addEventListener('input', run);
  input.addEventListener('focus', () => { loadSearchItems().catch(() => {}); if (input.value.trim()) run(); });
  input.addEventListener('keydown', ev => {
    const n = links().length;
    if (ev.key === 'ArrowDown' && n) { ev.preventDefault(); sel = (sel + 1) % n; mark(); }
    else if (ev.key === 'ArrowUp' && n) { ev.preventDefault(); sel = (sel - 1 + n) % n; mark(); }
    else if (ev.key === 'Enter') { const a = links()[Math.max(sel, 0)]; if (a) { ev.preventDefault(); location.hash = a.getAttribute('href'); close(); input.blur(); } }
  });
  document.addEventListener('click', ev => { if (!wrap.contains(ev.target)) close(); });
  const wrap = h('div', { class: 'gsearch-wrap' }, input, panel);
  return wrap;
}

function shortcutHelp() {
  const rows = [['/', 'Search servers, processes and open issues'], ['?', 'Show this help'], ['t', 'Switch theme: system, light, dark'], ['Esc', 'Close search or this help']];
  const modal = h('div', { class: 'modal', role: 'dialog', 'aria-label': 'Keyboard shortcuts', on: { click: e => { if (e.target === modal) modal.remove(); } } },
    h('div', { class: 'card help' }, h('h1', {}, 'Keyboard shortcuts'),
      h('dl', {}, rows.flatMap(([k, d]) => [h('dt', {}, h('span', { class: 'kbd' }, k)), h('dd', {}, d)])),
      h('div', { class: 'row', style: 'margin-top:14px' }, h('button', { on: { click: () => modal.remove() } }, 'Close'))));
  document.body.append(modal);
}

function onShortcut(ev) {
  const act = shortcutAction(ev, isTypingTarget(document.activeElement));
  if (act === 'escape') {
    const help = document.querySelector('.modal[aria-label="Keyboard shortcuts"]');
    if (help) { help.remove(); return; }
    const box = document.getElementById('gsearch');
    if (box && document.activeElement === box) { box.value = ''; box.dispatchEvent(new Event('input')); box.blur(); }
    return;
  }
  if (!act) return;
  ev.preventDefault();
  if (act === 'search') { const box = document.getElementById('gsearch'); if (box) { box.focus(); box.select(); } }
  else if (act === 'help') { if (!document.querySelector('.modal[aria-label="Keyboard shortcuts"]')) shortcutHelp(); }
  else if (act === 'theme') { setTheme(nextTheme(storedTheme())); route(); }
}
if (typeof document !== 'undefined' && document.addEventListener) document.addEventListener('keydown', onShortcut);

if (typeof module !== 'undefined' && module.exports) module.exports = { buildSearchItems, searchMatch, isTypingTarget, shortcutAction, clipText };
