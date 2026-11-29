'use strict';
// Backup section of the Settings page (admins): last backups, "Back up now", download, schedule.
// Archives hold secrets (session secret, password hashes, channel tokens): keep them private.
function backupBytes(n) {
  if (!n) return '0 B';
  const u = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i ? n.toFixed(1) : n) + ' ' + u[i];
}
function backupSection() {
  const box = h('div', { class: 'card' });
  const schedule = h('input', { placeholder: 'daily 03:00 or every 6h (empty = off)' });
  const keep = h('input', { type: 'number', min: 1, max: 8760, style: 'width:90px' });
  const maxAge = h('input', { placeholder: '36h', style: 'width:90px' });
  const hb = h('input', { placeholder: 'Heartbeat URL (kept secret, only pinged after a good backup)' });
  async function load() {
    try {
      const d = await api('/api/backups');
      const s = d.settings;
      schedule.value = s.schedule; keep.value = s.keep_hours; maxAge.value = s.max_age;
      hb.placeholder = s.heartbeat_set ? 'Heartbeat URL is set (type a new one to replace, - to remove)' : hb.placeholder;
      const good = d.last_good;
      box.replaceChildren(
        ...(d.stale ? [h('div', { class: 'alert critical' }, badge('critical'), h('b', {}, 'No recent good backup'), h('span', { class: 'd' }, good ? 'The last good backup is ' + ago(good.finished_at) + '.' : 'No good backup exists yet.'))] : []),
        h('div', { class: 'sub' }, good ? 'Last good backup ' + ago(good.finished_at) + ', ' + backupBytes(good.bytes) + '.' : 'No good backup yet.',
          ' Archives contain secrets: store them private and encrypted.'),
        h('div', { class: 'row', style: 'margin:8px 0' }, h('button', { class: 'primary', on: { click: async (ev) => {
          ev.target.disabled = true;
          try { await api('/api/backups', { method: 'POST' }); toast('Backup done'); } catch (e) { toast(e.message, true); }
          load();
        } } }, 'Back up now')),
        h('div', { class: 'tablewrap' }, h('table', {}, h('thead', {}, h('tr', {}, ['When', 'Kind', 'Status', 'Size', 'Files', ''].map(x => h('th', {}, x)))),
          h('tbody', {}, d.runs.slice(0, 15).map(r => h('tr', {}, h('td', {}, new Date(r.started_at).toLocaleString()), h('td', {}, r.kind),
            h('td', {}, badge(r.status, r.status === 'ok' ? 'ok' : r.status === 'running' ? 'info' : 'critical'), ...(r.error ? [h('div', { class: 'sub' }, r.error)] : [])),
            h('td', {}, r.status === 'ok' ? backupBytes(r.bytes) : ''), h('td', {}, r.status === 'ok' ? String(r.files) : ''),
            h('td', {}, r.status === 'ok' ? h('a', { href: '/api/backups/' + r.id + '/download', download: '' }, 'Download') : '')))))),
        h('h2', {}, 'Schedule'),
        h('div', { class: 'form' }, h('div', {}, h('label', {}, 'Schedule'), schedule), h('div', {}, h('label', {}, 'Keep every backup of the last hours'), keep),
          h('div', {}, h('label', {}, 'Warn after (backup_max_age)'), maxAge), h('div', {}, h('label', {}, 'Heartbeat URL'), hb)),
        h('div', { class: 'sub' }, 'Older backups thin out: one per day for 7 days, one per week for 5 weeks, one per month for 12 months, one per year.'),
        h('div', { style: 'margin-top:12px' }, h('button', { class: 'primary', on: { click: save } }, 'Save schedule')));
    } catch (e) { box.replaceChildren(h('div', { class: 'sub' }, e.message)); }
  }
  async function save() {
    try {
      const body = { schedule: schedule.value.trim(), keep_hours: Number(keep.value), max_age: maxAge.value.trim() };
      if (hb.value.trim() === '-') body.heartbeat_url = ''; else if (hb.value.trim()) body.heartbeat_url = hb.value.trim();
      await api('/api/backups/settings', { method: 'PUT', body });
      hb.value = '';
      toast('Saved');
      load();
    } catch (e) { toast(e.message, true); }
  }
  load();
  return h('div', {}, h('h2', {}, 'Backups'), box);
}
