'use strict';
// "Requests" section of the process page and the trace page (#/trace/<id>).
// The data comes from apps that use the pm2go tracing SDK (sdk/trace,
// docs/knowledge-base/pm2go-tracing.md). requestsSection(server, name) returns
// the element; page-process.js appends it.
const fmtMs = ms => ms >= 1000 ? (ms / 1000).toFixed(2) + ' s' : ms >= 10 ? ms.toFixed(0) + ' ms' : ms >= 1 ? ms.toFixed(1) + ' ms' : (ms * 1000).toFixed(0) + ' µs';
// chart axis labels: no space, so they fit the narrow left margin
const fmtMsAxis = ms => fmtMs(ms).replace(' ', '');
const fmtPct = r => r === 0 ? '0%' : r < 0.001 ? '<0.1%' : (r * 100).toFixed(r < 0.1 ? 1 : 0) + '%';
const statusBadge = s => badge(String(s), s >= 500 ? 'errored' : s >= 400 ? 'waiting' : 'online');
const KIND_COLOR = { get server() { return C.blue; }, get db() { return C.purple; }, get http() { return C.green; }, get internal() { return C.amber; } }; // getters: the colours follow the theme

function requestsSection(server, name) {
  let range = '1h', sort = { key: 'count', dir: -1 }, route = null, show = 'problems';
  const hint = h('div', { class: 'empty card' }), charts = h('div', { class: 'charts' }), table = h('div'), list = h('div');
  const rangeSel = h('select', { on: { change: e => { range = e.target.value; load(); } } }, ['15m', '1h', '6h', '24h', '7d'].map(r => h('option', { value: r, selected: r === range }, r)));
  const showSel = h('select', { on: { change: e => { show = e.target.value; loadList(); } } },
    [['problems', 'Errors and slow'], ['errors', 'Errors'], ['slow', 'Slow (500 ms and more)'], ['all', 'All kept']].map(([v, l]) => h('option', { value: v }, l)));
  const filter = h('span', { class: 'sub', style: 'margin:0' });
  const el = h('div', {},
    h('div', { class: 'row', style: 'margin:14px 0 8px' }, h('h2', { style: 'margin:0' }, 'Requests'), h('span', { class: 'right row' }, filter, rangeSel)),
    hint, charts, table, h('div', { class: 'row', style: 'margin:14px 0 8px' }, h('h3', { style: 'margin:0' }, 'Requests kept'), h('span', { class: 'right' }, showSel)), list);
  const q = o => Object.entries(o).filter(([, v]) => v !== '' && v != null).map(([k, v]) => k + '=' + encodeURIComponent(v)).join('&');

  function renderTable(routes) {
    const cols = [['route', 'Route'], ['count', 'Requests'], ['rps', 'req/s'], ['error_rate', 'Error rate'], ['p50_ms', 'p50'], ['p95_ms', 'p95'], ['p99_ms', 'p99'], ['max_ms', 'Max']];
    const rows = [...routes].sort((a, b) => {
      const x = sort.key === 'route' ? (a.method + a.route).localeCompare(b.method + b.route) : a[sort.key] - b[sort.key];
      return (x || (b.count - a.count)) * (sort.key === 'route' ? -sort.dir : sort.dir);
    });
    table.replaceChildren(h('div', { class: 'tablewrap', style: 'margin-top:14px' }, h('table', {},
      h('tr', {}, cols.map(([k, l]) => h('th', { style: 'cursor:pointer;white-space:nowrap', title: 'Sort', on: { click: () => { sort = { key: k, dir: sort.key === k ? -sort.dir : -1 }; renderTable(routes); } } },
        l + (sort.key === k ? (sort.dir < 0 ? ' ▼' : ' ▲') : '')))),
      rows.map(r => h('tr', { style: 'cursor:pointer' + (route && route.route === r.route && route.method === r.method ? ';background:var(--panel2)' : ''),
        title: 'Show only this route', on: { click: () => { route = route && route.route === r.route && route.method === r.method ? null : r; load(); } } },
        h('td', { class: 'mono' }, r.method + ' ' + r.route), h('td', {}, r.count), h('td', {}, r.rps.toFixed(r.rps < 10 ? 2 : 1)),
        h('td', { style: r.error_rate > 0 ? 'color:var(--crit)' : '' }, fmtPct(r.error_rate)),
        h('td', {}, fmtMs(r.p50_ms)), h('td', { style: 'font-weight:600' }, fmtMs(r.p95_ms)), h('td', {}, fmtMs(r.p99_ms)), h('td', {}, fmtMs(r.max_ms)))))));
  }

  async function load() {
    try {
      const r = await api(`/api/servers/${encodeURIComponent(server)}/routes?` + q({ proc: name, range, route: route && route.route, method: route && route.method }));
      const has = r.routes.length > 0;
      hint.style.display = has ? 'none' : '';
      hint.textContent = 'No request data in this range. Wrap your HTTP handler with trace.Middleware from the Go SDK (servers/pm2go/sdk/trace) to see throughput, latency and slow requests here.';
      filter.textContent = route ? 'only ' + route.method + ' ' + route.route + ' (click the row again to clear)' : '';
      const pts = f => r.series.map(p => ({ t: p.ts, v: f(p) }));
      const step = (r.step_ms || 60000) / 1000;
      charts.replaceChildren(...(has ? [
        lineChart({ title: 'Throughput', unit: ' req/s', fmt: v => v.toFixed(v < 10 ? 2 : 1), series: [{ label: 'requests', color: C.blue, points: pts(p => p.rps) }, { label: 'errors', color: C.red, points: pts(p => p.errors / step) }] }),
        lineChart({ title: 'Latency', fmt: fmtMsAxis, series: [{ label: 'p50', color: C.green, points: pts(p => p.p50_ms) }, { label: 'p95', color: C.amber, points: pts(p => p.p95_ms) }, { label: 'p99', color: C.red, points: pts(p => p.p99_ms) }] })] : []));
      table.replaceChildren();
      if (has) renderTable(r.routes);
      loadList();
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  async function loadList() {
    try {
      const params = { server, proc: name, range, limit: 50, route: route && route.route, method: route && route.method };
      if (show === 'errors') params.status = 'error';
      if (show === 'slow') params.min_ms = 500;
      let rows = await api('/api/traces?' + q(params));
      if (show === 'problems') rows = rows.filter(t => t.status >= 500 || t.duration_us >= 500000);
      list.replaceChildren(rows.length ? h('div', { class: 'tablewrap' }, h('table', {},
        h('tr', {}, ['Time', 'Request', 'Status', 'Duration', 'Spans', 'Error'].map(x => h('th', {}, x))),
        rows.map(t => h('tr', { style: 'cursor:pointer', on: { click: () => { location.hash = '#/trace/' + t.id; } } },
          h('td', {}, clock(t.ts)), h('td', { class: 'mono' }, t.method + ' ' + t.route), h('td', {}, statusBadge(t.status)),
          h('td', {}, fmtMs(t.duration_us / 1000)), h('td', {}, t.n_spans), h('td', { class: 'sub', style: 'margin:0' }, t.error || ''))))) :
        h('div', { class: 'empty card' }, 'No matching requests kept yet. Errors and slow requests are always kept; other requests are sampled.'));
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  load(); timers.push(setInterval(load, 15000));
  return el;
}

// waterfall draws the spans of one trace as bars, nested by parent, ordered by start.
function waterfall(trace, onPick) {
  const spans = trace.spans, total = Math.max(trace.duration_us, ...spans.map(s => s.start_us + s.dur_us), 1);
  const kids = new Map();
  for (const s of spans) { const k = kids.get(s.parent) || []; k.push(s); kids.set(s.parent, k); }
  const order = [];
  const walk = (s, depth) => { order.push({ s, depth }); for (const c of (kids.get(s.id) || []).sort((a, b) => a.start_us - b.start_us || a.id - b.id)) walk(c, depth + 1); };
  for (const r of (kids.get(0) || spans.slice(0, 1))) walk(r, 0);
  const rowH = 22, L = 230, W = 900, R = 70, T = 22, H = T + order.length * rowH + 6;
  const NS = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(NS, 'svg');
  svg.setAttribute('viewBox', `0 0 ${W} ${H}`); svg.setAttribute('width', '100%'); svg.setAttribute('class', 'waterfall');
  const mk = (n, a, txt, parent = svg) => { const e = document.createElementNS(NS, n); for (const k in a) e.setAttribute(k, a[k]); if (txt != null) e.textContent = txt; parent.append(e); return e; };
  const x = us => L + us / total * (W - L - R);
  for (let i = 0; i <= 4; i++) {
    const us = total * i / 4, xx = x(us);
    mk('line', { x1: xx, x2: xx, y1: T - 4, y2: H - 4, stroke: cssVar('--grid', '#2a313c'), 'stroke-width': 1 });
    mk('text', { x: xx, y: 12, 'text-anchor': i === 4 ? 'end' : i === 0 ? 'start' : 'middle' }, fmtMs(us / 1000));
  }
  order.forEach(({ s, depth }, i) => {
    const y = T + i * rowH, color = s.error ? C.red : (KIND_COLOR[s.kind] || C.blue);
    const g = mk('g', { style: 'cursor:pointer', 'data-span': s.id });
    g.addEventListener('click', () => onPick(s));
    mk('rect', { x: 0, y, width: W, height: rowH, fill: 'transparent' }, null, g);
    const label = mk('text', { x: 4 + depth * 12, y: y + 15, style: 'fill:var(--text);font-size:11px' }, null, g);
    label.textContent = (s.name.length > 34 - depth * 2 ? s.name.slice(0, 33 - depth * 2) + '…' : s.name);
    const w = Math.max(2, s.dur_us / total * (W - L - R));
    mk('rect', { x: x(s.start_us), y: y + 4, width: w, height: rowH - 9, rx: 2, fill: color, opacity: 0.85 }, null, g);
    mk('text', { x: Math.min(x(s.start_us) + w + 4, W - R + 4), y: y + 15 }, fmtMs(s.dur_us / 1000), g);
    const tip = document.createElementNS(NS, 'title');
    tip.textContent = `${s.name}\n${s.kind}, starts at ${fmtMs(s.start_us / 1000)}, takes ${fmtMs(s.dur_us / 1000)}` + (s.error ? '\nerror: ' + s.error : '');
    g.append(tip);
  });
  return svg;
}

async function pageTrace(id) {
  const main = shell('#/');
  let t;
  try { t = await api('/api/traces/' + encodeURIComponent(id)); } catch (e) {
    if (e.message !== 'unauthorized') main.append(h('div', { class: 'empty card' }, e.message || 'trace not found'));
    return;
  }
  const detail = h('div', { class: 'card', style: 'margin-top:12px' }, h('div', { class: 'sub', style: 'margin:0' }, 'Click a bar to see the attributes of a span.'));
  const pick = s => detail.replaceChildren(h('div', { class: 'row' }, h('b', {}, s.name), badge(s.kind, 'info'), s.error ? badge('error', 'errored') : null),
    h('div', { class: 'kv', style: 'margin-top:8px' }, ...[['Starts at', fmtMs(s.start_us / 1000)], ['Duration', fmtMs(s.dur_us / 1000)], ['Span', '#' + s.id + (s.parent ? ' in #' + s.parent : ' (root)')],
      ...(s.error ? [['Error', s.error]] : []), ...Object.entries(s.attrs || {}).sort().map(([k, v]) => [k, v])].flatMap(([k, v]) => [h('span', {}, k), h('span', { class: 'mono' }, v)])));
  main.append(h('div', { class: 'sub' }, h('a', { href: '#/server/' + encodeURIComponent(t.server) + '/proc/' + encodeURIComponent(t.proc) }, '← ' + t.server + ' / ' + t.proc)),
    h('div', { class: 'row' }, h('h1', {}, t.method + ' ' + t.route), statusBadge(t.status), h('span', { class: 'right sub', style: 'margin:0' }, dt(t.ts) + ' · ' + fmtMs(t.duration_us / 1000) + ' · ' + t.spans.length + ' spans'
      + (t.dropped_spans ? ' (' + t.dropped_spans + ' not recorded)' : ''))),
    ...(t.error ? [h('div', { class: 'card', style: 'color:var(--crit)' }, t.error)] : []), // main.append would print null
    h('div', { class: 'card', style: 'margin-top:12px;overflow:auto' }, waterfall(t, pick)),
    h('div', { class: 'legend', style: 'margin-top:8px' }, Object.entries(KIND_COLOR).map(([k, c]) => h('span', {}, h('i', { style: 'background:' + c }), k))),
    detail, h('div', { class: 'sub' }, 'Trace id ' + t.trace_id));
  pick(t.spans[0]);
}
registerPage('trace/:id', pageTrace);
if (typeof module !== 'undefined' && module.exports) module.exports = { fmtMs, fmtMsAxis, fmtPct };
