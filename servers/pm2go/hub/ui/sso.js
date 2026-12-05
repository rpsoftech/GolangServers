'use strict';
// Single sign-on: the button on the login screen and the settings card (see pm2go-sso.md).
// Everything the provider or the user types is put into the page with text nodes, never as HTML.

const SSO_ERRORS = {
  denied: 'The provider refused the sign-in.',
  state: 'The sign-in expired or was started in another browser. Try again.',
  provider: 'The provider could not be reached or is set up wrongly. Ask an admin.',
  token: "The provider's answer was refused. Ask an admin to check the audit log.",
  email: 'The provider sent no usable email address.',
  unverified: 'Your email address is not verified at the provider.',
  not_allowed: 'Your account is not allowed to use this dashboard.',
  disabled: 'This account is disabled.',
  conflict: 'A local account with this name exists and is not linked to SSO. Ask an admin.',
  busy: 'Too many sign-in attempts. Wait a moment.',
  config: 'Single sign-on is not set up.',
  internal: 'Sign-in failed. Ask an admin to check the audit log.',
};

function ssoErrorText(code) { return Object.prototype.hasOwnProperty.call(SSO_ERRORS, code) ? SSO_ERRORS[code] : 'Single sign-on failed.'; }

// Shows the message for ?sso_error=code (the hub redirects here after a refused sign-in) and removes it from the address.
function ssoShowError() {
  const p = new URLSearchParams(location.search);
  const code = p.get('sso_error');
  if (!code) return;
  toast(ssoErrorText(code), true);
  history.replaceState(null, '', location.pathname + location.hash);
}

// Adds the SSO button to the login card, and hides the password form when password sign-in is off.
// passwordParts are the elements to hide in that case.
async function ssoLoginExtras(card, passwordParts) {
  ssoShowError();
  let o;
  try { o = await (await fetch('/api/auth/options', { credentials: 'same-origin' })).json(); } catch (e) { return; }
  if (!o.password_login) {
    passwordParts.forEach(e => { e.style.display = 'none'; });
    if (!o.sso) card.append(h('div', { class: 'empty' }, 'Password sign-in is disabled and single sign-on is not set up. Run `pm2go hub --reset-admin` on the hub host.'));
  }
  if (!o.sso) return;
  const next = location.hash && location.hash !== '#/' ? '?next=' + encodeURIComponent('/' + location.hash) : '';
  card.append(h('div', { style: 'margin-top:12px' },
    h('a', { href: o.sso.url + next, class: 'sso-button', style: 'display:block;text-align:center;padding:8px;border:1px solid var(--line);border-radius:6px;text-decoration:none' }, o.sso.label)));
}

// "group = role" per line to {group: role} and back.
function parseRoleMap(text) {
  const out = {};
  for (const line of String(text).split('\n')) {
    const t = line.trim();
    if (!t) continue;
    const i = t.lastIndexOf('=');
    if (i < 1) throw new Error('Role map: write one "group = role" per line, not "' + t + '"');
    out[t.slice(0, i).trim()] = t.slice(i + 1).trim();
  }
  return out;
}
const formatRoleMap = m => Object.entries(m || {}).map(([g, r]) => g + ' = ' + r).join('\n');
const splitList = text => String(text).split(/[\n,]/).map(s => s.trim()).filter(Boolean);

