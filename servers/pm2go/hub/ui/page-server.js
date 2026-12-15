'use strict';
// Server detail page (#/server/<name>).
async function pageServer(name) {
  const main = shell('#/');
  let range = '1h';
  const head = h('div'), tagsBox = h('div'), exportsBox = h('span', { class: 'row' }), alertsBox = h('div'), charts = h('div', { class: 'charts' }), procs = h('div'), deploys = h('div'), updates = h('div');
  const rangeSel = h('select', { on: { change: e => { range = e.target.value; loadCharts(); } } },
    ['15m', '1h', '6h', '24h', '7d'].map(r => h('option', { value: r, selected: r === range }, r)));
  main.append(head, tagsBox, alertsBox, h('div', { class: 'row', style: 'margin:14px 0 8px' }, h('h2', { style: 'margin:0' }, 'Host metrics'), h('span', { class: 'right row' }, exportsBox, rangeSel)),
    charts, h('h2', {}, 'Updates'), updates, h('h2', {}, 'Processes'), procs, h('div', { class: 'row', style: 'margin:22px 0 10px' }, h('h2', { style: 'margin:0' }, 'Deployments'), h('span', { class: 'right' }, csvLink('/api/deployments', { server: name }))), deploys, h('h2', {}, 'Recent events'), h('div', { id: 'events' }));
  let label = { group: '', tags: [] }, editing = false;
  function drawTags() {
    tagsBox.replaceChildren(editing ? tagEditor(name, label, l => { editing = false; if (l) label = l; drawTags(); })
      : h('div', { class: 'row' }, tagChips(label), can('operator') ? h('button', { class: 'sm', on: { click: () => { editing = true; drawTags(); } } }, label.group || label.tags.length ? 'Edit tags' : 'Add tags') : null));
  }
  fetchLabels().then(m => { label = labelOf(m, name); if (!editing) drawTags(); }).catch(() => {});
  drawTags();
  function drawExports() {
    exportsBox.replaceChildren(csvLink(`/api/servers/${encodeURIComponent(name)}/metrics`, { range }, 'Host CSV'), csvLink(`/api/servers/${encodeURIComponent(name)}/metrics`, { range, series: 'procs' }, 'Process CSV'));
  }
  drawExports();
  async function loadCharts() {
    drawExports();
    try {
      const m = await api(`/api/servers/${encodeURIComponent(name)}/metrics?range=${range}`);
      const dl = await fetchDeployments(name, range), marks = deployMarks(dl);
      deploys.replaceChildren(deploymentsTable(dl));
      charts.replaceChildren(
        lineChart({ marks, title: 'CPU', unit: '%', max: 100, fmt: v => v.toFixed(0), series: [{ label: 'cpu', color: C.blue, points: pointsOf(m.system, p => p.cpu) }] }),
        lineChart({ marks, title: 'Memory', unit: '%', max: 100, fmt: v => v.toFixed(0), series: [{ label: 'mem', color: C.purple, points: pointsOf(m.system, p => p.mem_pct) }] }),
        lineChart({ marks, title: 'Load (1m)', series: [{ label: 'load', color: C.amber, points: pointsOf(m.system, p => p.load1) }], fmt: v => v.toFixed(2) }),
        lineChart({ marks, title: 'Disk', unit: '%', max: 100, fmt: v => v.toFixed(0), series: [{ label: 'disk', color: C.green, points: pointsOf(m.system, p => p.disk_pct) }] }),
        lineChart({ marks, title: 'Network', unit: '/s', fmt: fmtBytes, series: [{ label: 'in', color: C.green, points: pointsOf(m.system, p => p.rx) }, { label: 'out', color: C.blue, points: pointsOf(m.system, p => p.tx) }] }),
        ...await hostMetricCharts(name, range, marks).catch(() => []));
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  async function loadEvents() {
    const ev = await api(`/api/events?server=${encodeURIComponent(name)}&limit=15`);
    document.getElementById('events')?.replaceChildren(ev.length ? h('div', { class: 'tablewrap' }, h('table', {},
      h('tr', {}, ['Time', 'Process', 'Event', 'Status', 'Reason', 'Exit'].map(x => h('th', {}, x))),
      ev.map(e => h('tr', {}, h('td', {}, dt(e.ts)), h('td', {}, e.name + (e.instance ? '#' + e.instance : '')), h('td', {}, e.type),
        h('td', {}, badge(e.status, statusCls(e.status))), h('td', {}, e.reason || ''), h('td', {}, e.exit_code ?? ''))))) : h('div', { class: 'empty' }, 'No events yet'));
  }
  every(3000, async () => {
    try {
      const s = await api('/api/servers/' + encodeURIComponent(name));
      const sn = s.snapshot, sy = sn && sn.system;
      head.replaceChildren(h('div', { class: 'row' }, h('span', { class: 'dot ' + (s.online ? 'on' : 'off') }), h('h1', {}, s.name),
        h('span', { class: 'right row' },
          can('operator') ? h('button', { on: { click: () => cmd(name, 'save', '') } }, 'Save process list') : null)),
        h('div', { class: 'sub' }, `${s.hello.hostname} · ${osName(s.hello.os)} · ${s.hello.cpu_count} CPU · agent ${s.hello.version}` + (s.online ? '' : ' · offline, last seen ' + ago(s.last_seen)) + (sy ? ` · up ${fmtDur(sy.uptime_s * 1000)}` : '')));
      const pt = sn && sn.processes.length ? procTable(name, sn.processes) : h('div', { class: 'empty card' }, 'No processes');
      if (procs.firstChild !== pt) procs.replaceChildren(pt);
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  });
  async function loadAlerts() { // active alerts of this host with acknowledge buttons (alert-ack.js)
    try {
      const mine = (await api('/api/alerts/active')).filter(a => a.server === name);
      alertsBox.replaceChildren(...(mine.length ? [h('h2', {}, 'Alerts'), h('div', { class: 'strip' }, mine.map(a => alertWorkflowRow(a, loadAlerts)))] : []));
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  every(5000, loadAlerts);
  every(5000, () => updatesCard(name, updates));
  loadCharts(); timers.push(setInterval(loadCharts, 15000));
  loadEvents(); timers.push(setInterval(loadEvents, 10000));
}
registerPage('server/:name', pageServer);
