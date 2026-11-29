'use strict';
// Agent keys page (#/agent-keys, admin): one named, revocable key per host, plus the legacy shared key.
// linkCommand and keyCreator are also used by the Settings page.
// The key goes into a file (mode 0600), never onto the command line where `ps` shows it to other users.
function linkCommand(key, machine) {
  return `umask 077; echo '${key}' > ~/.pm2go-agent-key\npm2go link --hub ${location.origin} --key-file ~/.pm2go-agent-key --name ${machine || '<machine-name>'}`;
}

// keyCreator returns a form that creates a key and shows the exact pm2go link command, once.
function keyCreator(onCreated) {
  const name = h('input', { placeholder: 'Name, e.g. web-1' });
  const machine = h('input', { placeholder: 'Machine name (optional, binds the key)' });
  const days = h('input', { type: 'number', min: 0, max: 3650, value: 0, style: 'width:90px' });
  const out = h('div');
  const create = async () => {
    try {
      const body = { name: name.value.trim(), bound_machine: machine.value.trim(), expires_days: Number(days.value) || 0 };
      const r = await api('/api/agent-keys', { method: 'POST', body });
      out.replaceChildren(h('div', { class: 'sub', style: 'margin-top:12px' }, 'Run this on the host now. The key cannot be shown again.'),
        h('div', { class: 'once mono' }, linkCommand(r.key, body.bound_machine || body.name)));
      name.value = machine.value = '';
      if (onCreated) onCreated();
    } catch (e) { toast(e.message, true); }
  };
  return h('div', {}, h('div', { class: 'form' },
    h('div', {}, h('label', {}, 'Name'), name),
    h('div', {}, h('label', {}, 'Bind to machine'), machine),
    h('div', {}, h('label', {}, 'Expires in days (0 = never)'), days)),
    h('div', { style: 'margin-top:12px' }, h('button', { class: 'primary', on: { click: create } }, 'Create key')), out);
}

async function pageAgentKeys() {
  const main = shell('#/agent-keys');
  if (!can('admin')) { main.append(h('div', { class: 'empty card' }, 'Admins only')); return; }
  const list = h('div'), legacy = h('div'), secret = h('div');
  const act = async (fn, ok) => { try { const r = await fn(); if (ok) toast(typeof ok === 'function' ? ok(r) : ok); return r; } catch (e) { toast(e.message, true); } finally { load(); } };
  const stateBadge = s => badge(s, { active: 'online', retiring: 'waiting', revoked: 'offline', expired: 'offline' }[s]);

  async function load() {
    const r = await api('/api/agent-keys');
    const L = r.legacy;
    legacy.replaceChildren(!L.enabled ? h('div', { class: 'sub' }, 'The legacy shared key is disabled. Only per-host keys connect.') :
      h('div', { class: 'card', style: 'border-color:var(--warn,#c80)' },
        h('b', {}, 'Legacy shared key is still accepted. '),
        'Any host that has it can pose as any machine and it cannot be revoked per host. ',
        L.last_used_at ? `Last used ${ago(L.last_used_at)} from ${L.last_ip}, ${L.connected} connected now. ` : 'Not used since the hub started. ',
        'Link every host with its own key, then disable it. ',
        h('button', { class: 'sm danger', on: { click: () => confirm(`Disable the shared key? ${L.connected} connected agent(s) using it are disconnected.`) &&
          act(() => api('/api/agent-keys/legacy', { method: 'PUT', body: { enabled: false } }), 'Legacy key disabled') } }, 'Disable')));
    if (!L.enabled) legacy.append(h('button', { class: 'sm', style: 'margin-top:8px', on: { click: () => act(() => api('/api/agent-keys/legacy', { method: 'PUT', body: { enabled: true } }), 'Legacy key enabled') } }, 'Re-enable (not recommended)'));
    list.replaceChildren(r.keys.length ? h('div', { class: 'tablewrap' }, h('table', {},
      h('tr', {}, ['Name', 'Key', 'State', 'Machine', 'Connected', 'Last used', 'Last IP', 'Expires', 'Created', ''].map(x => h('th', {}, x))),
      r.keys.map(k => h('tr', {}, h('td', {}, k.name), h('td', { class: 'mono' }, k.prefix), h('td', {}, stateBadge(k.status)),
        h('td', {}, k.bound_machine || h('span', { class: 'sub', style: 'margin:0' }, 'binds on first use')), h('td', {}, k.connected ? 'yes' : 'no'),
        h('td', {}, k.last_used_at ? ago(k.last_used_at) : 'never'), h('td', { class: 'mono' }, k.last_ip || ''),
        h('td', {}, k.expires_at ? dt(k.expires_at) : 'never'), h('td', {}, dt(k.created_at) + (k.created_by ? ' by ' + k.created_by : '')),
        h('td', { class: 'row' }, k.status === 'active' ? [
          h('button', { class: 'sm', on: { click: async () => {
            const m = prompt('Rotate ' + k.name + ': the old key keeps working for how many minutes? (0 = revoke it now)', '60');
            if (m === null) return;
            const rr = await act(() => api('/api/agent-keys/' + k.id + '/rotate', { method: 'POST', body: { grace_minutes: Number(m) || 0 } }), 'New key created');
            if (rr) secret.replaceChildren(h('div', { class: 'sub' }, 'New key for ' + k.name + '. Run this on the host. It cannot be shown again.'),
              h('div', { class: 'once mono' }, linkCommand(rr.key, k.bound_machine || k.name)));
          } } }, 'Rotate'),
          h('button', { class: 'sm danger', on: { click: () => confirm('Revoke ' + k.name + '? Its agent is disconnected now and cannot reconnect.') &&
            act(() => api('/api/agent-keys/' + k.id + '/revoke', { method: 'POST' }), x => `Revoked, ${x.disconnected} disconnected`) } }, 'Revoke')] :
          k.status === 'retiring' ? h('button', { class: 'sm danger', on: { click: () => confirm('End the grace period of ' + k.name + ' now?') && act(() => api('/api/agent-keys/' + k.id + '/revoke', { method: 'POST' }), 'Revoked') } }, 'Revoke now') : null)))))
      : h('div', { class: 'empty card' }, 'No agent keys yet'));
  }
  main.append(h('h1', {}, 'Agent keys'),
    h('div', { class: 'sub' }, 'Each host links with its own key. A key binds to the machine name of its first connection, so a copied key cannot pose as another host. Keys are stored hashed and shown once.'),
    legacy, h('h2', {}, 'Create a key'), h('div', { class: 'card' }, keyCreator(load)), secret, h('h2', {}, 'Keys'), list);
  await load();
}
registerNav('#/agent-keys', 'Agent keys', 'admin');
registerPage('agent-keys', pageAgentKeys);
