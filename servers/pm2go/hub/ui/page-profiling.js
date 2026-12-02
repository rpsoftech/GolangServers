'use strict';
// Profiling section of the process page and the profile viewer (#/profile/<id>).
// Captures need apps that use the pm2go SDK (docs/knowledge-base/pm2go-profiling.md).
// The flamegraph is plain SVG built with the DOM: the CSP allows no external or inline scripts.
const PROFILE_KINDS = [
  ['cpu', 'CPU', 'Samples where the app spends CPU time for the chosen number of seconds.'],
  ['heap', 'Heap', 'Live memory by allocation site, as of the last garbage collection.'],
  ['goroutine', 'Goroutines', 'Where every goroutine is right now. Good for leaks and stuck workers.'],
  ['mutex', 'Mutex', 'Lock contention. The app must call runtime.SetMutexProfileFraction(n) at startup, otherwise the profile is empty.'],
  ['block', 'Block', 'Time spent blocked on channels and locks. The app must call runtime.SetBlockProfileRate(n) at startup, otherwise the profile is empty.'],
];
const SVGNS = 'http://www.w3.org/2000/svg';
function sv(tag, attrs, ...kids) {
  const e = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) if (v != null && v !== false) e.setAttribute(k, v);
  for (const kid of kids.flat()) if (kid != null) e.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
  return e;
}
function fmtProfValue(v, unit) {
  if (unit === 'nanoseconds') return v >= 1e9 ? (v / 1e9).toFixed(2) + ' s' : v >= 1e6 ? (v / 1e6).toFixed(1) + ' ms' : v >= 1e3 ? (v / 1e3).toFixed(1) + ' µs' : v + ' ns';
  if (unit === 'bytes') return fmtBytes(v);
  return String(v);
}
const pctOf = (v, total) => total ? (100 * v / total).toFixed(v / total < 0.001 ? 2 : 1) + '%' : '0%';
function frameColor(name) {
  let x = 0;
  for (let i = 0; i < name.length; i++) x = (x * 31 + name.charCodeAt(i)) >>> 0;
  return `hsl(${10 + x % 45},${65 + x % 20}%,${52 + x % 12}%)`;
}

// flamegraph(view) returns { el, search(text) }. view.flame is {n, v, c}.
function flamegraph(view, onPick) {
  const ROW = 18, tip = h('div', { class: 'fg-tip', style: 'display:none' });
  const box = h('div', { class: 'fg' }, tip);
  const total = view.total || 1;
  let focus = view.flame, path = [view.flame], query = '', width = 0;
  // offsets of every node inside its parent, computed once
  (function lay(n, start) { n.start = start; let o = start; for (const c of n.c || []) { lay(c, o); o += c.v; } })(view.flame, 0);
  const maxDepth = (n, d) => (n.c || []).reduce((m, c) => Math.max(m, maxDepth(c, d + 1)), d);
  const depth = maxDepth(view.flame, 1);

  function matches(n) { return query !== '' && n.n.toLowerCase().includes(query); }
  function showTip(ev, n) {
    const self = n.v - (n.c || []).reduce((s, c) => s + c.v, 0);
    tip.replaceChildren(h('b', {}, n.n), h('div', {}, `${fmtProfValue(n.v, view.unit)} (${pctOf(n.v, total)} of total)`),
      h('div', {}, `self ${fmtProfValue(self, view.unit)} (${pctOf(self, total)})`));
    tip.style.display = '';
    const r = box.getBoundingClientRect();
    tip.style.left = Math.min(ev.clientX - r.left + 12, Math.max(0, r.width - 280)) + 'px';
    tip.style.top = (ev.clientY - r.top + 14) + 'px';
  }
  function render() {
    width = Math.max(300, box.clientWidth || 900);
    const rows = depth + 1, height = rows * ROW + 4;
    const svg = sv('svg', { width, height, viewBox: `0 0 ${width} ${height}`, role: 'img', 'aria-label': 'flamegraph' });
    const y = d => height - (d + 1) * ROW - 2; // root at the bottom
    const bar = (n, d, x, w, dim) => {
      if (w < 0.6) return;
      const g = sv('g', { class: 'fgn' });
      const hit = matches(n);
      g.append(sv('rect', { x: x.toFixed(2), y: y(d), width: Math.max(w - 0.5, 0.3).toFixed(2), height: ROW - 1, rx: 2,
        fill: hit ? '#e03fd8' : frameColor(n.n), opacity: dim ? 0.45 : (query && !hit ? 0.35 : 1) }));
      if (w > 40) {
        const t = sv('text', { x: (x + 3).toFixed(2), y: y(d) + 12, class: 'fgt' }, n.n);
        const chars = Math.floor((w - 6) / 6);
        t.textContent = n.n.length > chars ? n.n.slice(0, Math.max(chars - 1, 1)) + '…' : n.n;
        g.append(t);
      }
      g.addEventListener('mousemove', ev => showTip(ev, n));
      g.addEventListener('mouseleave', () => { tip.style.display = 'none'; });
      g.addEventListener('click', () => { tip.style.display = 'none'; zoom(n, d); });
      svg.append(g);
    };
    path.forEach((n, d) => { if (d < path.length - 1) bar(n, d, 0, width, true); });
    (function walk(n, d, x, w) {
      bar(n, d, x, w, false);
      for (const c of n.c || []) walk(c, d + 1, x + (c.start - n.start) / n.v * w, c.v / n.v * w);
    })(focus, path.length - 1, 0, width);
    box.replaceChildren(svg, tip);
  }
  // zoom to node n at depth d: the path is rebuilt from the root
  function zoom(n, d) {
    if (d < path.length - 1) path = path.slice(0, d + 1);
    else if (n !== focus) {
      const p = []; (function find(m, acc) { if (m === n) { p.push(...acc, m); return true; } return (m.c || []).some(c => find(c, [...acc, m])); })(view.flame, []);
      path = p.length ? p : [view.flame];
    }
    focus = n;
    render();
    if (onPick) onPick(path.map(p => p.n));
  }
  setTimeout(render, 0);
  const onResize = () => { if (box.isConnected && Math.abs(box.clientWidth - width) > 8) render(); };
  window.addEventListener('resize', onResize);
  return {
    el: box,
    reset: () => zoom(view.flame, 0),
    search(text) { query = text.trim().toLowerCase(); render(); },
    render,
  };
}

