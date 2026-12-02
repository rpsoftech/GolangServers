'use strict';
// pm2go updates: version chip on the servers list, the Updates card of a server page,
// and the fleet page with staged rollouts (#/updates). Design: docs/knowledge-base/pm2go-ota.md.

const UPDATE_STATE_CLS = { idle: 'online', downloading: 'launching', installing: 'launching', restarting: 'launching', failed: 'errored', rolled_back: 'errored' };
const updState = s => badge((s || 'unknown').replace('_', ' '), UPDATE_STATE_CLS[s] || 'stopped');
const verLabel = v => (/^\d+$/.test(v || '') ? 'v' + v : (v || '?'));

// versionChip is shown next to the host name on the servers list.
function versionChip(s) {
  if (!s.version && !s.skew) return null;
  return h('span', { style: 'margin-left:8px' }, s.version ? h('span', { class: 'chip' }, verLabel(s.version)) : null,
    s.skew ? h('span', { class: 'chip', style: 'margin-left:4px', title: s.skew_text || '' }, h('b', {}, s.skew === 'older' ? 'protocol outdated' : 'agent newer than hub')) : null,
    s.update_available ? h('span', { class: 'chip', style: 'margin-left:4px', title: 'A newer pm2go release exists for this host' }, h('b', {}, 'update available')) : null,
    s.update_state && s.update_state !== 'idle' ? h('span', { style: 'margin-left:4px' }, updState(s.update_state)) : null);
}

async function updateAction(server, what, body, method = 'POST') {
  try {
    await api(`/api/servers/${encodeURIComponent(server)}/update/${what}`, { method, body: body || undefined });
    toast(`${what}: ok`);
    return true;
  } catch (e) { toast(`${what}: ${e.message}`, true); return false; }
}

function policyForm(server, u, done) {
  const mode = h('select', {}, ['off', 'notify', 'auto'].map(m => h('option', { value: m, selected: m === u.mode }, m)));
  const channel = h('select', {}, [['', '(this build\'s channel)'], ['PRODUCTION', 'PRODUCTION'], ['STAGING', 'STAGING'], ['DEVELOP', 'DEVELOP']].map(([v, l]) => h('option', { value: v, selected: v === '' }, l)));
  const win = h('input', { value: u.window || '', placeholder: '02:00-05:00 (empty = any time)' });
  const iv = h('input', { value: '', placeholder: 'e.g. 1h (min 5m)' });
  const modal = h('div', { class: 'modal', on: { click: e => { if (e.target === modal) modal.remove(); } } }, h('div', { class: 'card' },
    h('h1', {}, 'Update policy: ' + server),
    h('div', { class: 'form' },
      h('div', {}, h('label', {}, 'Mode (off, notify = report only, auto = install inside the window)'), mode),
      h('div', {}, h('label', {}, 'Channel'), channel),
      h('div', {}, h('label', {}, 'Window (host local time, auto only)'), win),
      h('div', {}, h('label', {}, 'Minimum time between checks'), iv)),
    h('div', { class: 'sub' }, 'The host keeps its own release source; this policy cannot change it.'),
    h('div', { class: 'row', style: 'margin-top:14px' }, h('button', { class: 'primary', on: { click: async () => {
      if (await updateAction(server, 'policy', { policy: { mode: mode.value, channel: channel.value, window: win.value.trim(), min_interval: iv.value.trim() } }, 'PUT')) { modal.remove(); done(); }
    } } }, 'Save'), h('button', { on: { click: () => modal.remove() } }, 'Cancel'))));
  document.body.append(modal);
}

