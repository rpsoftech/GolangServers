'use strict';
// Logs page (#/logs): search the stored history of process logs (logs.db), by server, process,
// time range, text, stream, errors only. Opens with ?server=&proc=&q=&stream=&errors=1&range=&fp= in
// the hash, which is how issues link to their lines. All text is added with textContent (h()); log
// lines are untrusted.
const LOG_ERR_RE = /\b(error|fatal|panic|exception|traceback|uncaught|unhandled|segfault)\b/i;
const LOG_RANGES = { '15m': 15 * 60e3, '1h': 3600e3, '6h': 6 * 3600e3, '24h': 24 * 3600e3, '3d': 3 * 86400e3, all: 0 };

// logTerms mirrors the server's term parser: words and "quoted phrases".
function logTerms(q) {
  const out = []; let cur = '', inQ = false;
  const end = () => { if (cur.trim()) out.push(cur.trim()); cur = ''; };
  for (const c of q) {
    if (c === '"') { end(); inQ = !inQ; } else if (!inQ && /\s/.test(c)) end(); else cur += c;
  }
  end();
  return out.slice(0, 8);
}
// highlight returns DOM nodes for text with every term wrapped in <mark>.
function highlight(text, terms) {
  if (!terms.length) return [text];
  const low = text.toLowerCase(), marks = [];
  for (const t of terms) {
    const lt = t.toLowerCase();
    for (let i = low.indexOf(lt); i >= 0; i = low.indexOf(lt, i + lt.length)) marks.push([i, i + lt.length]);
  }
  marks.sort((a, b) => a[0] - b[0]);
  const out = []; let pos = 0;
  for (const [a, b] of marks) {
    if (a < pos) { if (b > pos) { out[out.length - 1].textContent += text.slice(pos, b); pos = b; } continue; }
    if (a > pos) out.push(text.slice(pos, a));
    out.push(h('mark', {}, text.slice(a, b))); pos = b;
  }
  if (pos < text.length) out.push(text.slice(pos));
  return out;
}

