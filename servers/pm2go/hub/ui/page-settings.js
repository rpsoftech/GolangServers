'use strict';
// Settings page (#/settings).
async function pageSettings() {
  const main = shell('#/settings');
  const admin = can('admin');
  const info = await api('/api/settings/info');
  const origin = location.origin;
  main.append(h('h1', {}, 'Settings'),
    ...(!admin ? [] : [h('h2', {}, 'Connect a server'), h('div', { class: 'card' }, h('div', { class: 'sub' }, 'Create a key for the host, then run the command it shows (needs the pm2go binary). Keys are managed under ', h('a', { href: '#/agent-keys' }, 'Agent keys'), '.'),
      keyCreator(), info.legacy_agent_key_enabled ? h('div', { class: 'sub', style: 'margin-top:12px' }, 'The legacy shared key is still accepted; disable it under Agent keys once every host has its own key.') : null)]),
    ...(!admin ? [] : [h('h2', {}, 'Alert notifications'), h('div', { class: 'card' }, 'Telegram, Slack, webhook and email destinations, quiet hours and maintenance silences moved to ', h('a', { href: '#/channels' }, 'Channels'), ' and ', h('a', { href: '#/alerts' }, 'Alerts'), '.')]),
    ...(!admin ? [] : [h('h2', {}, 'Operations'), await opsCard()]),
    h('div', { class: 'sub', style: 'margin-top:12px' }, `Metrics, events and alert history are kept for ${info.retention_days} days.`));
}
registerNav('#/settings', 'Settings');
registerPage('settings', pageSettings);

// Operations card: hub name prefix and the dead man's switch (heartbeat). The URLs are write-only secrets.
async function opsCard() {
  const o = await api('/api/settings/ops');
  const name = h('input', { value: o.hub_name || '', placeholder: o.hub_name_effective + ' (default: host name)' });
  const url = h('input', { type: 'password', autocomplete: 'off', placeholder: o.heartbeat_url_set ? '•••••••• (saved, leave blank to keep)' : 'https://uptime.example.com/api/push/TOKEN?status=up' });
  const burl = h('input', { type: 'password', autocomplete: 'off', placeholder: o.heartbeat_backup_url_set ? '•••••••• (saved, leave blank to keep)' : 'push URL pinged after each good backup' });
  const iv = h('input', { type: 'number', min: 5, max: 3600, value: o.heartbeat_interval, style: 'width:90px' });
  const when = h('select', {}, ['healthy', 'always'].map(w => h('option', { value: w, selected: w === o.heartbeat_when }, w)));
  const st = o.status.main || {};
  const stText = !o.heartbeat_url_set ? 'Heartbeat is not set.'
    : `Heartbeat to ${o.heartbeat_url_host || 'monitor'}: ` + (st.last_ok ? 'last ok ' + new Date(st.last_ok).toLocaleString() : 'no successful ping yet')
      + (st.skipped ? '; not sent, hub unhealthy: ' + st.skipped : '') + (st.last_error ? '; last error: ' + st.last_error : '');
  const save = async clear => {
    const body = { hub_name: name.value, heartbeat_interval: Number(iv.value) || 0, heartbeat_when: when.value };
    if (url.value) body.heartbeat_url = url.value;
    if (burl.value) body.heartbeat_backup_url = burl.value;
    if (clear === 'main') body.clear_heartbeat_url = true;
    if (clear === 'backup') body.clear_heartbeat_backup_url = true;
    try { await api('/api/settings/ops', { method: 'PUT', body }); toast('saved'); route(); } catch (e) { toast(e.message, true); }
  };
  return h('div', { class: 'card' },
    h('div', { class: 'sub' }, 'The hub name is put in front of every notification so staging and production can share a chat. The heartbeat URL is a push monitor on another server (for example Uptime Kuma); it is pinged only while the hub is healthy, and the monitor alerts you when the pings stop. URLs are never shown again after saving.'),
    h('div', { class: 'form' },
      h('div', {}, h('label', {}, 'Hub name'), name),
      h('div', { class: 'full' }, h('label', {}, 'Heartbeat URL'), url),
      h('div', {}, h('label', {}, 'Interval (seconds)'), iv),
      h('div', {}, h('label', {}, 'Ping when'), when),
      h('div', { class: 'full' }, h('label', {}, 'Backup heartbeat URL'), burl)),
    h('div', { class: 'sub', style: 'margin:8px 0' }, stText),
    h('div', {}, h('button', { class: 'primary', on: { click: () => save() } }, 'Save'),
      o.heartbeat_url_set ? h('button', { on: { click: () => save('main') } }, 'Remove heartbeat URL') : null,
      o.heartbeat_backup_url_set ? h('button', { on: { click: () => save('backup') } }, 'Remove backup URL') : null));
}
