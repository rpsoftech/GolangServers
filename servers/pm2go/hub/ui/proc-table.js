'use strict';
// Process table shared by the server and process pages.
function healthCell(p) {
  if (!p.health) return h('span', { class: 'sub', style: 'margin:0' }, '–');
  const cls = { healthy: 'online', unhealthy: 'errored', unknown: 'stopped' }[p.health] || 'stopped';
  const b = badge(p.health, cls);
  if (p.health_detail) b.title = p.health_detail;
  return b;
}
// procMatches: every word must appear in the name, namespace, status, health or revision (case-insensitive).
function procMatches(p, words) {
  if (!words.length) return true;
  const hay = [p.name, p.namespace, p.status, p.health, p.git && p.git.revision, p.git && p.git.branch].filter(Boolean).join(' ').toLowerCase();
  return words.every(w => hay.includes(w));
}
const procWords = text => String(text || '').trim().toLowerCase().split(/\s+/).filter(Boolean);

// procTable shows a text filter (kept in the URL hash as pq) and, when some process has a health check, a health filter.
// It keeps one view alive while its element is on the page, so the 3 s refresh does not drop the focus of the filter box:
// the caller replaces its container only when the returned element is not already inside it.
let procView = null;
function procTable(server, list, { filter = true } = {}) {
  if (!filter) return procTableRows(server, list); // one process page: a few instances, no filter
  if (!procView || procView.server !== server || !procView.el.isConnected) {
    const v = { server, list: [], holder: h('div'), sel: null };
    v.q = h('input', { type: 'search', placeholder: 'Filter processes', 'aria-label': 'Filter processes', value: hashQuery().get('pq') || '', on: { input: () => { setHashQuery(pqQuery(v.q.value)); draw(); } } });
    v.sel = h('select', { 'aria-label': 'Health filter', on: { change: () => draw() } }, [['', 'All health states'], ['healthy', 'Healthy'], ['unhealthy', 'Unhealthy'], ['unknown', 'Unknown'], ['none', 'No health check']].map(([x, l]) => h('option', { value: x }, l)));
    v.el = h('div', {}, h('div', { class: 'filterbar' }, v.q, v.sel), v.holder);
    const draw = () => {
      const f = v.sel.value, words = procWords(v.q.value);
      const rows = v.list.filter(p => (!f || (f === 'none' ? !p.health : p.health === f)) && procMatches(p, words));
      v.holder.replaceChildren(rows.length ? procTableRows(v.server, rows) : h('div', { class: 'empty' }, 'No process matches'));
    };
    v.draw = draw;
    procView = v;
  }
  procView.list = list;
  procView.sel.style.display = list.some(p => p.health) ? '' : 'none';
  procView.draw();
  return procView.el;
}
// pqQuery keeps the other hash parameters and sets pq.
function pqQuery(text) {
  const p = hashQuery();
  if (text) p.set('pq', text); else p.delete('pq');
  return p.toString();
}
function procTableRows(server, list) {
  const names = [...new Set(list.map(p => p.name))];
  return h('div', { class: 'tablewrap' }, h('table', {},
    h('tr', {}, ['ID', 'Name', 'Status', 'Health', 'Revision', 'PID', 'Uptime', '↺', 'CPU', 'Memory', 'Actions'].map((x, i) => h('th', { class: i > 4 && i < 10 ? 'num' : '' }, x))),
    list.map(p => h('tr', {},
      h('td', { class: 'mono' }, p.id),
      h('td', {}, h('a', { href: `#/server/${encodeURIComponent(server)}/proc/${encodeURIComponent(p.name)}` }, p.name), p.config.instances > 1 ? ` #${p.instance}` : '',
        p.namespace ? h('span', { class: 'sub', style: 'margin:0 0 0 6px' }, p.namespace) : null),
      h('td', {}, badge(procStatusText(p), procStatusCls(p)), isMonitor(p) ? h('div', { class: 'sub', style: 'margin:2px 0 0' }, monitorNote(p)) : null), h('td', {}, healthCell(p)), h('td', {}, gitChip(p.git)), h('td', { class: 'num mono' }, p.pid || '–'),
      h('td', { class: 'num' }, p.status === 'online' ? fmtDur(p.uptime_ms) : '–'), h('td', { class: 'num' }, p.restarts),
      h('td', { class: 'num' }, p.status === 'online' ? p.cpu.toFixed(1) + '%' : '–'), h('td', { class: 'num' }, p.status === 'online' ? fmtBytes(p.memory) : '–'),
      h('td', { class: 'row' }, isMonitor(p) ? h('span', { class: 'sub', style: 'margin:0' }, 'watched only') : !can('operator') ? null : [
        h('button', { class: 'sm', on: { click: () => cmd(server, 'restart', String(p.id)) } }, 'Restart'),
        h('button', { class: 'sm', on: { click: () => cmd(server, 'reload', String(p.id)) } }, 'Reload'),
        p.status === 'stopped' || p.status === 'errored'
          ? h('button', { class: 'sm', on: { click: () => cmd(server, 'restart', String(p.id)) } }, 'Start')
          : h('button', { class: 'sm', on: { click: () => cmd(server, 'stop', String(p.id)) } }, 'Stop'),
        !can('admin') ? null : h('button', { class: 'sm danger', on: { click: () => confirm(`Delete ${p.name} #${p.instance}?`) && cmd(server, 'delete', String(p.id)) } }, 'Delete')])))));
}

if (typeof module !== 'undefined' && module.exports) module.exports = { procMatches, procWords };
