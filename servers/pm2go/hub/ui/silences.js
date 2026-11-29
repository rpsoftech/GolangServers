'use strict';
// Silences (maintenance windows): banner on every page, list and create dialog (used by the Alerts page).
// Wraps shell() so the banner appears without touching each page.
const baseShell = shell;
shell = function (active) {
  const main = baseShell(active);
  silenceBanner(main);
  return main;
};

const SILENCE_SPANS = [[900, '15 minutes'], [3600, '1 hour'], [4 * 3600, '4 hours'], [24 * 3600, '24 hours'], [7 * 24 * 3600, '7 days']];

function silenceScope(s) {
  const parts = [s.matcher_server && s.matcher_server !== '*' ? 'server ' + s.matcher_server : '', s.matcher_process && s.matcher_process !== '*' ? 'process ' + s.matcher_process : '',
    s.matcher_rule && s.matcher_rule !== '*' ? 'rule ' + s.matcher_rule : '', s.matcher_level && s.matcher_level !== '*' ? 'level ' + s.matcher_level : ''].filter(Boolean);
  return parts.length ? parts.join(', ') : 'all alerts';
}

async function silenceBanner(main) {
  try {
    const now = Date.now();
    const act = (await api('/api/silences')).filter(s => s.ts_start <= now && s.ts_end > now);
    if (!act.length) return;
    main.prepend(h('a', { href: '#/alerts', class: 'silence-banner', style: 'display:block;margin-bottom:14px;padding:8px 12px;border:1px solid var(--warn);border-left:4px solid var(--warn);border-radius:8px;background:var(--panel);color:var(--text);text-decoration:none' },
      h('b', {}, act.length === 1 ? 'Maintenance silence active: ' : act.length + ' maintenance silences active: '),
      act.map(s => silenceScope(s) + ' until ' + clock(s.ts_end)).join('; ') + ' (notifications are paused, alerts are still tracked)'));
  } catch (e) { /* not signed in or password change pending: no banner */ }
}

// silenceForm opens a dialog; pre fills the matchers. done() runs after a silence was created.
function silenceForm(pre, done) {
  const f = {};
  for (const k of ['matcher_server', 'matcher_process', 'matcher_rule']) f[k] = h('input', { value: pre[k] || '', placeholder: 'empty = any' });
  f.matcher_level = h('select', {}, [['', 'any'], ['info', 'info'], ['warning', 'warning'], ['critical', 'critical']].map(([v, l]) => h('option', { value: v, selected: v === (pre.matcher_level || '') }, l)));
  f.span = h('select', {}, SILENCE_SPANS.map(([v, l]) => h('option', { value: v, selected: v === (pre.duration_s || 3600) }, l)));
  f.comment = h('input', { value: pre.comment || '', placeholder: 'Why (shown to everyone)', maxlength: 500 });
  const modal = h('div', { class: 'modal', on: { click: e => { if (e.target === modal) modal.remove(); } } }, h('div', { class: 'card' },
    h('h1', {}, 'Silence alerts'),
    h('div', { class: 'sub' }, 'Matching alerts are still tracked and kept in the history, but nothing is sent while the silence lasts. An alert still firing when it ends is sent then.'),
    h('div', { class: 'form' },
      h('div', {}, h('label', {}, 'Server'), f.matcher_server), h('div', {}, h('label', {}, 'Process'), f.matcher_process),
      h('div', {}, h('label', {}, 'Rule name'), f.matcher_rule), h('div', {}, h('label', {}, 'Level'), f.matcher_level),
      h('div', {}, h('label', {}, 'For'), f.span), h('div', { class: 'full' }, h('label', {}, 'Comment'), f.comment)),
    h('div', { class: 'row', style: 'margin-top:14px' }, h('button', { class: 'primary', on: { click: async () => {
      try {
        await api('/api/silences', { method: 'POST', body: { duration_s: Number(f.span.value), comment: f.comment.value.trim(),
          matcher_server: f.matcher_server.value.trim(), matcher_process: f.matcher_process.value.trim(), matcher_rule: f.matcher_rule.value.trim(), matcher_level: f.matcher_level.value } });
        modal.remove(); toast('Silence created'); done();
      } catch (e) { toast(e.message, true); } } } }, 'Create silence'), h('button', { on: { click: () => modal.remove() } }, 'Cancel'))));
  document.body.append(modal);
}

// silenceList renders the not-yet-ended silences. Operators can end one early.
function silenceList(list, reload) {
  if (!list.length) return h('div', { class: 'empty card' }, 'No silences');
  const now = Date.now();
  return h('div', { class: 'tablewrap' }, h('table', {},
    h('tr', {}, ['State', 'Matches', 'Window', 'By', 'Comment', ''].map(x => h('th', {}, x))),
    list.map(s => h('tr', {}, h('td', {}, s.ts_start <= now ? badge('active', 'warning') : badge('scheduled', 'info')), h('td', {}, silenceScope(s)),
      h('td', {}, dt(s.ts_start) + ' to ' + dt(s.ts_end)), h('td', {}, s.created_by || '–'), h('td', {}, s.comment || ''),
      h('td', {}, !can('operator') ? null : h('button', { class: 'sm danger', on: { click: async () => {
        try { await api('/api/silences/' + s.id, { method: 'DELETE' }); toast('Silence ended'); reload(); } catch (e) { toast(e.message, true); } } } }, 'End'))))));
}
