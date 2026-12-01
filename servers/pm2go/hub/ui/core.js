'use strict';
// Core: DOM helper, API client, formatters, page lifecycle, nav and router registries, shell.
const root = document.getElementById('root');
function h(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === 'class') e.className = v;
    else if (k === 'on') for (const [ev, fn] of Object.entries(v)) e.addEventListener(ev, fn);
    else if (k === 'style') e.style.cssText = v;
    else if (v === true) e.setAttribute(k, '');
    else if (v !== false && v != null) e.setAttribute(k, v);
  }
  for (const kid of kids.flat(Infinity)) {
    if (kid == null || kid === false) continue;
    e.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
  }
  return e;
}
let csrfToken = null; // fetched from /api/csrf on the first state-changing call, see pm2go-security.md
async function fetchCsrf() {
  const r = await fetch('/api/csrf', { credentials: 'same-origin' });
  csrfToken = r.ok ? (await r.json()).token : null;
}
async function api(path, opts = {}) {
  const write = opts.method && !['GET', 'HEAD', 'OPTIONS'].includes(opts.method.toUpperCase()) && path !== '/api/login' && path !== '/api/logout';
  if (write && !csrfToken) await fetchCsrf();
  for (let attempt = 0; ; attempt++) {
    const headers = { ...(opts.body ? { 'Content-Type': 'application/json' } : {}), ...(write && csrfToken ? { 'X-CSRF-Token': csrfToken } : {}) };
    const res = await fetch(path, { credentials: 'same-origin', ...opts,
      headers: Object.keys(headers).length ? headers : undefined,
      body: opts.body ? JSON.stringify(opts.body) : undefined });
    if (res.status === 403 && write && attempt === 0 && (await res.clone().text()).includes('csrf')) { await fetchCsrf(); continue; } // session changed: one retry with a fresh token
    return apiResult(res, path);
  }
}
async function apiResult(res, path) {
  if (path === '/api/login' || path === '/api/logout') csrfToken = null; // a new session needs a new token
  if (res.status === 401 && path !== '/api/login') { csrfToken = null; showLogin(); throw new Error('unauthorized'); }
  if (res.status === 429) {
    const wait = res.headers.get('Retry-After');
    throw new Error('Too many requests' + (wait ? `, retry in ${wait} s` : '') + (res.headers.get('X-Request-Id') ? ` (request ${res.headers.get('X-Request-Id')})` : ''));
  }
  if (!res.ok) {
    // API errors are {"error": "...", "request_id": "..."}; older or proxy errors are plain text.
    const raw = (await res.text()).trim();
    let msg = raw, rid = res.headers.get('X-Request-Id');
    try { const j = JSON.parse(raw); if (j && j.error) { msg = j.error; rid = j.request_id || rid; } } catch (e) { /* plain text */ }
    throw new Error((msg || res.statusText) + (rid ? ` (request ${rid})` : ''));
  }
  return res.status === 204 ? null : res.json();
}
// csvHref is the URL of the CSV export of a data route with the same filters as the page: csvHref('/api/audit', { user: 'bob' }).
function csvHref(path, params) {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params || {})) if (v !== '' && v != null && v !== false) p.set(k, v === true ? '1' : String(v));
  p.set('format', 'csv');
  return path + '?' + p;
}
function csvLink(path, params, label = 'Export CSV') { return h('a', { class: 'btn sm', href: csvHref(path, params), download: '', title: 'Download as CSV (same filters as this page)' }, label); }
function toast(msg, bad) {
  const t = h('div', { class: 'toast' + (bad ? ' bad' : '') }, msg);
  document.body.append(t);
  setTimeout(() => t.remove(), bad ? 6000 : 2500);
}
const fmtBytes = b => b >= 2 ** 30 ? (b / 2 ** 30).toFixed(1) + ' GB' : b >= 2 ** 20 ? (b / 2 ** 20).toFixed(0) + ' MB' : b >= 1024 ? (b / 1024).toFixed(0) + ' KB' : (b || 0) + ' B';
const fmtRate = b => fmtBytes(b) + '/s';
function fmtDur(ms) {
  const s = Math.floor(ms / 1000);
  if (s < 60) return s + 's'; if (s < 3600) return Math.floor(s / 60) + 'm';
  if (s < 172800) return Math.floor(s / 3600) + 'h ' + Math.floor(s % 3600 / 60) + 'm';
  return Math.floor(s / 86400) + 'd';
}
const ago = ts => ts ? fmtDur(Date.now() - ts) + ' ago' : 'never';
const clock = ts => new Date(ts).toLocaleTimeString();
const dt = ts => new Date(ts).toLocaleString();
const level = v => v >= 90 ? 'c' : v >= 70 ? 'w' : '';
function meter(pct) { return h('div', { class: 'meter' }, h('i', { class: level(pct), style: `width:${Math.min(100, Math.max(0, pct))}%` })); }
function badge(text, cls) { return h('span', { class: 'badge ' + (cls || text) }, text); }
function statusCls(s) { return s === 'waiting restart' ? 'waiting' : s; }

