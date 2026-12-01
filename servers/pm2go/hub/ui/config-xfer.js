'use strict';
// Export and import of the hub configuration (Settings page, admins). See pm2go-config-xfer.md.
// Import is two steps: "Check file" is a dry run that shows the diff, "Apply" changes the hub.

// planLine is one line of the diff: "+ rules cpu", "~ channels slack-1 (name, url)", "- labels web1".
function planLine(c) {
  const sym = { add: '+', update: '~', remove: '-' }[c.action] || '?';
  return `${sym} ${c.section} ${c.key}` + (c.fields && c.fields.length ? ` (${c.fields.join(', ')})` : '');
}
// planCounts is the summary under the diff.
function planCounts(p) {
  const out = [];
  for (const sec of Object.keys(p.counts || {}).sort()) {
    const c = p.counts[sec];
    out.push(`${sec}: ${c.add || 0} added, ${c.update || 0} changed, ${c.remove || 0} removed, ${c.same || 0} unchanged`);
  }
  return out;
}
// errorLine is one problem of the file with its path and line.
function errorLine(e) {
  return (e.path || 'file') + (e.line ? ` (line ${e.line})` : '') + ': ' + e.message;
}

async function downloadConfig(format, passphrase) {
  if (!csrfToken) await fetchCsrf();
  const res = await fetch('/api/config/export', { method: 'POST', credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', ...(csrfToken ? { 'X-CSRF-Token': csrfToken } : {}) },
    body: JSON.stringify({ format, passphrase }) });
  if (!res.ok) {
    let msg = res.statusText;
    try { msg = (await res.json()).error || msg; } catch (e) { /* plain text */ }
    throw new Error(msg);
  }
  const url = URL.createObjectURL(await res.blob());
  const a = h('a', { href: url, download: 'pm2go-config.' + format });
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

function configXferSection() {
  const fmt = h('select', {}, h('option', { value: 'json' }, 'JSON'), h('option', { value: 'yaml' }, 'YAML'));
  const exPass = h('input', { type: 'password', autocomplete: 'off', placeholder: 'Passphrase (optional)', style: 'width:220px' });
  const exBtn = h('button', { class: 'primary', on: { click: async () => {
    exBtn.disabled = true;
    try { await downloadConfig(fmt.value, exPass.value); exPass.value = ''; toast('Exported'); } catch (e) { toast(e.message, true); }
    exBtn.disabled = false;
  } } }, 'Export');

  const file = h('input', { type: 'file', accept: '.json,.yaml,.yml,application/json' });
  const mode = h('select', {}, h('option', { value: 'merge' }, 'Merge: add and update'), h('option', { value: 'replace' }, 'Replace: also remove what the file does not list'));
  const inPass = h('input', { type: 'password', autocomplete: 'off', placeholder: 'Passphrase of the file (if sealed)', style: 'width:240px' });
  const result = h('div', { style: 'margin-top:12px' });
  let text = null, secrets = {};

  async function run(dry) {
    if (text == null) { toast('Choose a file first', true); return; }
    try {
      const p = await api('/api/config/import', { method: 'POST', body: { data: text, mode: mode.value, dry_run: dry, passphrase: inPass.value, secrets } });
      show(p, dry);
      if (p.applied) { toast('Imported'); text = null; file.value = ''; secrets = {}; }
    } catch (e) { toast(e.message, true); }
  }
  function show(p, dry) {
    const kids = [];
    if (p.errors.length) {
      kids.push(h('div', { class: 'alert critical' }, badge('critical'), h('b', {}, `${p.errors.length} problem(s): nothing was changed`)),
        h('pre', { class: 'pre' }, p.errors.map(errorLine).join('\n')));
    }
    if (p.missing_secrets.length) {
      kids.push(h('div', { class: 'sub' }, 'This hub has no value for these secrets. Type them (they are sent once and not stored in the page), then check again.'));
      for (const k of p.missing_secrets) {
        kids.push(h('div', { class: 'row', style: 'margin:4px 0' }, h('label', { style: 'min-width:320px' }, k),
          h('input', { type: 'password', autocomplete: 'off', on: { input: (ev) => { secrets[k] = ev.target.value; } } })));
      }
    }
    if (!p.errors.length) {
      kids.push(h('b', {}, p.applied ? 'Applied in one transaction' : 'Dry run: this would change'));
      kids.push(h('pre', { class: 'pre' }, p.changes.length ? p.changes.map(planLine).join('\n') : 'No changes: this hub already matches the file.'));
    }
    if (p.warnings.length) kids.push(h('pre', { class: 'pre' }, p.warnings.map(w => 'warning: ' + errorLine(w)).join('\n')));
    kids.push(h('div', { class: 'sub' }, planCounts(p).join('\n')));
    if (!p.applied && !p.errors.length && p.changes.length) {
      kids.push(h('button', { class: 'primary', on: { click: () => {
        if (mode.value === 'replace' && !confirm('Replace mode removes rules, channels, silences and labels that the file does not list. Continue?')) return;
        run(false);
      } } }, 'Apply'));
    }
    result.replaceChildren(...kids);
  }
  file.addEventListener('change', async () => {
    const f = file.files[0];
    text = f ? await f.text() : null;
    secrets = {};
    result.replaceChildren();
  });
  return h('div', {}, h('h2', {}, 'Export and import'),
    h('div', { class: 'card' },
      h('div', { class: 'sub' }, 'One file holds alert rules, channels, silences, server tags and groups, and a few settings, so staging and production can share them. Secrets (bot tokens, SMTP password, webhook secrets, client secret) are never written in clear: the file holds placeholders, or with a passphrase a sealed copy.'),
      h('div', { class: 'row', style: 'margin:8px 0' }, fmt, exPass, exBtn),
      h('h3', {}, 'Import'),
      h('div', { class: 'row', style: 'margin:8px 0' }, file, mode, inPass,
        h('button', { on: { click: () => run(true) } }, 'Check file')),
      result));
}

if (typeof module !== 'undefined' && module.exports) module.exports = { planLine, planCounts, errorLine };
