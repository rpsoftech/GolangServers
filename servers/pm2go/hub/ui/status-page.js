'use strict';
// Public status page settings (Settings page, admins): opt in processes or server groups,
// choose the public names, title and a manual incident message. Disabled by default.
// What the public sees: name, up or down, uptime percent, last incident time.

// statusPageBody turns the form state into the PUT body: trims text and keeps only the fields of each kind.
function statusPageBody(f) {
  return {
    enabled: !!f.enabled,
    title: String(f.title || '').trim(),
    incident: String(f.incident || '').trim(),
    items: (f.items || []).map(it => ({
      kind: it.kind, server: it.kind === 'process' ? it.server : undefined, name: it.kind === 'process' ? it.name : undefined,
      group: it.kind === 'group' ? it.group : undefined, label: String(it.label || '').trim(),
    })),
  };
}
// statusChoices lists what can be added: every process of every server, and every server group.
function statusChoices(details, labels) {
  const out = [];
  for (const d of details) {
    const names = [...new Set(((d.snapshot && d.snapshot.processes) || []).map(p => p.name))].sort();
    for (const n of names) out.push({ kind: 'process', server: d.name, name: n, text: d.name + ' / ' + n });
  }
  for (const g of [...new Set((labels || []).map(l => l.group).filter(Boolean))].sort()) out.push({ kind: 'group', group: g, text: 'Group: ' + g });
  return out;
}
function statusItemText(it) { return it.kind === 'group' ? 'Group ' + it.group : it.server + ' / ' + it.name; }

async function statusPageCard() {
  const box = h('div', { class: 'card' });
  const [cfg, servers, labels] = await Promise.all([api('/api/settings/status-page'), api('/api/servers').catch(() => []), api('/api/tags').catch(() => [])]);
  const details = (await Promise.all(servers.map(s => api('/api/servers/' + encodeURIComponent(s.name)).catch(() => null)))).filter(Boolean);
  const choices = statusChoices(details, labels);
  const state = { items: (cfg.items || []).map(i => ({ ...i })) };
  const enabled = h('input', { type: 'checkbox', checked: !!cfg.enabled });
  const title = h('input', { value: cfg.title || '', maxlength: 80, placeholder: 'Status' });
  const incident = h('textarea', { rows: 3, maxlength: 500, placeholder: 'Optional message shown on top of the page, for example: Database maintenance tonight 22:00 UTC.' }, cfg.incident || '');
  const pick = h('select', {}, h('option', { value: '' }, 'Choose a process or group'), choices.map((c, i) => h('option', { value: String(i) }, c.text)));
  const label = h('input', { placeholder: 'Public name', maxlength: 60 });
  const list = h('div', {});
  const link = h('div', { class: 'sub' }, cfg.enabled ? location.origin + '/status' : 'The page is off: /status answers 404.');
  function drawList() {
    list.replaceChildren(!state.items.length ? h('div', { class: 'sub' }, 'Nothing is shown yet. The page lists only what you add here.') :
      h('div', { class: 'tablewrap' }, h('table', {}, h('thead', {}, h('tr', {}, ['Public name', 'Measured (private)', ''].map(x => h('th', {}, x)))),
        h('tbody', {}, state.items.map((it, i) => h('tr', {},
          h('td', {}, h('input', { value: it.label, maxlength: 60, 'aria-label': 'Public name', on: { input: ev => { it.label = ev.target.value; } } })),
          h('td', {}, statusItemText(it)),
          h('td', {}, h('button', { on: { click: () => { state.items.splice(i, 1); drawList(); } } }, 'Remove'))))))));
  }
  function add() {
    const c = choices[Number(pick.value)];
    if (pick.value === '' || !c) { toast('Choose a process or group first', true); return; }
    state.items.push({ kind: c.kind, server: c.server, name: c.name, group: c.group, label: label.value.trim() || (c.kind === 'group' ? c.group : c.name) });
    label.value = ''; pick.value = '';
    drawList();
  }
  async function save() {
    try {
      const saved = await api('/api/settings/status-page', { method: 'PUT', body: statusPageBody({ enabled: enabled.checked, title: title.value, incident: incident.value, items: state.items }) });
      toast('Saved');
      link.textContent = saved.enabled ? location.origin + '/status' : 'The page is off: /status answers 404.';
    } catch (e) { toast(e.message, true); }
  }
  drawList();
  box.append(
    h('div', { class: 'sub' }, 'A public page at /status, no login. It shows only the public name, up or down, uptime for 30 days and the time of the last incident. No logs, hosts, paths or metrics.'),
    h('div', { style: 'margin:8px 0' }, h('label', {}, enabled, ' Publish the status page')),
    link,
    h('div', { class: 'form', style: 'margin-top:8px' }, h('div', {}, h('label', {}, 'Page title'), title), h('div', { class: 'full' }, h('label', {}, 'Incident message'), incident)),
    h('h3', {}, 'Shown on the page'), list,
    h('div', { class: 'row', style: 'margin:8px 0' }, pick, label, h('button', { on: { click: add } }, 'Add')),
    h('div', {}, h('button', { class: 'primary', on: { click: save } }, 'Save')));
  return box;
}

if (typeof module !== 'undefined' && module.exports) module.exports = { statusPageBody, statusChoices, statusItemText };
