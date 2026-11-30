'use strict';
// Alert workflow UI: acknowledge, runbook links, flapping (issue #136). Used by the Alerts page and the server page.

const ACK_SPANS = [[0, 'until it resolves'], [3600, '1 hour'], [4 * 3600, '4 hours'], [24 * 3600, '24 hours']];

// safeHref returns the URL only when it is an absolute http(s) link, so a stored value can never become a javascript: link.
function safeHref(u) {
  if (typeof u !== 'string' || !/^https?:\/\/[^\s<>"'`]+$/i.test(u)) return '';
  try { const p = new URL(u); return p.protocol === 'http:' || p.protocol === 'https:' ? p.href : ''; } catch (e) { return ''; }
}

// ackText describes an acknowledgement in one line.
function ackText(a) {
  if (!a.acked) return '';
  let t = 'acked by ' + (a.acked_by || 'someone');
  if (a.ack_note) t += ': ' + a.ack_note;
  if (a.ack_until) t += ' (until ' + new Date(a.ack_until).toLocaleString() + ')';
  return t;
}

function runbookLink(url) {
  const href = safeHref(url);
  return href ? h('a', { href, target: '_blank', rel: 'noopener noreferrer' }, 'Runbook') : null;
}

function ackDialog(a, done) {
  const note = h('input', { placeholder: 'Optional note, shown to everyone', maxlength: 500, value: a.ack_note || '' });
  const span = h('select', {}, ACK_SPANS.map(([v, l]) => h('option', { value: v }, l)));
  const modal = h('div', { class: 'modal', on: { click: e => { if (e.target === modal) modal.remove(); } } }, h('div', { class: 'card' },
    h('h1', {}, 'Acknowledge alert'),
    h('div', { class: 'sub' }, a.rule_name + ' on ' + a.server + (a.process ? ' / ' + a.process : '') + '. Reminders stop while it is acknowledged. The alert stays in the list and resolves as usual.'),
    h('div', { class: 'form' }, h('div', { class: 'full' }, h('label', {}, 'Note'), note), h('div', {}, h('label', {}, 'Acknowledge'), span)),
    h('div', { class: 'row', style: 'margin-top:14px' },
      h('button', { class: 'primary', on: { click: async () => {
        try { await api('/api/alerts/' + encodeURIComponent(a.key) + '/ack', { method: 'POST', body: { note: note.value.trim(), ack_for_s: Number(span.value) } }); modal.remove(); done(); }
        catch (e) { toast(e.message, true); } } } }, 'Acknowledge'),
      h('button', { on: { click: () => modal.remove() } }, 'Cancel'))));
  document.body.append(modal);
}

async function unackAlert(a, done) {
  try { await api('/api/alerts/' + encodeURIComponent(a.key) + '/unack', { method: 'POST' }); done(); } catch (e) { toast(e.message, true); }
}

// alertWorkflowRow is one entry of the active list. reload() refreshes the page after a change.
function alertWorkflowRow(a, reload, opts = {}) {
  const op = can('operator');
  const info = [];
  if (a.description) info.push(h('span', { class: 'sub', style: 'margin:0' }, a.description));
  const rb = runbookLink(a.runbook_url);
  if (rb) info.push(rb);
  if (a.acked) info.push(h('span', { class: 'sub ack-note', style: 'margin:0' }, ackText(a)));
  return h('div', { class: 'alert ' + a.level, style: 'flex-wrap:wrap' }, badge(a.level), badge(a.state),
    a.suppressed ? badge('covered', 'ignored') : null, a.acked ? badge('acked', 'ok') : null,
    a.flapping ? badge('flapping', 'warning') : null,
    h('b', {}, a.rule_name), opts.noTarget ? null : h('span', {}, a.server + (a.process ? ' / ' + a.process : '')),
    h('span', { class: 'd' }, a.detail), h('span', { class: 'sub', style: 'margin:0' }, ago(a.since)),
    op && a.state === 'firing' ? (a.acked
      ? h('button', { class: 'sm', title: 'Remove the acknowledgement', on: { click: () => unackAlert(a, reload) } }, 'Un-ack')
      : h('button', { class: 'sm', title: 'Say you are on it: reminders stop', on: { click: () => ackDialog(a, reload) } }, 'Ack')) : null,
    op && opts.silence ? h('button', { class: 'sm', title: 'Pause notifications for this alert for one hour', on: { click: () => opts.silence(a) } }, 'Silence') : null,
    info.length ? h('div', { class: 'row', style: 'flex-basis:100%;gap:12px;flex-wrap:wrap' }, info) : null);
}

function flappingList(items) {
  if (!items.length) return null;
  return h('div', { class: 'strip' }, items.map(f => h('div', { class: 'alert ' + f.level }, badge('flapping', 'warning'), h('b', {}, f.rule),
    h('span', {}, f.server + (f.process ? ' / ' + f.process : '')),
    h('span', { class: 'd' }, `${f.changes} fire/resolve cycles, firing and resolved messages are held${f.firing ? ' (firing now)' : ''}; stable again at ${clock(f.until)} if nothing changes`))));
}

// workflowSettings is the admin switch for the "acknowledged by" channel message.
async function workflowSettings() {
  const s = await api('/api/alerts/workflow');
  const box = h('input', { type: 'checkbox', checked: s.ack_notify, disabled: !can('admin'), on: { change: async e => {
    try { await api('/api/alerts/workflow', { method: 'PUT', body: { ack_notify: e.target.checked } }); toast('Saved'); }
    catch (err) { e.target.checked = !e.target.checked; toast(err.message, true); } } } });
  return h('label', { class: 'check' }, box, 'Send a message to the rule\'s channels when an alert is acknowledged');
}
if (typeof module !== 'undefined' && module.exports) module.exports = { safeHref, ackText, ACK_SPANS };
