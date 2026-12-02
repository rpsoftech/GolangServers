'use strict';
// Alert channels (#/channels, admin): Telegram, Slack, webhook and email destinations with quiet hours.
// Secrets are write-only: the server only says whether one is set; a blank field keeps the stored value.
const CHANNEL_KINDS = { telegram: 'Telegram', slack: 'Slack', webhook: 'Webhook', email: 'Email' };
const LEVELS = ['info', 'warning', 'critical'];

function channelTarget(c) {
  switch (c.kind) {
    case 'telegram': return 'chat ' + c.chat_id + (c.bot_token_set ? '' : ' (no token)');
    case 'slack': case 'webhook': return c.url_host || '(no URL)';
    case 'email': return (c.to || []).join(', ') + ' via ' + c.smtp_host + ':' + c.smtp_port;
  }
  return '';
}

async function pageChannels() {
  if (!can('admin')) { shell('#/channels').append(h('div', { class: 'empty card' }, 'Admins only')); return; }
  const main = shell('#/channels');
  const box = h('div');
  async function load() {
    try {
      const list = await api('/api/channels');
      box.replaceChildren(list.length ? h('div', { class: 'tablewrap' }, h('table', {},
        h('tr', {}, ['On', 'Name', 'Kind', 'Target', 'Min level', 'Quiet hours', 'Last delivery', ''].map(x => h('th', {}, x))),
        list.map(c => h('tr', {},
          h('td', {}, h('input', { type: 'checkbox', checked: c.enabled, on: { change: async e => {
            try { await api('/api/channels/' + c.id, { method: 'PUT', body: { ...c, enabled: e.target.checked } }); } catch (x) { toast(x.message, true); load(); } } } })),
          h('td', {}, c.name), h('td', {}, CHANNEL_KINDS[c.kind] || c.kind), h('td', { class: 'mono' }, channelTarget(c)), h('td', {}, badge(c.min_level)),
          h('td', {}, c.quiet_hours ? `${c.quiet_hours.start}-${c.quiet_hours.end} ${c.quiet_hours.tz}, only ${c.quiet_hours.min_level}+` : '–'),
          h('td', {}, c.last_delivery ? [badge(c.last_delivery.status, c.last_delivery.status === 'ok' ? 'online' : c.last_delivery.status === 'failed' ? 'errored' : 'stopped'), ' ', ago(c.last_delivery.ts),
            c.last_delivery.error ? h('div', { class: 'sub', style: 'margin:0' }, c.last_delivery.error) : null] : '–'),
          h('td', { class: 'row' },
            h('button', { class: 'sm', on: { click: async () => { try { await api('/api/channels/' + c.id + '/test', { method: 'POST' }); toast('Test sent to ' + c.name); } catch (e) { toast(e.message, true); } load(); } } }, 'Send test'),
            h('button', { class: 'sm', on: { click: () => channelForm(c, load) } }, 'Edit'),
            h('button', { class: 'sm danger', on: { click: async () => { if (confirm('Delete channel ' + c.name + '? Rules that name it will no longer send there.')) { await api('/api/channels/' + c.id, { method: 'DELETE' }); load(); } } } }, 'Delete')))))) :
        h('div', { class: 'empty card' }, 'No channels yet. Add one to receive alerts.'));
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  main.append(h('div', { class: 'row' }, h('h1', {}, 'Alert channels'), h('span', { class: 'right' }, h('button', { class: 'primary', on: { click: () => channelForm(null, load) } }, 'New channel'))),
    h('div', { class: 'sub' }, 'Where alerts go. A rule can name channels, or send to every channel whose minimum level allows it. Tokens, URLs and passwords are never shown again after saving.'), box);
  every(10000, load);
}

function channelForm(c, done) {
  const edit = !!c;
  const x = c || { kind: 'telegram', name: '', enabled: true, min_level: 'warning' };
  const f = {};
  const text = (k, label, opts = {}) => { f[k] = h('input', { type: opts.type || 'text', value: opts.type === 'password' ? '' : (x[k] ?? ''), placeholder: opts.ph || '', autocomplete: 'off' }); return h('div', { class: opts.full ? 'full' : '' }, h('label', {}, label), f[k]); };
  const secret = (k, label, isSet, ph) => text(k, label, { type: 'password', ph: isSet ? '•••••••• (saved, leave blank to keep)' : ph, full: true });
  f.kind = h('select', { disabled: edit, on: { change: draw } }, Object.entries(CHANNEL_KINDS).map(([k, l]) => h('option', { value: k, selected: k === x.kind }, l)));
  f.enabled = h('input', { type: 'checkbox', checked: x.enabled });
  f.min_level = h('select', {}, LEVELS.map(l => h('option', { value: l, selected: l === x.min_level }, l)));
  const q = x.quiet_hours || { tz: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC', start: '22:00', end: '07:00', min_level: 'critical' };
  f.qh = h('input', { type: 'checkbox', checked: !!x.quiet_hours, on: { change: drawQ } });
  f.q_tz = h('input', { value: q.tz }); f.q_start = h('input', { type: 'time', value: q.start }); f.q_end = h('input', { type: 'time', value: q.end });
  f.q_level = h('select', {}, LEVELS.map(l => h('option', { value: l, selected: l === q.min_level }, l)));
  f.security = h('select', {}, [['starttls', 'STARTTLS (587)'], ['tls', 'TLS (465)'], ['none', 'none (25, plain)']].map(([v, l]) => h('option', { value: v, selected: v === (x.smtp_security || 'starttls') }, l)));
  f.clear_secret = h('input', { type: 'checkbox' });
  const kindBox = h('div', { class: 'form full', style: 'grid-column:1/-1' }), qBox = h('div', { class: 'form full', style: 'grid-column:1/-1' });
  function draw() {
    const k = f.kind.value;
    kindBox.replaceChildren(...({
      telegram: () => [text('chat_id', 'Chat ID (user, group or channel the bot can write to)'), secret('bot_token', 'Bot token', x.bot_token_set, 'From @BotFather')],
      slack: () => [secret('url', 'Incoming webhook URL', x.url_set, 'https://hooks.slack.com/services/...')],
      webhook: () => [secret('url', 'URL (receives a JSON POST)', x.url_set, 'https://example.com/hook'), secret('secret', 'Signing secret (HMAC-SHA256 in header X-Pm2go-Signature, optional)', x.secret_set, 'leave empty for unsigned'),
        edit && x.secret_set ? h('div', { class: 'full' }, h('label', { class: 'check' }, f.clear_secret, 'Remove the signing secret')) : null],
      email: () => [text('smtp_host', 'SMTP host'), text('smtp_port', 'Port (empty = default for the mode)', { type: 'number' }), h('div', {}, h('label', {}, 'Security'), f.security),
        text('smtp_user', 'SMTP user (empty = no login)'), secret('smtp_password', 'SMTP password', x.smtp_password_set, ''), text('from', 'From address'), text('to', 'To addresses (comma separated)', { full: true })],
    })[k]());
    if (k === 'email' && edit) f.to.value = (x.to || []).join(', ');
  }
  function drawQ() {
    qBox.replaceChildren(...(f.qh.checked ? [h('div', {}, h('label', {}, 'Time zone (IANA name)'), f.q_tz), h('div', {}, h('label', {}, 'From'), f.q_start), h('div', {}, h('label', {}, 'Until'), f.q_end),
      h('div', {}, h('label', {}, 'During the window only send'), f.q_level)] : []));
  }
  const modal = h('div', { class: 'modal', on: { click: e => { if (e.target === modal) modal.remove(); } } }, h('div', { class: 'card' },
    h('h1', {}, edit ? 'Edit channel' : 'New channel'),
    h('div', { class: 'form' }, h('div', {}, h('label', {}, 'Kind'), f.kind), text('name', 'Name'), h('div', {}, h('label', {}, 'Minimum level'), f.min_level),
      h('div', { class: 'full' }, h('label', { class: 'check' }, f.enabled, 'Enabled'), h('label', { class: 'check' }, f.qh, 'Quiet hours: below the chosen level nothing is sent in this window')), qBox, kindBox),
    h('div', { class: 'row', style: 'margin-top:14px' }, h('button', { class: 'primary', on: { click: async () => {
      const body = { kind: f.kind.value, name: f.name.value.trim(), enabled: f.enabled.checked, min_level: f.min_level.value };
      for (const k of ['chat_id', 'bot_token', 'url', 'secret', 'smtp_host', 'smtp_user', 'smtp_password', 'from']) if (f[k] && kindBox.contains(f[k])) body[k] = f[k].value.trim();
      if (f.smtp_port && kindBox.contains(f.smtp_port)) body.smtp_port = Number(f.smtp_port.value) || 0;
      if (f.kind.value === 'email') { body.smtp_security = f.security.value; body.to = f.to.value.split(',').map(s => s.trim()).filter(Boolean); }
      if (f.clear_secret.checked) body.clear_secret = true;
      if (f.qh.checked) body.quiet_hours = { tz: f.q_tz.value.trim(), start: f.q_start.value, end: f.q_end.value, min_level: f.q_level.value };
      try { await api(edit ? '/api/channels/' + c.id : '/api/channels', { method: edit ? 'PUT' : 'POST', body }); modal.remove(); done(); }
      catch (e) { toast(e.message, true); } } } }, 'Save'), h('button', { on: { click: () => modal.remove() } }, 'Cancel'))));
  document.body.append(modal);
  draw(); drawQ();
}
registerNav('#/channels', 'Channels', 'admin');
registerPage('channels', pageChannels);