function topTable(view, onSearch) {
  const rows = view.Top || view.top || [];
  return h('div', { class: 'tablewrap' }, h('table', {},
    h('thead', {}, h('tr', {}, ['Function', 'Flat', 'Flat %', 'Cum', 'Cum %', 'Location'].map(c => h('th', {}, c)))),
    h('tbody', {}, rows.map(r => h('tr', { class: 'pointer', title: 'Click to highlight in the flamegraph', on: { click: () => onSearch(r.name) } },
      h('td', { class: 'mono' }, r.name), h('td', {}, fmtProfValue(r.flat, view.unit)), h('td', {}, pctOf(r.flat, view.total)),
      h('td', {}, fmtProfValue(r.cum, view.unit)), h('td', {}, pctOf(r.cum, view.total)),
      h('td', { class: 'mono sub', style: 'margin:0' }, r.file ? r.file + (r.line ? ':' + r.line : '') : ''))))));
}

// profileViewer(id) returns an element with the flamegraph, search, sample choice and top table.
function profileViewer(id) {
  const el = h('div', { class: 'card', style: 'margin-top:10px' }, h('div', { class: 'sub' }, 'loading profile…'));
  async function load(sample) {
    try {
      const view = await api(`/api/profiles/${encodeURIComponent(id)}` + (sample ? '?sample=' + encodeURIComponent(sample) : ''));
      const m = view.meta, kind = (PROFILE_KINDS.find(k => k[0] === m.kind) || [m.kind, m.kind])[1];
      if (!view.total) {
        el.replaceChildren(h('b', {}, `${kind} profile of ${m.proc}`), h('div', { class: 'empty' }, 'The profile has no samples. For mutex and block profiles the app must enable them with runtime.SetMutexProfileFraction or runtime.SetBlockProfileRate; a CPU profile of an idle app is empty too.'));
        return;
      }
      const crumbs = h('div', { class: 'sub mono', style: 'margin:4px 0' }, 'root');
      const fg = flamegraph(view, names => { crumbs.textContent = names.join(' › '); });
      const search = h('input', { type: 'search', placeholder: 'search function…', on: { input: e => fg.search(e.target.value) } });
      const sel = h('select', { on: { change: e => load(e.target.value) } }, view.samples.map(s => h('option', { value: s, selected: s === view.sample }, s)));
      el.replaceChildren(
        h('div', { class: 'row' }, h('b', {}, `${kind} profile of ${m.proc}`),
          h('span', { class: 'sub', style: 'margin:0' }, `${m.server} · instance ${m.instance} · pid ${m.pid} · ${dt(m.ts)}` + (m.created_by ? ' · by ' + m.created_by : '')),
          h('span', { class: 'right row' }, view.samples.length > 1 ? [h('span', { class: 'sub', style: 'margin:0' }, 'sample'), sel] : null, search,
            h('button', { class: 'sm', on: { click: () => fg.reset() } }, 'Reset zoom'),
            h('a', { class: 'btn sm', href: `/api/profiles/${encodeURIComponent(id)}/download`, download: '' }, 'Download .pprof'))),
        h('div', { class: 'sub', style: 'margin:6px 0' }, `Total ${fmtProfValue(view.total, view.unit)} (${view.sample}). Click a frame to zoom in, hover for details. Open the download with: go tool pprof -http=: file.pprof`),
        crumbs, fg.el, h('h2', {}, 'Top functions'),
        topTable(view, name => { search.value = name; fg.search(name); }));
      fg.render();
    } catch (e) { if (e.message !== 'unauthorized') el.replaceChildren(h('div', { class: 'empty' }, e.message)); }
  }
  load('');
  return el;
}

