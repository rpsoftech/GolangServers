'use strict';
// Custom metrics chart grid and Actions card of the process page. The data
// comes from apps that use the pm2go SDK (docs/knowledge-base/pm2go-sdk.md).
// customSection(server, name) returns the element; page-process.js appends it.
function fmtCustom(v) {
  const a = Math.abs(v);
  if (a >= 1e9) return (v / 1e9).toFixed(1) + 'G';
  if (a >= 1e6) return (v / 1e6).toFixed(1) + 'M';
  if (a >= 1e3) return (v / 1e3).toFixed(a >= 1e5 ? 0 : 1) + 'k';
  return a >= 10 ? v.toFixed(1) : a === 0 ? '0' : v.toFixed(2);
}
const HIST_PART = /^(.*)\.(mean|p50|p95|p99)$/;
const HIST_COLORS = { mean: C.green, p50: C.blue, p95: C.amber, p99: C.red };

// customCharts turns the API answer into chart elements: one chart per
// metric, with the percentiles of one histogram drawn together.
function customCharts(metrics) {
  const charts = [], groups = new Map();
  for (const name of Object.keys(metrics).sort()) {
    const m = metrics[name], part = m.kind === 'histogram' ? HIST_PART.exec(name) : null;
    const points = (m.points || []).map(p => ({ t: p.ts, v: p.v }));
    if (part) {
      if (!groups.has(part[1])) groups.set(part[1], []);
      groups.get(part[1]).push({ label: part[2], color: HIST_COLORS[part[2]], points });
    } else {
      charts.push(lineChart({ title: name + ' (' + m.kind + ')', fmt: fmtCustom, series: [{ label: name, color: m.kind === 'counter' ? C.amber : C.blue, points }] }));
    }
  }
  for (const [base, series] of groups) {
    const order = ['mean', 'p50', 'p95', 'p99'];
    series.sort((a, b) => order.indexOf(a.label) - order.indexOf(b.label));
    charts.push(lineChart({ title: base + ' (histogram)', fmt: fmtCustom, series }));
  }
  return charts;
}