// updatesCard fills container with the update status of one host.
async function updatesCard(server, container) {
  let u, view;
  try {
    const [s, all] = await Promise.all([api('/api/servers/' + encodeURIComponent(server)), api('/api/updates')]);
    u = s.update; view = all.hosts.find(x => x.name === server);
  } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); return; }
  if (!u) { container.replaceChildren(h('div', { class: 'empty card' }, 'This agent does not report update status (it runs a pm2go older than the update feature). Update it by hand once.')); return; }
  const refresh = () => updatesCard(server, container);
  const latest = view ? view.latest : 0;
  const rows = [
    ['Version', h('span', {}, verLabel(u.version), u.commit ? ` (${u.commit})` : '', ` · ${u.os}/${u.arch}`)],
    ['Channel', u.published ? u.channel : h('span', { class: 'sub', style: 'margin:0' }, 'none: development build, never updates itself')],
    ['Mode', u.mode + (u.window ? ` · window ${u.window}` : '') + ` · checks every ${u.min_interval}`],
    ['State', h('span', {}, updState(u.state), u.pending ? h('span', { style: 'margin-left:6px' }, badge('not confirmed yet', 'waiting')) : null)],
    ['Newest', latest ? h('span', {}, verLabel(String(latest)), view && view.available ? h('span', { class: 'chip', style: 'margin-left:6px' }, h('b', {}, 'update available')) : h('span', { class: 'sub', style: 'margin:0 0 0 6px' }, 'up to date'),
      u.checked_at ? h('span', { class: 'sub', style: 'margin:0 0 0 6px' }, 'checked ' + ago(u.checked_at)) : null) : 'unknown (not checked yet)'],
  ];
  if (u.error) rows.push(['Last error', h('span', { style: 'color:var(--crit)' }, u.error)]);
  if (u.check_error) rows.push(['Last check failed', u.check_error]);
  if (!u.writable) rows.push(['Install location', h('span', { style: 'color:var(--warn)' }, 'the binary\'s directory is not writable for the daemon user: updates will fail (see pm2go-ota.md, permissions)')]);
  const busy = ['downloading', 'installing', 'restarting'].includes(u.state);
  const busyOff = !s_online(view) || busy;
  const buttons = h('div', { class: 'row', style: 'margin-top:10px' },
    can('operator') ? h('button', { disabled: busyOff, on: { click: async () => { await updateAction(server, 'check'); refresh(); } } }, 'Check now') : null,
    can('operator') ? h('button', { class: view && view.available ? 'primary' : '', disabled: busyOff || !u.published, title: 'Install the newest release; applications keep running',
      on: { click: async () => { if (confirm(`Update ${server} from ${verLabel(u.version)} to ${verLabel(String(latest))}? The pm2go daemon restarts, applications keep running.`)) { await updateAction(server, 'apply', { version: latest || undefined }); refresh(); } } } }, 'Update') : null,
    can('admin') ? h('button', { disabled: busyOff || !u.can_rollback, title: 'Go back to the previous binary', on: { click: async () => { if (confirm(`Roll ${server} back to the previous version?`)) { await updateAction(server, 'rollback'); refresh(); } } } }, 'Roll back') : null,
    can('admin') ? h('button', { on: { click: () => policyForm(server, u, refresh) } }, 'Policy') : null);
  const hist = (u.history || []).slice().reverse();
  container.replaceChildren(h('div', { class: 'card' },
    h('table', {}, rows.map(([k, v]) => h('tr', {}, h('td', { class: 'sub', style: 'padding-right:16px' }, k), h('td', {}, v)))), buttons,
    hist.length ? h('div', { class: 'tablewrap', style: 'margin-top:12px' }, h('table', {},
      h('tr', {}, ['Time', 'Action', 'From', 'To', 'Result'].map(x => h('th', {}, x))),
      hist.map(e => h('tr', {}, h('td', {}, dt(e.ts)), h('td', {}, e.action), h('td', {}, verLabel(e.from)), h('td', {}, e.to ? verLabel(e.to) : ''),
        h('td', {}, e.ok ? badge('ok', 'online') : badge('failed', 'errored'), e.error ? ' ' + e.error : ''))))) : null));
}
const s_online = v => !!v && v.online;

