'use strict';
// Overview page (#/).
async function pageOverview() {
  const main = shell('#/');
  let view = parseView(hashQuery()), servers = [], labels = {}, loaded = false;
  const strip = h('div', { class: 'strip' }), body = h('div');
  const search = h('input', { type: 'search', placeholder: 'Filter servers, groups, tags', 'aria-label': 'Filter servers', value: view.q, on: { input: () => { view = { ...view, q: search.value }; sync(); } } });
  const bar = tagFilterBar(v => { view = v; sync(); });
  function sync() { setHashQuery(viewQuery(view)); if (search.value !== view.q) search.value = view.q; bar.update(labels, view); draw(); }
  main.append(h('div', { class: 'row spread' }, h('h1', {}, 'Servers'), typeof addServerButton === 'function' ? addServerButton() : null), h('div', { class: 'sub' }, 'Hosts reporting to this hub'), strip, h('div', { class: 'filterbar' }, search), bar.el, body);
  function toggleTag(t) { view = { ...view, tags: view.tags.includes(t) ? view.tags.filter(x => x !== t) : [...view.tags, t] }; sync(); }
  function draw() {
    if (!loaded) return;
    if (!servers.length) { body.replaceChildren(h('div', { class: 'empty card' }, 'No servers yet. Use "Add server" (admin) for a one-line install command, or run  pm2go link --hub <this url> --key-file <file with the agent key>  on a host (create a key under Agent keys).')); return; }
    const list = filterServers(servers, labels, view);
    if (!list.length) { body.replaceChildren(h('div', { class: 'empty card' }, 'No server matches the filter')); return; }
    const groups = groupServers(list, labels);
    if (groups.length === 1 && groups[0].name === NO_GROUP) { body.replaceChildren(h('div', { class: 'grid' }, groups[0].servers.map(s => serverCard(s, labelOf(labels, s.name), toggleTag)))); return; }
    body.replaceChildren(...groups.flatMap(g => [
      h('div', { class: 'grouphead' }, h('h2', {}, g.name || 'Ungrouped'), h('span', { class: 'count' }, g.servers.length + (g.servers.length === 1 ? ' server' : ' servers'))),
      h('div', { class: 'grid' }, g.servers.map(s => serverCard(s, labelOf(labels, s.name), toggleTag)))]));
  }
  every(3000, async () => {
    try {
      const [sv, alerts, lb] = await Promise.all([api('/api/servers'), api('/api/alerts/active'), fetchLabels()]);
      servers = sv; labels = lb; loaded = true;
      strip.replaceChildren(...alerts.filter(a => a.state === 'firing' && !a.suppressed).slice(0, 5).map(alertRow));
      bar.update(labels, view); draw();
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  });
}
function serverCard(s, label, onTag) {
  const sy = s.system;
  return h('div', { class: 'card click', on: { click: () => location.hash = '#/server/' + encodeURIComponent(s.name) } },
    h('div', { class: 'row spread' }, h('div', { class: 'row' }, h('span', { class: 'dot ' + (s.online ? 'on' : 'off') }), h('b', {}, s.name), osBadge(s.os)),
      s.alert_level ? badge(s.alert_level) : null),
    h('div', { class: 'sub', style: 'margin:2px 0 10px' }, s.online ? s.hostname : 'offline, last seen ' + ago(s.last_seen), versionChip(s)),
    label.tags.length ? tagChips({ group: '', tags: label.tags }, onTag) : null,
    sy && s.online ? [
      h('div', { class: 'row spread' }, h('span', {}, 'CPU'), h('span', {}, sy.cpu.toFixed(0) + '%')), meter(sy.cpu),
      h('div', { class: 'row spread' }, h('span', {}, 'Memory'), h('span', {}, `${sy.mem_percent.toFixed(0)}% of ${fmtBytes(sy.mem_total)}`)), meter(sy.mem_percent),
      h('div', { class: 'row spread' }, h('span', {}, 'Disk'), h('span', {}, sy.disk_percent.toFixed(0) + '%')), meter(sy.disk_percent),
    ] : null,
    h('div', { class: 'row', style: 'margin-top:4px' }, h('span', { class: 'sub', style: 'margin:0' }, `${s.processes} processes`),
      s.online_processes ? badge(s.online_processes + ' online', 'online') : null,
      s.errored_processes ? badge(s.errored_processes + ' errored', 'errored') : null));
}
function alertRow(a) {
  return h('div', { class: 'alert ' + a.level }, badge(a.level), h('b', {}, a.rule_name),
    h('span', {}, a.server + (a.process ? ' / ' + a.process : '')), h('span', { class: 'd' }, a.detail), h('span', { class: 'sub', style: 'margin:0' }, ago(a.since)));
}
registerNav('#/', 'Servers');
registerPage('', pageOverview);