// Card for the settings page (admins). The client secret is write-only.
async function ssoCard() {
  const o = await api('/api/settings/oidc');
  const text = (v, ph) => h('input', { value: v || '', placeholder: ph || '', style: 'width:100%' });
  const area = (v, ph, rows) => h('textarea', { rows: rows || 3, placeholder: ph || '', style: 'width:100%' }, v || '');
  const enabled = h('input', { type: 'checkbox', checked: o.enabled });
  const issuer = text(o.issuer, 'https://login.example.com/realms/main');
  const cid = text(o.client_id);
  const secret = h('input', { type: 'password', autocomplete: 'off', placeholder: o.client_secret_set ? '•••••••• (saved, leave blank to keep)' : 'leave blank for a public client (PKCE only)', style: 'width:100%' });
  const scopes = text(o.scopes, 'openid email profile');
  const gclaim = text(o.groups_claim, 'groups');
  const domains = area((o.allowed_domains || []).join('\n'), 'corp.example.com');
  const groups = area((o.allowed_groups || []).join('\n'), 'staff');
  const dflt = h('select', {}, ['viewer', 'operator'].map(r => h('option', { value: r, selected: r === (o.default_role || 'viewer') }, r)));
  const rmap = area(formatRoleMap(o.role_map), 'admins = admin\nops = operator');
  const link = h('input', { type: 'checkbox', checked: o.link_by_email });
  const label = text(o.button_label, 'Sign in with SSO');
  const nopw = h('input', { type: 'checkbox', checked: o.disable_password_login });
  const save = async clear => {
    try {
      const body = { enabled: enabled.checked, issuer: issuer.value, client_id: cid.value, client_secret: secret.value, scopes: scopes.value, groups_claim: gclaim.value,
        allowed_domains: splitList(domains.value), allowed_groups: splitList(groups.value), default_role: dflt.value, role_map: parseRoleMap(rmap.value),
        link_by_email: link.checked, button_label: label.value, disable_password_login: nopw.checked, clear_client_secret: clear === 'secret' };
      await api('/api/settings/oidc', { method: 'PUT', body });
      toast(!enabled.checked && nopw.checked ? 'saved. SSO is off, so password sign-in is on again' : 'saved'); route();
    } catch (e) { toast(e.message, true); }
  };
  const row = (lab, el, hint) => h('div', { class: 'full' }, h('label', {}, lab), el, hint ? h('div', { class: 'sub', style: 'margin:2px 0 0' }, hint) : null);
  return h('div', { class: 'card' },
    h('div', { class: 'sub' }, 'Sign in with an OpenID Connect provider (Keycloak, Okta, Microsoft Entra ID, Google Workspace). Local accounts keep working unless you turn password sign-in off below.'),
    o.public_url_set ? h('div', { class: 'sub' }, 'Register this redirect URI at the provider: ', h('span', { class: 'mono' }, o.redirect_uri))
      : h('div', { class: 'sub', style: 'color:var(--warn,#c80)' }, 'Set "public_url" in the hub config.json (https, or http on localhost) first: the redirect URI is built from it.'),
    h('div', { class: 'form' },
      row('Enable single sign-on', h('label', { style: 'margin:0;display:flex;gap:6px;align-items:center;color:var(--text)' }, enabled, ' on')),
      row('Issuer URL', issuer), row('Client ID', cid), row('Client secret', secret),
      row('Scopes', scopes, 'openid is always added. Add "groups" if your provider needs it to send the groups claim.'),
      row('Allowed email domains (one per line)', domains, 'A user needs a verified email in one of these domains. Leave empty to rely on groups.'),
      row('Allowed groups (one per line)', groups, 'If set, the user needs at least one of these groups (both rules apply when both are set). At least one rule is required.'),
      row('Groups claim', gclaim),
      row('Role of new users', dflt),
      row('Role map (group = role)', rmap, 'The highest matching role wins at every sign-in; no match gives the role above.'),
      row('Link existing accounts by email', h('label', { style: 'margin:0;display:flex;gap:6px;align-items:center;color:var(--text)' }, link, ' a local user whose name or email equals the verified email is linked on first SSO sign-in')),
      row('Button label', label),
      row('Disable password sign-in', h('label', { style: 'margin:0;display:flex;gap:6px;align-items:center;color:var(--text)' }, nopw, ' only SSO works (needs single sign-on switched on, and is refused until an admin has signed in with SSO; `pm2go hub --reset-admin` turns it back on)'))),
    h('div', { class: 'sub', style: 'margin:8px 0' }, o.sso_admins + ' admin(s) have signed in with SSO.'),
    h('div', {}, h('button', { class: 'primary', on: { click: () => save() } }, 'Save'),
      o.client_secret_set ? h('button', { on: { click: () => confirm('Remove the saved client secret?') && save('secret') } }, 'Remove client secret') : null));
}

if (typeof module !== 'undefined' && module.exports) module.exports = { ssoErrorText, parseRoleMap, formatRoleMap, splitList };