async function pageLogs() {
  const main = shell('#/logs');
  const hq = hashQuery();
  const f = { server: hq.get('server') || '', proc: hq.get('proc') || '', q: hq.get('q') || '', stream: hq.get('stream') || '',
    errors: hq.get('errors') === '1', range: hq.get('range') || '1h', from: hq.get('from') || '', to: hq.get('to') || '', fp: hq.get('fp') || '' };
  let sources = [], terms = [], nextBefore = 0, loading = false, ws = null, follow = false, newest = 0, gen = 0;
  const seen = new Set();

  const serverSel = h('select', { title: 'Server' }), procSel = h('select', { title: 'Process' });
  const rangeSel = h('select', { title: 'Time range' }, [...Object.keys(LOG_RANGES), 'custom'].map(r => h('option', { value: r }, r === 'all' ? 'all time' : r === 'custom' ? 'custom…' : 'last ' + r)));
  const fromIn = h('input', { type: 'datetime-local', title: 'From' }), toIn = h('input', { type: 'datetime-local', title: 'To' });
  const qIn = h('input', { type: 'search', placeholder: 'Search text, "exact phrase"', value: f.q });
  const streamSel = h('select', { title: 'Stream' }, [['', 'all streams'], ['out', 'stdout'], ['err', 'stderr'], ['hub', 'hub notes']].map(([v, l]) => h('option', { value: v }, l)));
  const errBox = h('input', { type: 'checkbox' }), followBox = h('input', { type: 'checkbox' });
  const view = h('div', { class: 'logs logview' }), ctxBox = h('div'), stats = h('div', { class: 'stat' }), fpNote = h('span');
  errBox.checked = f.errors; streamSel.value = f.stream; rangeSel.value = LOG_RANGES[f.range] !== undefined ? f.range : (f.from || f.to ? 'custom' : '1h');
  const toLocal = ms => { const d = new Date(+ms - new Date().getTimezoneOffset() * 60000); return isNaN(d) ? '' : d.toISOString().slice(0, 16); };
  if (f.from) fromIn.value = toLocal(f.from);
  if (f.to) toIn.value = toLocal(f.to);

  function fillServers() {
    const names = [...new Set(sources.map(s => s.server))].sort();
    serverSel.replaceChildren(h('option', { value: '' }, 'all servers'), ...names.map(n => h('option', { value: n }, n)));
    if (f.server && !names.includes(f.server)) serverSel.append(h('option', { value: f.server }, f.server));
    serverSel.value = f.server; fillProcs();
  }
  function fillProcs() {
    const names = [...new Set(sources.filter(s => !f.server || s.server === f.server).map(s => s.name))].sort();
    procSel.replaceChildren(h('option', { value: '' }, 'all processes'), ...names.map(n => h('option', { value: n }, n)));
    if (f.proc && !names.includes(f.proc)) procSel.append(h('option', { value: f.proc }, f.proc));
    procSel.value = f.proc;
  }
  function readForm() {
    f.server = serverSel.value; f.proc = procSel.value; f.q = qIn.value.trim(); f.stream = streamSel.value; f.errors = errBox.checked; f.range = rangeSel.value;
    f.from = f.range === 'custom' && fromIn.value ? String(new Date(fromIn.value).getTime()) : '';
    f.to = f.range === 'custom' && toIn.value ? String(new Date(toIn.value).getTime()) : '';
  }
  function params(extra) {
    const p = new URLSearchParams();
    if (f.server) p.set('server', f.server);
    if (f.proc) p.set('proc', f.proc);
    if (f.q) p.set('q', f.q);
    if (f.stream) p.set('stream', f.stream);
    if (f.errors) p.set('errors', '1');
    if (f.fp) p.set('fp', f.fp);
    let from = f.from, to = f.to;
    if (f.range !== 'custom' && LOG_RANGES[f.range]) from = String(Date.now() - LOG_RANGES[f.range]);
    if (from) p.set('from', from);
    if (to) p.set('to', to);
    for (const [k, v] of Object.entries(extra || {})) p.set(k, v);
    return p;
  }
  function lineEl(r, withCtx) {
    const isErr = r.error || r.stream === 'err';
    const src = f.proc ? null : h('span', { class: 'src' }, (f.server ? '' : r.server + '/') + r.name);
    return h('div', { class: 'l' + (r.stream === 'hub' ? ' hub' : isErr ? ' err' : ''), 'data-id': r.id || '' },
      h('span', { class: 'ts' }, dt(r.ts) + ' '), src, highlight(r.line, terms),
      withCtx && r.id ? h('button', { class: 'sm ctx', title: 'Show the lines around this one', on: { click: () => showContext(r) } }, 'context') : null);
  }
  const atBottom = () => view.scrollTop + view.clientHeight >= view.scrollHeight - 30;

  async function search(reset) {
    if (loading) return;
    loading = true; const my = ++gen;
    try {
      const p = await api('/api/logs/search?' + params({ limit: 200, ...(reset || !nextBefore ? {} : { before_id: nextBefore }) }));
      if (my !== gen) return;
      terms = p.terms || logTerms(f.q);
      const rows = p.lines.slice().reverse();
      if (reset) {
        view.replaceChildren(...rows.map(r => lineEl(r, true)));
        if (!rows.length) view.append(h('div', { class: 'ts' }, 'No stored lines match. Lines are kept for the retention period (see below).'));
        view.scrollTop = view.scrollHeight;
        newest = p.lines.length ? p.lines[0].ts : 0;
        seen.clear();
        for (const r of p.lines.slice(0, 300)) seen.add(r.ts + '|' + r.line);
      } else {
        const before = view.scrollHeight - view.scrollTop;
        view.prepend(...rows.map(r => lineEl(r, true)));
        view.scrollTop = view.scrollHeight - before; // keep the line the reader was on
      }
      nextBefore = p.next_before_id;
      older.style.display = nextBefore ? '' : 'none';
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); } finally { loading = false; }
  }
  const older = h('button', { class: 'sm', style: 'display:none', on: { click: () => search(false) } }, 'Load older lines');
  view.addEventListener('scroll', () => { if (view.scrollTop < 30 && nextBefore && !loading) search(false); });

  // ---- live follow ----
  function liveMatches(m) {
    if (f.server && m.server !== f.server) return false;
    if (f.proc && m.name !== f.proc) return false;
    if (f.stream && m.stream !== f.stream) return false;
    if (f.errors && !LOG_ERR_RE.test(m.line)) return false;
    const low = m.line.toLowerCase();
    return logTerms(f.q).every(t => low.includes(t.toLowerCase()));
  }
  function stopLive() { if (ws) { const i = sockets.indexOf(ws); if (i >= 0) sockets.splice(i, 1); ws.close(); ws = null; } }
  function startLive() {
    stopLive();
    if (!follow || !f.server || f.fp || f.to) return;
    ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/logs/ws?server=${encodeURIComponent(f.server)}&proc=${encodeURIComponent(f.proc)}`);
    sockets.push(ws);
    ws.onmessage = ev => {
      const m = JSON.parse(ev.data);
      if (!liveMatches(m) || seen.has(m.ts + '|' + m.line)) return;
      seen.add(m.ts + '|' + m.line);
      const stick = atBottom();
      view.append(lineEl({ ts: m.ts, server: m.server, name: m.name, stream: m.stream, line: m.line, error: LOG_ERR_RE.test(m.line) }, false));
      while (view.childElementCount > 3000) view.firstChild.remove();
      if (stick) view.scrollTop = view.scrollHeight;
    };
  }
  function syncLiveControls() {
    const can_ = !!f.server && !f.fp && !f.to;
    followBox.disabled = !can_;
    followBox.parentElement.title = can_ ? 'Append new lines as they arrive' : 'Pick a server, and no end time or issue filter, to follow live';
    if (!can_) { follow = false; followBox.checked = false; }
  }

  function apply() {
    readForm(); syncLiveControls();
    const keep = new URLSearchParams(params()); keep.delete('from'); keep.delete('to');
    const share = new URLSearchParams(); for (const [k, v] of keep) share.set(k, v);
    share.set('range', f.range); if (f.range === 'custom') { if (f.from) share.set('from', f.from); if (f.to) share.set('to', f.to); }
    history.replaceState(null, '', '#/logs?' + share);
    fpNote.replaceChildren(...(f.fp ? [h('span', { class: 'badge waiting' }, 'one issue'), h('button', { class: 'sm', on: { click: () => { f.fp = ''; apply(); } } }, 'clear issue filter')] : []));
    search(true).then(startLive);
  }
  async function showContext(r) {
    try {
      const c = await api(`/api/logs/context?id=${r.id}&n=25`);
      const box = h('div', { class: 'logs' }, c.lines.map(x => h('div', { class: (x.id === r.id ? 'pick ' : '') + (x.error || x.stream === 'err' ? 'err' : '') },
        h('span', { class: 'ts' }, dt(x.ts) + ' '), highlight(x.line, terms))));
      ctxBox.replaceChildren(h('div', { class: 'logctx card' }, h('div', { class: 'row', style: 'margin-bottom:8px' },
        h('b', {}, `Around line ${r.id} in ${r.server}/${r.name}`), h('span', { class: 'right' }, h('button', { class: 'sm', on: { click: () => ctxBox.replaceChildren() } }, 'Close'))), box));
      const pick = box.querySelector('.pick'); if (pick) box.scrollTop = pick.offsetTop - 100;
      ctxBox.scrollIntoView({ block: 'nearest' });
    } catch (e) { toast(e.message, true); }
  }
  async function loadStats() {
    try {
      const s = await api('/api/logs/stats');
      sources = s.sources || [];
      const bad = s.dropped_lines > 0;
      stats.replaceChildren(h('span', {}, `Stored: `, h('b', {}, s.rows.toLocaleString() + ' lines'), ` (${fmtBytes(s.data_bytes)}, file ${fmtBytes(s.file_bytes)}), oldest ${s.oldest_ts ? dt(s.oldest_ts) : 'n/a'}. `,
        `Kept ${s.retention_days} days or ${s.max_mb} MB. Limit ${s.rate_per_sec} lines/s per process. `,
        h('span', { class: bad ? 'bad' : '' }, `Dropped since hub start: ${s.dropped_lines} (${s.dropped_rate_limited} over the rate limit, ${s.dropped_queue_full} queue full).`),
        s.write_errors ? h('span', { class: 'bad' }, ` Write errors: ${s.write_errors}.`) : null, ' ',
        can('admin') ? [h('button', { class: 'sm', on: { click: setRetention.bind(null, s) } }, 'Retention…'), ' ',
          h('button', { class: 'sm', on: { click: deleteLogs } }, 'Delete stored logs…')] : null));
      return s;
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  async function setRetention(s) {
    const days = parseInt(prompt('Keep logs for how many days? (logs can contain secrets printed by your apps)', String(s.retention_days)), 10);
    if (!(days >= 1)) return;
    const mb = parseInt(prompt('Maximum size of the log database in MB', String(s.max_mb)), 10);
    if (!(mb >= 16)) return;
    try { await api('/api/logs/retention', { method: 'PUT', body: { days, max_mb: mb } }); toast('retention saved'); loadStats(); } catch (e) { toast(e.message, true); }
  }
  async function deleteLogs() {
    const scope = f.server ? (f.proc ? `${f.server}/${f.proc}` : f.server) : 'ALL servers';
    if (!confirm(`Permanently delete every stored log line of ${scope}? This cannot be undone.`)) return;
    const p = new URLSearchParams(); if (f.server) p.set('server', f.server); if (f.proc) p.set('proc', f.proc); if (!f.server) p.set('all', '1');
    try { const r = await api('/api/logs?' + p, { method: 'DELETE' }); toast(`deleted ${r.deleted} lines`); await loadStats(); fillServers(); apply(); } catch (e) { toast(e.message, true); }
  }
  function jumpLive() {
    f.range = LOG_RANGES[f.range] ? f.range : '1h'; rangeSel.value = f.range; fromIn.value = toIn.value = ''; f.fp = '';
    if (f.server) { follow = true; followBox.checked = true; }
    apply();
  }

  const go = () => apply();
  for (const el of [serverSel, procSel, rangeSel, streamSel, errBox]) el.addEventListener('change', () => { if (el === serverSel) { f.server = serverSel.value; f.proc = ''; fillProcs(); } go(); });
  for (const el of [fromIn, toIn]) el.addEventListener('change', go);
  followBox.addEventListener('change', () => { follow = followBox.checked; if (follow) jumpLive(); else stopLive(); });
  qIn.addEventListener('keydown', e => { if (e.key === 'Enter') go(); });

  main.append(h('h1', {}, 'Logs'), h('div', { class: 'sub' }, 'Stored history of process output. Stored lines can contain secrets your apps print: viewers can read them.'),
    h('div', { class: 'logbar' }, serverSel, procSel, rangeSel, fromIn, toIn, qIn, streamSel,
      h('label', { class: 'check', style: 'margin:0' }, errBox, 'errors only'), h('button', { on: { click: go } }, 'Search'),
      h('label', { class: 'check', style: 'margin:0' }, followBox, 'follow live'), h('button', { on: { click: jumpLive } }, 'Jump to live'), fpNote),
    h('div', { class: 'row', style: 'margin-bottom:6px' }, older), view, stats, ctxBox);
  await loadStats();
  fillServers();
  timers.push(setInterval(loadStats, 30000));
  apply();
}
registerNav('#/logs', 'Logs');
registerPage('logs', pageLogs);
if (typeof module !== 'undefined' && module.exports) module.exports = { logTerms, highlight, LOG_ERR_RE, LOG_RANGES };