let timers = [], sockets = [];
function clearPage() { timers.forEach(clearInterval); timers = []; sockets.forEach(s => s.close()); sockets = []; }
function every(ms, fn) { fn(); timers.push(setInterval(fn, ms)); }
async function cmd(server, action, target, extra = {}) {
  try { await api(`/api/servers/${encodeURIComponent(server)}/command`, { method: 'POST', body: { action, target, ...extra } }); toast(`${action} ${target}: ok`); }
  catch (e) { toast(`${action} ${target}: ${e.message}`, true); }
}

// ---------- nav and shell ----------
// Nav order follows registration order, which follows <script> order in index.html.
// registerNav(href, label, minRole): the link is shown only to users whose role is at least minRole
// (the server enforces roles anyway; hiding is only a convenience).
const NAV = [];
function registerNav(href, label, minRole = 'viewer') { NAV.push([href, label, minRole]); }
// ME is the signed-in user from /api/me: { username, role, effective_role, must_change_password, ... }.
let ME = null;
const ROLE_RANK = { viewer: 1, operator: 2, admin: 3 };
const can = min => !!ME && ROLE_RANK[ME.effective_role] >= ROLE_RANK[min];
function shell(active) {
  const main = h('main');
  const hdr = h('header', {});
  const nav = h('nav', {}, NAV.filter(n => can(n[2])).map(([href, label]) => h('a', { href, class: active === href ? 'on' : '' }, label)));
  const menu = h('button', { class: 'menu sm', 'aria-label': 'Menu', 'aria-expanded': 'false', on: { click: e => e.currentTarget.setAttribute('aria-expanded', String(hdr.classList.toggle('open'))) } }, '☰ Menu');
  hdr.append(h('span', { class: 'brand' }, 'pm2go'), menu, nav, searchBox(),
    h('div', { class: 'right-box' },
      h('a', { href: '#/account', class: 'who' + (active === '#/account' ? ' on' : ''), title: 'Account, password and API tokens' }, ME ? `${ME.username} (${ME.effective_role})` : ''),
      typeof helpLink === 'function' ? helpLink() : null,
      themeButton(),
      h('button', { class: 'sm', on: { click: async () => { await api('/api/logout', { method: 'POST' }); ME = null; showLogin(); } } }, 'Sign out')));
  const foot = h('footer', { class: 'api-foot' }, h('a', { href: '/api/openapi.yaml', target: '_blank', rel: 'noopener', title: 'OpenAPI description of the hub API' }, 'API spec (OpenAPI)'));
  root.replaceChildren(hdr, main, foot);
  return main;
}
// themeButton cycles system, light and dark; the page is drawn again so charts pick up the new colours.
function themeButton() {
  const mode = storedTheme();
  return h('button', { class: 'sm', title: 'Colour theme: system, light or dark (key t)', on: { click: () => { setTheme(nextTheme(storedTheme())); route(); } } }, 'Theme: ' + mode);
}

// ---------- router ----------
// registerPage('server/:name/proc/:proc', fn) calls fn(name, proc). A pattern matches when its
// segments are a prefix of the hash path; the pattern with most segments wins. '' matches anything
// and is the fallback page.
const PAGES = [];
function registerPage(pattern, fn) {
  PAGES.push({ segs: pattern ? pattern.split('/') : [], fn });
  PAGES.sort((a, b) => b.segs.length - a.segs.length);
}
function matchPage(parts) {
  for (const p of PAGES) {
    if (p.segs.length > parts.length && p.segs.length) continue;
    const args = [];
    if (p.segs.every((s, i) => s[0] === ':' ? (args.push(parts[i]), true) : s === parts[i])) return { fn: p.fn, args };
  }
  return null;
}
// hashQuery() reads the ?a=b part of the hash (#/logs?server=x), which the router ignores.
const hashQuery = () => new URLSearchParams((location.hash.split('?')[1]) || '');
async function route() {
  clearPage();
  const parts = (location.hash || '#/').split('?')[0].slice(2).split('/').map(decodeURIComponent);
  try {
    ME = await api('/api/me');
    if (ME.must_change_password) return showPasswordChange();
    const m = matchPage(parts);
    if (m) return await m.fn(...m.args);
  } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
}
if (typeof module !== 'undefined' && module.exports) module.exports = { csvHref, fmtBytes, fmtRate, fmtDur, level, statusCls, registerPage, matchPage, PAGES, api };
