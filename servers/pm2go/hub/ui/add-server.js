'use strict';
// "Add server" dialog (#195). An admin names the machine, the hub creates a per-host agent key and
// returns one command that installs pm2go on the host, starts the agent service and links it.
// The command holds the key and is shown once; closing the dialog drops it. See docs/knowledge-base/pm2go-add-server.md.

const ADD_MACHINE_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/;

// addServerBody validates the form values and returns the request body, or {error}.
function addServerBody(machine, days, sudo, os) {
  machine = String(machine || '').trim();
  if (!ADD_MACHINE_RE.test(machine)) return { error: 'Machine name: 1-63 letters, digits, dot, underscore or dash, starting with a letter or digit' };
  const d = Number(days || 0);
  if (!Number.isInteger(d) || d < 0 || d > 3650) return { error: 'Expiry must be 0 (never) to 3650 days' };
  const body = { machine, expires_days: d, sudo: !!sudo };
  if (os === 'windows') body.os = 'windows';
  return { body };
}

// copyText copies to the clipboard; without clipboard access it selects the text so Ctrl+C works.
async function copyText(el, text) {
  try { await navigator.clipboard.writeText(text); return true; } catch (e) { /* insecure origin or denied */ }
  try { const r = document.createRange(); r.selectNodeContents(el); const s = getSelection(); s.removeAllRanges(); s.addRange(r); } catch (e) { /* ignore */ }
  return false;
}

function addServerDialog(onDone) {
  const machine = h('input', { placeholder: 'e.g. web-1', maxlength: 63, 'aria-label': 'Machine name', autocomplete: 'off' });
  const days = h('input', { type: 'number', min: 0, max: 3650, value: 0, 'aria-label': 'Key expires in days' });
  const sudo = h('input', { type: 'checkbox', checked: true, style: 'width:auto;min-height:0;flex:none', 'aria-label': 'Run through sudo' });
  const osSel = h('select', { 'aria-label': 'Operating system of the host' }, h('option', { value: 'linux' }, 'Linux (shell command, root)'), h('option', { value: 'windows' }, 'Windows (PowerShell, administrator)'));
  const out = h('div'), actions = h('div', { class: 'row', style: 'margin-top:14px' });
  const modal = h('div', { class: 'modal', role: 'dialog', 'aria-modal': 'true', 'aria-label': 'Add server', on: { click: e => { if (e.target === modal) close(); } } }, h('div', { class: 'card' },
    h('h1', {}, 'Add server'),
    h('div', { class: 'sub' }, 'Creates a key for one host and a command to run there as root. It installs pm2go (checksum verified), starts the agent service and links the host to this hub. For Windows it is a PowerShell command to run in an elevated shell.'),
    h('div', { class: 'form' },
      h('div', {}, h('label', {}, 'Machine name'), machine),
      h('div', {}, h('label', {}, 'Operating system'), osSel),
      h('div', {}, h('label', {}, 'Key expires in days (0 = never)'), days),
      h('div', { class: 'full row', style: 'justify-content:flex-start' }, sudo, h('span', {}, 'Prefix the command with sudo (untick when you are already root)'))),
    actions, out));
  const onKey = e => { if (e.key === 'Escape') close(); };
  function close() { document.removeEventListener('keydown', onKey); modal.remove(); }
  document.addEventListener('keydown', onKey);
  const create = h('button', { class: 'primary', on: { click: async () => {
    const v = addServerBody(machine.value, days.value, sudo.checked, osSel.value);
    if (v.error) { toast(v.error, true); return; }
    create.disabled = true;
    try {
      const r = await api('/api/servers/add', { method: 'POST', body: v.body });
      const box = h('div', { class: 'once mono', tabindex: 0 }, r.command);
      const cp = h('button', { class: 'primary', on: { click: async () => toast((await copyText(box, r.command)) ? 'Command copied' : 'Select the command and copy it') } }, 'Copy command');
      out.replaceChildren(h('div', { class: 'sub', style: 'margin-top:14px' }, 'Run this on the host now. The key inside it cannot be shown again. The host appears in the dashboard when the agent connects.'), box);
      actions.replaceChildren(cp, h('button', { on: { click: () => { close(); onDone && onDone(); } } }, 'Done'));
      machine.disabled = days.disabled = sudo.disabled = osSel.disabled = true;
    } catch (e) { create.disabled = false; toast(e.message, true); }
  } } }, 'Create key and command');
  actions.append(create, h('button', { on: { click: close } }, 'Cancel'));
  document.body.append(modal);
  machine.focus();
}

// addServerButton is the header button of the overview; admins only.
function addServerButton(onDone) {
  return can('admin') ? h('button', { class: 'primary', on: { click: () => addServerDialog(onDone) } }, 'Add server') : null;
}

if (typeof module !== 'undefined') module.exports = { addServerBody, addServerDialog, addServerButton, ADD_MACHINE_RE };
