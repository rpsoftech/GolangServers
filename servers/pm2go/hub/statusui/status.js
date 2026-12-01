'use strict';
// Public status page. No inline code, no cookies, text only (textContent): the data
// comes from /status/data.json and shows names, state, uptime and incident time.
(function () {
  const $ = (id) => document.getElementById(id);
  const LABEL = { up: 'Up', down: 'Down', unknown: 'No data' };
  function when(sec) {
    return new Date(sec * 1000).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
  }
  function render(d) {
    document.title = d.title;
    $('title').textContent = d.title;
    const o = $('overall');
    o.className = 'overall ' + d.overall;
    o.textContent = d.overall === 'ok' ? 'All systems operational' : d.overall === 'degraded' ? 'Some systems are down' : 'No status data yet';
    const inc = $('incident');
    inc.hidden = !d.incident;
    inc.textContent = d.incident || '';
    const ul = $('items');
    ul.replaceChildren();
    for (const it of d.items) {
      const li = document.createElement('li');
      li.className = 'item';
      const name = document.createElement('span');
      name.className = 'name';
      name.textContent = it.name;
      const st = document.createElement('span');
      st.className = 'state ' + (LABEL[it.status] ? it.status : 'unknown');
      st.textContent = LABEL[it.status] || LABEL.unknown;
      const meta = document.createElement('span');
      meta.className = 'meta';
      const up = it.uptime_pct == null ? 'no uptime data' : it.uptime_pct.toFixed(2) + '% uptime, last ' + d.window_days + ' days';
      meta.textContent = up + ' · ' + (it.last_incident ? 'last incident ' + when(it.last_incident) : 'no incidents');
      li.append(name, st, meta);
      ul.append(li);
    }
    $('foot').textContent = 'Updated ' + when(d.updated_at);
  }
  async function load() {
    try {
      const r = await fetch('/status/data.json', { credentials: 'omit', cache: 'no-store' });
      if (!r.ok) throw new Error('HTTP ' + r.status);
      render(await r.json());
    } catch (e) {
      $('overall').className = 'overall unknown';
      $('overall').textContent = 'Status is not available right now';
    }
  }
  load();
  setInterval(load, 30000);
})();