// profilingSection(server, name) is appended to the process page.
function profilingSection(server, name) {
  let busy = false, initial = true, lastDone = '', openId = '';
  const viewer = h('div'), list = h('div'), progress = h('div');
  const kindSel = h('select', {}, PROFILE_KINDS.map(k => h('option', { value: k[0] }, k[1])));
  const secs = h('input', { type: 'number', min: 1, max: 60, value: 30, style: 'width:70px' });
  const inst = h('select', {}, h('option', { value: '' }, 'first instance'));
  const hint = h('div', { class: 'sub', style: 'margin:8px 0 0' });
  const btn = h('button', { class: 'primary', disabled: !can('operator'), on: { click: capture } }, 'Capture');
  const secsBox = h('label', { style: 'margin:0' }, 'seconds ', secs);
  function syncKind() {
    const k = PROFILE_KINDS.find(x => x[0] === kindSel.value);
    secsBox.style.display = kindSel.value === 'cpu' ? '' : 'none';
    hint.textContent = k[2];
  }
  kindSel.addEventListener('change', syncKind);
  syncKind();

  async function capture(force) {
    const kind = kindSel.value, seconds = Number(secs.value);
    if (kind === 'cpu' && !(seconds >= 1 && seconds <= 60)) { toast('Seconds must be between 1 and 60', true); return; }
    const what = kind === 'cpu' ? `a ${seconds} s CPU profile` : `a ${kind} profile`;
    if (force !== true && !confirm(`Capture ${what} of ${name} on ${server}?\n\nProfiling adds CPU load to the app while it runs, and the stored profile can contain sensitive data (function names, file paths, sometimes strings).`)) return;
    const body = { target: name, kind, seconds: kind === 'cpu' ? seconds : 0, force: force === true };
    if (inst.value !== '') body.instance = Number(inst.value);
    btn.disabled = true;
    try {
      await api(`/api/servers/${encodeURIComponent(server)}/profile`, { method: 'POST', body });
      toast('Capture started');
      poll();
    } catch (e) {
      btn.disabled = !can('operator') || busy;
      if (/force/.test(e.message) && confirm(e.message + '\n\nCapture anyway?')) return capture(true);
      toast(e.message, true);
    }
  }

  function drawProgress(jobs) {
    const job = jobs.find(j => j.state === 'running' || j.state === 'uploading');
    busy = !!job;
    btn.disabled = !can('operator') || busy;
    if (job) {
      const total = job.kind === 'cpu' ? job.seconds * 1000 : 0, el = Date.now() - job.started;
      const pct = job.state === 'uploading' ? 100 : total ? Math.min(95, 100 * el / total) : 50;
      progress.replaceChildren(h('div', { class: 'card', style: 'margin-top:10px' },
        h('div', {}, job.state === 'uploading' ? 'Receiving the profile…' : `Capturing ${job.kind}${job.kind === 'cpu' ? ' for ' + job.seconds + ' s' : ''}…`),
        meter(pct)));
      return;
    }
    const last = jobs[0];
    if (last && last.state === 'failed') {
      progress.replaceChildren(h('div', { class: 'card', style: 'margin-top:10px;border-color:var(--crit)' }, `Last capture (${last.kind}) failed: ${last.error}`));
    } else progress.replaceChildren();
    if (last && last.state === 'done' && last.id !== lastDone) {
      lastDone = last.id;
      loadList();
      if (!initial) openProfile(last.id); // a capture that ended while this page was open
    }
    initial = false;
  }
  async function poll() {
    try { drawProgress(await api(`/api/profiles/jobs?server=${encodeURIComponent(server)}&proc=${encodeURIComponent(name)}`)); }
    catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  function openProfile(id) { openId = id; viewer.replaceChildren(profileViewer(id)); }
  async function loadList() {
    try {
      const rows = await api(`/api/profiles?server=${encodeURIComponent(server)}&proc=${encodeURIComponent(name)}`);
      list.replaceChildren(rows.length ? h('div', { class: 'tablewrap' }, h('table', {},
        h('thead', {}, h('tr', {}, ['When', 'Kind', 'Instance', 'Length', 'Size', 'By', ''].map(c => h('th', {}, c)))),
        h('tbody', {}, rows.map(r => h('tr', { style: r.id === openId ? 'background:var(--panel2)' : '' },
          h('td', {}, dt(r.ts)), h('td', {}, badge(r.kind, 'info')), h('td', {}, `${r.instance} (pid ${r.pid})`),
          h('td', {}, r.kind === 'cpu' ? r.seconds + ' s' : ''), h('td', {}, fmtBytes(r.size)), h('td', {}, r.created_by),
          h('td', { style: 'white-space:nowrap' },
            h('button', { class: 'sm', on: { click: () => { openProfile(r.id); loadList(); } } }, 'View'), ' ',
            h('a', { class: 'btn sm', href: `/api/profiles/${encodeURIComponent(r.id)}/download`, download: '' }, 'Download'), ' ',
            can('admin') ? h('button', { class: 'sm danger', on: { click: async () => {
              if (!confirm('Delete this profile?')) return;
              try { await api('/api/profiles/' + encodeURIComponent(r.id), { method: 'DELETE' }); if (openId === r.id) { openId = ''; viewer.replaceChildren(); } loadList(); }
              catch (e) { toast(e.message, true); }
            } } }, 'Delete') : null)))))) : h('div', { class: 'sub' }, 'No captures yet.'));
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  async function loadInstances() {
    try {
      const s = await api('/api/servers/' + encodeURIComponent(server));
      const procs = (s.snapshot?.processes || []).filter(p => p.name === name);
      const sig = procs.map(p => p.instance + ':' + p.pid).join(',');
      if (inst.dataset.sig === sig) return;
      inst.dataset.sig = sig;
      const keep = inst.value;
      inst.replaceChildren(h('option', { value: '' }, 'first instance'), procs.map(p => h('option', { value: p.instance, selected: String(p.instance) === keep }, `instance ${p.instance} (pid ${p.pid})`)));
      inst.style.display = procs.length > 1 ? '' : 'none';
    } catch (e) { /* the page polls this again */ }
  }

  const el = h('div', {},
    h('div', { class: 'row', style: 'margin:14px 0 8px' }, h('h2', { style: 'margin:0' }, 'Profiling')),
    h('div', { class: 'card' },
      h('div', { class: 'row' }, kindSel, secsBox, inst, can('operator') ? btn : h('span', { class: 'sub', style: 'margin:0' }, 'Capturing needs the operator role.')),
      hint,
      h('div', { class: 'sub', style: 'margin:8px 0 0' }, 'For apps that use the pm2go Go SDK. Profiles are stored on the hub and can contain sensitive data: anyone who can sign in can view and download them.')),
    progress, h('div', { style: 'margin-top:10px' }, list), viewer);
  loadList(); loadInstances(); poll();
  timers.push(setInterval(poll, 1000), setInterval(loadInstances, 5000), setInterval(loadList, 30000));
  return el;
}

// #/profile/<id>: one stored profile on its own page, handy to share a link.
async function pageProfile(id) {
  const main = shell('#/');
  main.append(h('div', { class: 'sub' }, h('a', { href: '#/' }, '← servers')), profileViewer(id));
}
registerPage('profile/:id', pageProfile);
if (typeof module !== 'undefined' && module.exports) module.exports = { fmtProfValue, pctOf, frameColor };
