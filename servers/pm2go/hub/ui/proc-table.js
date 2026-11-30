'use strict';
// Process table shared by the server and process pages.
function healthCell(p) {
  if (!p.health) return h('span', { class: 'sub', style: 'margin:0' }, '–');
  const cls = { healthy: 'online', unhealthy: 'errored', unknown: 'stopped' }[p.health] || 'stopped';
  const b = badge(p.health, cls);
  if (p.health_detail) b.title = p.health_detail;
  return b;
}
// procTable shows a health filter when some process has a health check.
function procTable(server, list) {
  if (!list.some(p => p.health)) return procTableRows(server, list);
  const holder = h('div');
  const sel = h('select', { on: { change: draw } }, [['', 'All health states'], ['healthy', 'Healthy'], ['unhealthy', 'Unhealthy'], ['unknown', 'Unknown'], ['none', 'No health check']].map(([v, l]) => h('option', { value: v }, l)));
  function draw() {
    const f = sel.value;
    const rows = list.filter(p => !f || (f === 'none' ? !p.health : p.health === f));
    holder.replaceChildren(rows.length ? procTableRows(server, rows) : h('div', { class: 'empty' }, 'No process matches'));
  }
  draw();
  return h('div', {}, h('div', { class: 'row', style: 'margin-bottom:6px' }, sel), holder);
}
function procTableRows(server, list) {
  const names = [...new Set(list.map(p => p.name))];
  return h('div', { class: 'tablewrap' }, h('table', {},
    h('tr', {}, ['ID', 'Name', 'Status', 'Health', 'Revision', 'PID', 'Uptime', '↺', 'CPU', 'Memory', 'Actions'].map((x, i) => h('th', { class: i > 4 && i < 10 ? 'num' : '' }, x))),
    list.map(p => h('tr', {},
      h('td', { class: 'mono' }, p.id),
      h('td', {}, h('a', { href: `#/server/${encodeURIComponent(server)}/proc/${encodeURIComponent(p.name)}` }, p.name), p.config.instances > 1 ? ` #${p.instance}` : '',
        p.namespace ? h('span', { class: 'sub', style: 'margin:0 0 0 6px' }, p.namespace) : null),
      h('td', {}, badge(p.status, statusCls(p.status))), h('td', {}, healthCell(p)), h('td', {}, gitChip(p.git)), h('td', { class: 'num mono' }, p.pid || '–'),
      h('td', { class: 'num' }, p.status === 'online' ? fmtDur(p.uptime_ms) : '–'), h('td', { class: 'num' }, p.restarts),
      h('td', { class: 'num' }, p.status === 'online' ? p.cpu.toFixed(1) + '%' : '–'), h('td', { class: 'num' }, p.status === 'online' ? fmtBytes(p.memory) : '–'),
      h('td', { class: 'row' }, !can('operator') ? null : [
        h('button', { class: 'sm', on: { click: () => cmd(server, 'restart', String(p.id)) } }, 'Restart'),
        h('button', { class: 'sm', on: { click: () => cmd(server, 'reload', String(p.id)) } }, 'Reload'),
        p.status === 'stopped' || p.status === 'errored'
          ? h('button', { class: 'sm', on: { click: () => cmd(server, 'restart', String(p.id)) } }, 'Start')
          : h('button', { class: 'sm', on: { click: () => cmd(server, 'stop', String(p.id)) } }, 'Stop'),
        !can('admin') ? null : h('button', { class: 'sm danger', on: { click: () => confirm(`Delete ${p.name} #${p.instance}?`) && cmd(server, 'delete', String(p.id)) } }, 'Delete')])))));
}
