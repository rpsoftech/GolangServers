'use strict';
// Settings page (#/settings).
async function pageSettings() {
  const main = shell('#/settings');
  const admin = can('admin');
  const info = await api('/api/settings/info');
  const origin = location.origin;
  main.append(h('h1', {}, 'Settings'),
    !admin ? null : [h('h2', {}, 'Connect a server'), h('div', { class: 'card' }, h('div', { class: 'sub' }, 'Run on each host (needs the pm2go binary), then the host appears under Servers:'),
      h('div', { class: 'mono', style: 'user-select:all;background:var(--bg);padding:8px;border-radius:6px' }, `pm2go link --hub ${origin} --key ${info.agent_key} --name <machine-name>`))],
    !admin ? null : [h('h2', {}, 'Alert notifications'), h('div', { class: 'card' }, 'Telegram, Slack, webhook and email destinations, quiet hours and maintenance silences moved to ', h('a', { href: '#/channels' }, 'Channels'), ' and ', h('a', { href: '#/alerts' }, 'Alerts'), '.')],
    h('div', { class: 'sub', style: 'margin-top:12px' }, `Metrics, events and alert history are kept for ${info.retention_days} days.`));
}
registerNav('#/settings', 'Settings');
registerPage('settings', pageSettings);
