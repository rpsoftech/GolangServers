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
    ...(!admin ? [] : [backupSection()]), // backup.js
    h('div', { class: 'sub', style: 'margin-top:12px' }, `Metrics, events and alert history are kept for ${info.retention_days} days.`));
}
registerNav('#/settings', 'Settings');
registerPage('settings', pageSettings);