// ---------- Updates page ----------
async function pageUpdates() {
  const main = shell('#/updates');
  const overview = h('div'), fleet = h('div'), rollout = h('div'), past = h('div');
  main.append(h('div', { class: 'row' }, h('h1', {}, 'Updates'), h('span', { class: 'right row' },
    can('operator') ? h('button', { on: { click: async () => { try { await api('/api/updates/refresh', { method: 'POST' }); toast('latest versions refreshed'); load(); } catch (e) { toast(e.message, true); } } } }, 'Look for new releases') : null)),
    h('div', { class: 'sub' }, 'Hosts update themselves from the signed release source. The hub only asks a host to update to a version; it never sends a file.'),
    overview, h('h2', {}, 'Hosts'), fleet, h('h2', {}, 'Staged rollout'), rollout, h('h2', {}, 'Earlier rollouts'), past);
  let data = null;
  async function load() {
    try { data = await api('/api/updates'); draw(); } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  function draw() {
    overview.replaceChildren(h('div', { class: 'row', style: 'gap:8px;flex-wrap:wrap' }, h('span', { class: 'chip' }, 'hub ', h('b', {}, verLabel(data.hub_version))),
      data.latest.map(l => h('span', { class: 'chip', title: l.error || '' }, `${l.channel} ${l.os}/${l.arch} `, h('b', {}, l.version ? verLabel(String(l.version)) : '?'), l.error ? ' (lookup failed)' : '')),
      h('span', { class: 'sub', style: 'margin:0' }, 'The hub itself is not updated here: pull the new image (see pm2go-deploy.md).')));
    fleet.replaceChildren(data.hosts.length ? h('div', { class: 'tablewrap' }, h('table', {},
      h('tr', {}, ['Host', 'Version', 'Channel', 'Mode', 'State', 'Newest', ''].map(x => h('th', {}, x))),
      data.hosts.map(x => h('tr', {},
        h('td', {}, h('span', { class: 'dot ' + (x.online ? 'on' : 'off') }), ' ', h('a', { href: '#/server/' + encodeURIComponent(x.name) }, x.name)),
        h('td', {}, x.known ? verLabel(x.version) : h('span', { class: 'sub', style: 'margin:0' }, verLabel(x.version) + ' (no update status)')),
        h('td', {}, x.published ? x.channel : 'dev build'), h('td', {}, x.mode || ''),
        h('td', {}, x.known ? updState(x.state) : '', x.pending ? ' ' : '', x.pending ? badge('unconfirmed', 'waiting') : null, x.error ? h('div', { class: 'sub', style: 'margin:0;color:var(--crit)' }, x.error) : null),
        h('td', {}, x.latest ? verLabel(String(x.latest)) : '', x.available ? h('span', { class: 'chip', style: 'margin-left:6px' }, h('b', {}, 'update available')) : null),
        h('td', {}, can('operator') && x.online && x.available ? h('button', { class: 'sm', on: { click: async () => { if (confirm(`Update ${x.name} to ${verLabel(String(x.latest))}?`)) { await updateAction(x.name, 'apply', { version: x.latest }); load(); } } } }, 'Update') : null))))) : h('div', { class: 'empty card' }, 'No hosts yet'));
    drawRollout();
    past.replaceChildren(data.rollouts.filter(r => r.state !== 'running').length ? h('div', { class: 'tablewrap' }, h('table', {},
      h('tr', {}, ['Started', 'Version', 'Channel', 'By', 'Result', 'Detail'].map(x => h('th', {}, x))),
      data.rollouts.filter(r => r.state !== 'running').map(r => h('tr', {}, h('td', {}, dt(r.created_at)), h('td', {}, verLabel(String(r.version))), h('td', {}, r.channel), h('td', {}, r.created_by),
        h('td', {}, badge(r.state, r.state === 'done' ? 'online' : 'errored')), h('td', {}, r.error))))) : h('div', { class: 'empty' }, 'None yet'));
  }
  function drawRollout() {
    const a = data.active;
    if (a) {
      const byBatch = {};
      a.hosts.forEach(x => { (byBatch[x.state === 'skipped' ? 'skipped' : x.batch] = byBatch[x.state === 'skipped' ? 'skipped' : x.batch] || []).push(x); });
      const label = k => k === 'skipped' ? 'Skipped' : k === '0' ? 'Canary' : 'Batch ' + k;
      rollout.replaceChildren(h('div', { class: 'card' },
        h('div', { class: 'row spread' }, h('b', {}, `Rolling out ${verLabel(String(a.version))} on ${a.channel}`),
          h('span', {}, badge(a.phase === 'batch' ? 'batch ' + a.batch_index : a.phase, 'launching'), ' ', can('admin') ? h('button', { class: 'sm', on: { click: async () => { if (confirm('Abort the rollout? Hosts that were not updated yet stay as they are.')) { try { await api(`/api/updates/rollouts/${a.id}/abort`, { method: 'POST' }); load(); } catch (e) { toast(e.message, true); } } } } }, 'Abort') : null)),
        h('div', { class: 'sub' }, `Started by ${a.created_by} ${ago(a.created_at)} · canary ${a.canary} · batches of ${a.batch_percent}% · soak ${fmtDur(a.soak_s * 1000)}. The first failure aborts the rollout.`),
        Object.keys(byBatch).sort().map(k => h('div', { style: 'margin-top:8px' }, h('b', {}, label(k)), ' ',
          byBatch[k].map(x => h('span', { class: 'chip', style: 'margin-right:4px', title: x.error || '' }, x.host + ' ', badge(x.state, x.state === 'updated' ? 'online' : x.state === 'failed' ? 'errored' : x.state === 'sent' ? 'launching' : 'stopped')))))));
      return;
    }
    if (!can('admin')) { rollout.replaceChildren(h('div', { class: 'empty card' }, 'No rollout running. Admins can start one.')); return; }
    const newest = Math.max(0, ...data.hosts.map(x => x.latest || 0));
    const version = h('input', { type: 'number', value: newest || '', min: 1 });
    const channel = h('select', {}, data.channels.map(c => h('option', { value: c, selected: c === 'STAGING' }, c)));
    const canary = h('select', {}, [h('option', { value: '' }, '(first eligible host)'), data.hosts.filter(x => x.online && x.published).map(x => h('option', { value: x.name }, x.name))]);
    const pct = h('input', { type: 'number', value: 25, min: 1, max: 100 });
    const soak = h('input', { type: 'number', value: 300, min: 0 });
    rollout.replaceChildren(h('div', { class: 'card' },
      h('div', { class: 'form' }, h('div', {}, h('label', {}, 'Version'), version), h('div', {}, h('label', {}, 'Channel'), channel), h('div', {}, h('label', {}, 'Canary host'), canary),
        h('div', {}, h('label', {}, 'Batch size (% of hosts)'), pct), h('div', {}, h('label', {}, 'Canary soak time (seconds)'), soak)),
      h('div', { class: 'sub' }, 'The canary updates first and must stay connected and healthy for the soak time. Then the other hosts follow in batches. The first failure stops the rollout.'),
      h('div', { class: 'row', style: 'margin-top:10px' }, h('button', { class: 'primary', on: { click: async () => {
        if (!confirm(`Start a rollout of v${version.value} on ${channel.value}?`)) return;
        try { await api('/api/updates/rollouts', { method: 'POST', body: { version: Number(version.value), channel: channel.value, canary: canary.value, batch_percent: Number(pct.value), soak_s: Number(soak.value) } }); toast('rollout started'); load(); }
        catch (e) { toast(e.message, true); } } } }, 'Start rollout'))));
  }
  await load();
  timers.push(setInterval(load, 4000));
}
registerNav('#/updates', 'Updates');
registerPage('updates', pageUpdates);
if (typeof module !== 'undefined' && module.exports) module.exports = { versionChip };