function customSection(server, name) {
  let range = '1h';
  const grid = h('div', { class: 'charts' }), actionsBox = h('div'), hint = h('div', { class: 'empty card' });
  const el = h('div', {},
    h('div', { class: 'row', style: 'margin:14px 0 8px' }, h('h2', { style: 'margin:0' }, 'Custom metrics'),
      h('span', { class: 'right' }, h('select', { on: { change: e => { range = e.target.value; loadMetrics(); } } },
        ['15m', '1h', '6h', '24h', '7d'].map(r => h('option', { value: r, selected: r === range }, r))))),
    hint, grid, actionsBox);
  let haveMetrics = false, haveActions = false;
  function showHint() {
    hint.style.display = haveMetrics || haveActions ? 'none' : '';
    hint.textContent = 'This app reports no custom metrics or actions. Add the Go SDK (servers/pm2go/sdk) to see gauges, counters, histograms and buttons here.';
  }
  async function loadMetrics() {
    try {
      const r = await api(`/api/servers/${encodeURIComponent(server)}/custom?proc=${encodeURIComponent(name)}&range=${range}`);
      const metrics = r.metrics || {};
      for (const k of Object.keys(r.latest || {})) if (!metrics[k]) metrics[k] = { kind: 'gauge', points: [] };
      haveMetrics = Object.keys(metrics).length > 0;
      grid.replaceChildren(...customCharts(metrics));
      showHint();
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  let sig = '';
  async function loadActions() {
    try {
      const s = await api('/api/servers/' + encodeURIComponent(server));
      const procs = (s.snapshot?.processes || []).filter(p => p.name === name);
      const byName = new Map();
      for (const p of procs) for (const a of p.actions || []) if (!byName.has(a.name)) byName.set(a.name, a);
      const actions = [...byName.values()].sort((a, b) => a.name.localeCompare(b.name));
      const instances = procs.filter(p => (p.actions || []).length).map(p => ({ instance: p.instance, pid: p.pid }));
      const next = JSON.stringify([actions, instances]);
      haveActions = actions.length > 0;
      showHint();
      if (next === sig) return; // keep what the user is typing
      sig = next;
      actionsBox.replaceChildren(actions.length ? actionsCard(server, name, actions, instances) : '');
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  showHint();
  loadMetrics(); timers.push(setInterval(loadMetrics, 15000));
  loadActions(); timers.push(setInterval(loadActions, 3000));
  return el;
}

function actionsCard(server, name, actions, instances) {
  const inst = h('select', {}, h('option', { value: '' }, 'any instance'),
    instances.map(i => h('option', { value: i.instance }, `instance ${i.instance} (pid ${i.pid})`)));
  return h('div', { style: 'margin-top:14px' },
    h('div', { class: 'row', style: 'margin-bottom:8px' }, h('h2', { style: 'margin:0' }, 'Actions'),
      h('span', { class: 'right' }, instances.length > 1 ? inst : null)),
    h('div', { class: 'card' }, actions.map(a => actionRow(server, name, a, inst, instances.length > 1))),
    can('operator') ? null : h('div', { class: 'sub' }, 'Running an action needs the operator role.'));
}

function actionRow(server, name, a, inst, pick) {
  const inputs = (a.args || []).map(arg => {
    const type = arg.type || 'string';
    const input = type === 'bool' ? h('input', { type: 'checkbox' })
      : type === 'json' ? h('textarea', { rows: 2, placeholder: '{"…": …}', class: 'mono' })
        : h('input', { type: type === 'number' ? 'number' : 'text', step: type === 'number' ? 'any' : null });
    return { arg, type, input };
  });
  const out = h('pre', { class: 'mono', style: 'margin:6px 0 0;white-space:pre-wrap;word-break:break-all;display:none' });
  const btn = h('button', { class: 'sm primary', disabled: !can('operator') }, 'Run');
  function show(text, bad) { out.style.display = ''; out.style.color = bad ? 'var(--crit)' : ''; out.textContent = text; }
  function collect() {
    const args = {};
    for (const { arg, type, input } of inputs) {
      if (type === 'bool') { args[arg.name] = input.checked; continue; }
      const raw = input.value.trim();
      if (raw === '') continue;
      args[arg.name] = type === 'number' ? Number(raw) : type === 'json' ? JSON.parse(raw) : input.value;
    }
    return args;
  }
  btn.addEventListener('click', async () => {
    let args;
    try { args = collect(); } catch (e) { show('Invalid argument: ' + e.message, true); return; }
    btn.disabled = true; show('running…');
    const body = { target: name, name: a.name, args };
    if (pick && inst.value !== '') body.instance = Number(inst.value);
    try {
      const r = await api(`/api/servers/${encodeURIComponent(server)}/action`, { method: 'POST', body });
      show(r.result === undefined || r.result === null ? 'ok' : JSON.stringify(r.result, null, 2));
      toast(`${a.name}: ok`);
    } catch (e) { show(e.message, true); toast(`${a.name}: ${e.message}`, true); }
    btn.disabled = !can('operator');
  });
  return h('div', { style: 'padding:8px 0;border-bottom:1px solid var(--line)' },
    h('div', { class: 'row' }, h('b', {}, a.name), h('span', { class: 'sub', style: 'margin:0' }, a.description || ''), h('span', { class: 'right' }, btn)),
    inputs.length ? h('div', { class: 'form', style: 'margin-top:6px' }, inputs.map(({ arg, type, input }) =>
      h('div', {}, h('label', {}, arg.name + (type === 'string' ? '' : ' (' + type + ')')), input))) : null,
    out);
}
if (typeof module !== 'undefined' && module.exports) module.exports = { fmtCustom };
