'use strict';
// Alerts page and rule editor modal (#/alerts).
const RULE_TYPES = {
  system_cpu: ['Server CPU %', 'threshold'], system_memory: ['Server memory %', 'threshold'], system_disk: ['Server disk %', 'threshold'],
  system_load: ['Server load per core ×100', 'threshold'], proc_cpu: ['Process CPU %', 'threshold'], proc_memory: ['Process memory MB', 'threshold'],
  system_mount: ['Disk usage of a mount %', 'mount'], proc_fds: ['Process open file descriptors', 'threshold'],
  proc_status: ['Process errored', ''], proc_unhealthy: ['Process unhealthy (health check)', ''], restart_loop: ['Restart loop (crashes in window)', 'count'], log_errors: ['Error lines in logs', 'log'], server_offline: ['Server offline', ''], deployment: ['Deployment (new git revision)', 'window'],
  log_pattern: ['Log lines matching text or a regex', 'logpat'],
  custom_metric: ['Custom metric (SDK)', 'custom'],
  route_latency: ['Route latency p95 (ms, tracing SDK)', 'route'], route_error_rate: ['Route error rate (% of 5xx, tracing SDK)', 'route'],
  agent_outdated: ['pm2go version outdated (days)', 'days'], update_failed: ['pm2go update failed or rolled back', 'ufail'],
  backup_stale: ['Hub backup too old (threshold in hours, 0 = setting backup_max_age)', 'threshold'], backup_failed: ['Hub backup failed after all retries', '']
};
const CHANNEL_LABEL = { telegram: 'Telegram', slack: 'Slack', webhook: 'Webhook', email: 'Email' };
async function pageAlerts() {
  const main = shell('#/alerts');
  let view = parseView(hashQuery()), labels = {}, lastLoad = null;
  const bar = tagFilterBar(v => { view = { ...v, q: '' }; setHashQuery(viewQuery(view)); bar.update(labels, view); if (lastLoad) lastLoad(); });
  const inView = server => !view.tags.length && !view.group || filterServers([{ name: server }], labels, { tags: view.tags, group: view.group }).length > 0; // tag filter: by the tags of the server
  const active = h('div'), flaps = h('div'), flowSet = h('div'), rules = h('div'), hist = h('div'), sils = h('div');
  main.append(h('div', { class: 'row' }, h('h1', {}, 'Alerts'), h('span', { class: 'right row' }, can('operator') ? h('button', { on: { click: () => silenceForm({}, load) } }, 'Silence alerts') : null, can('admin') ? h('button', { class: 'primary', on: { click: () => ruleForm(null, load) } }, 'New rule') : null)),
    h('div', { class: 'sub' }, 'Rules fire after the condition holds for the set duration. A higher level covers lower ones for the same target.'),
    bar.el, h('h2', {}, 'Active'), active, flaps, flowSet, h('h2', {}, 'Silences'), sils, h('h2', {}, 'Rules'), rules, h('div', { class: 'row', style: 'margin:22px 0 10px' }, h('h2', { style: 'margin:0' }, 'History'), h('span', { class: 'right' }, csvLink('/api/alerts/history', {}, 'Export history CSV'))), hist);
  async function load() {
    try {
      const [act0, rl, hi0, sl, fl, lb] = await Promise.all([api('/api/alerts/active'), api('/api/alerts/rules'), api('/api/alerts/history?limit=50'), api('/api/silences'), api('/api/alerts/flapping'), fetchLabels()]);
      labels = lb; bar.update(labels, view);
      const act = act0.filter(a => inView(a.server)), hi = hi0.filter(e => inView(e.server));
      sils.replaceChildren(silenceList(sl, load));
      active.replaceChildren(act.length ? h('div', { class: 'strip' }, act.map(a => alertWorkflowRow(a, load, { silence: x => silenceForm({ matcher_server: x.server, matcher_process: x.process, matcher_rule: x.rule_name, duration_s: 3600, comment: '' }, load) }))) : h('div', { class: 'empty card' }, 'Nothing firing'));
      flaps.replaceChildren(...[flappingList(fl)].filter(Boolean));
      rules.replaceChildren(h('div', { class: 'tablewrap' }, h('table', {},
        h('tr', {}, ['On', 'Level', 'Name', 'Condition', 'Scope', 'Repeat', ''].map(x => h('th', {}, x))),
        rl.map(r => h('tr', {}, h('td', {}, h('input', { type: 'checkbox', checked: r.enabled, disabled: !can('admin'), on: { change: async e => { await api('/api/alerts/rules/' + r.id, { method: 'PUT', body: { ...r, enabled: e.target.checked } }); } } })),
          h('td', {}, badge(r.level)), h('td', {}, r.name, r.runbook_url ? [' ', runbookLink(r.runbook_url)] : null, r.description ? h('div', { class: 'sub', style: 'margin:0' }, r.description) : null), h('td', {}, describeRule(r)), h('td', {}, `${r.server || '*'} / ${r.process || '*'}`),
          h('td', {}, r.repeat_s ? 'every ' + fmtDur(r.repeat_s * 1000) : '–'),
          h('td', { class: 'row' }, !can('admin') ? null : [h('button', { class: 'sm', on: { click: () => ruleForm(r, load) } }, 'Edit'),
            h('button', { class: 'sm danger', on: { click: async () => { if (confirm('Delete rule ' + r.name + '?')) { await api('/api/alerts/rules/' + r.id, { method: 'DELETE' }); load(); } } } }, 'Delete')]))))));
      hist.replaceChildren(hi.length ? h('div', { class: 'tablewrap' }, h('table', {}, h('tr', {}, ['Time', 'State', 'Level', 'Rule', 'Target', 'Detail', 'Delivery'].map(x => h('th', {}, x))),
        hi.map(e => h('tr', {}, h('td', {}, dt(e.ts)), h('td', {}, badge(e.state)), h('td', {}, badge(e.level)), h('td', {}, e.rule_name),
          h('td', {}, e.server + (e.process ? ' / ' + e.process : '')), h('td', {}, e.message), h('td', {}, deliveryCell(e)))))) : h('div', { class: 'empty card' }, 'No history yet'));
    } catch (e) { if (e.message !== 'unauthorized') toast(e.message, true); }
  }
  workflowSettings().then(c => flowSet.replaceChildren(c)).catch(() => {});
  lastLoad = load;
  every(5000, load);
}
function deliveryCell(e) {
  const kids = [];
  if (e.silenced) kids.push(badge('silenced', 'warning'), ' ');
  kids.push(e.notified ? 'sent to ' + e.notified_count : (e.silenced ? 'held' : '–'));
  if (e.notify_error) kids.push(h('div', { class: 'sub', style: 'margin:0;color:var(--crit)' }, e.notify_error));
  return kids;
}
function describeRule(r) {
  const d = r.duration_s ? ` for ${fmtDur(r.duration_s * 1000)}` : '';
  switch (r.type) {
    case 'system_cpu': case 'system_memory': case 'system_disk': case 'proc_cpu': return `${RULE_TYPES[r.type][0]} > ${r.threshold}${d}`;
    case 'system_mount': return `mount ${r.mount || 'any'} > ${r.threshold}%${d}`;
    case 'proc_fds': return `open file descriptors > ${r.threshold}${d}`;
    case 'proc_memory': return `memory > ${r.threshold} MB${d}`;
    case 'system_load': return `load/core > ${r.threshold}%${d}`;
    case 'restart_loop': return `${r.count} crashes in ${fmtDur(r.window_s * 1000)}`;
    case 'log_errors': return `${r.count} log lines in ${fmtDur(r.window_s * 1000)}` + (r.pattern ? ` matching /${r.pattern}/` : '') + (r.stream ? ` (${r.stream})` : '');
    case 'log_pattern': return `${r.count} log lines ${r.match_mode === 'regex' ? 'matching /' + r.pattern + '/' : 'containing "' + r.pattern + '"'}${r.ignore_case ? ' (any case)' : ''} in ${fmtDur(r.window_s * 1000)}${r.scope && r.scope !== 'process' ? ' per ' + r.scope : ''}${r.stream ? ' (' + r.stream + ')' : ''}${d}`;
    case 'deployment': return 'new git revision' + (r.window_s ? ` (alert stays ${fmtDur(r.window_s * 1000)})` : '');
    case 'custom_metric': return `${r.metric} ${r.comparison} ${r.threshold}${d}`;
    case 'agent_outdated': return `pm2go older than the newest release for ${r.threshold} days`;
    case 'update_failed': return 'update failed or rolled back' + (r.window_s ? ` (alert stays ${fmtDur(r.window_s * 1000)})` : ' (alert stays 24h)');
    case 'route_latency': return `${r.route && r.route !== '*' ? r.route : 'any route'}: p95 > ${r.threshold} ms over ${fmtDur((r.window_s || 300) * 1000)}${d}`;
    case 'route_error_rate': return `${r.route && r.route !== '*' ? r.route : 'any route'}: 5xx > ${r.threshold}% over ${fmtDur((r.window_s || 300) * 1000)}${d}`;
    case 'backup_stale': return 'no good hub backup for ' + (r.threshold ? r.threshold + ' h' : 'longer than backup_max_age');
    case 'backup_failed': return 'hub backup failed after its retries';
    case 'proc_status': return 'process errored' + d;
    case 'proc_unhealthy': return 'health check failing' + d;
    case 'server_offline': return 'no data' + (r.duration_s ? ' for ' + fmtDur(r.duration_s * 1000) : '');
  }
  return r.type;
}
const LOG_PATTERN_MAX = 500;
// logPatternProblem is the browser-side check of a log_pattern rule; the hub checks again and is the authority (alerts_logpattern.go).
function logPatternProblem(b) {
  if (!b.pattern || !b.pattern.trim()) return 'Enter the text or expression to look for';
  if ([...b.pattern].length > LOG_PATTERN_MAX) return `The pattern is too long: at most ${LOG_PATTERN_MAX} characters`;
  if (b.match_mode === 'regex') {
    try { new RegExp(b.pattern); } catch (e) { return 'Not a valid regular expression: ' + e.message; }
    if (/\\[1-9]|\(\?<?[=!]/.test(b.pattern)) return 'RE2 has no backreferences or lookaround';
  }
  if (!(b.count > 0) || !(b.window_s > 0)) return 'Matching lines and the window must be more than 0';
  if (b.window_s > 86400) return 'The window can be at most one day (86400 seconds)';
  if (b.count > 100000) return 'Matching lines can be at most 100000';
  return '';
}
async function ruleForm(rule, done) {
  const r = rule || { name: '', enabled: true, level: 'warning', type: 'proc_cpu', server: '', process: '', threshold: 80, duration_s: 300, window_s: 300, count: 5, pattern: '', stream: '', repeat_s: 0, notify_resolved: true, chats: [], destinations: [], description: '', runbook_url: '', flap_count: 0, flap_window_s: 0 };
  const dests = await api('/api/channels');
  const f = {};
  const mk = (key, type = 'text') => { if (!f[key]) f[key] = h('input', { type, value: r[key] ?? '' }); return f[key]; };
  const inp = (key, label, type = 'text', cls = '') => h('div', { class: cls }, h('label', {}, label), mk(key, type));
  f.level = h('select', {}, ['info', 'warning', 'critical'].map(l => h('option', { value: l, selected: l === r.level }, l)));
  f.type = h('select', { on: { change: sync } }, Object.entries(RULE_TYPES).map(([k, [lbl]]) => h('option', { value: k, selected: k === r.type }, lbl)));
  f.stream = h('select', {}, [['', 'both'], ['out', 'stdout'], ['err', 'stderr']].map(([v, l]) => h('option', { value: v, selected: v === r.stream }, l)));
  f.mode = h('select', {}, [['contains', 'contains this text'], ['regex', 'matches this regular expression (RE2)']].map(([v, l]) => h('option', { value: v, selected: v === (r.match_mode || 'contains') }, l)));
  f.scope = h('select', {}, [['process', 'each process'], ['namespace', 'each namespace (all its processes together)'], ['host', 'each server (all processes together)']].map(([v, l]) => h('option', { value: v, selected: v === (r.scope || 'process') }, l)));
  f.ic = h('input', { type: 'checkbox', checked: !!r.ignore_case });
  f.cmp = h('select', {}, ['>', '<'].map(c => h('option', { value: c, selected: c === (r.comparison || '>') }, c)));
  f.flapOn = h('input', { type: 'checkbox', checked: (r.flap_count ?? 0) >= 0 }); f.flapCrit = h('input', { type: 'checkbox', checked: r.flap_notify_critical !== false });
  f.flapCount = h('input', { type: 'number', min: 1, value: r.flap_count > 0 ? r.flap_count : '', placeholder: '4' }); f.flapWin = h('input', { type: 'number', min: 1, value: r.flap_window_s ? Math.round(r.flap_window_s / 60) : '', placeholder: '30' });
  f.enabled = h('input', { type: 'checkbox', checked: r.enabled }); f.nr = h('input', { type: 'checkbox', checked: r.notify_resolved });
  // a rule from before channels names Telegram chat ids: tick the channel of that chat
  const destBoxes = dests.map(d => ({ d, box: h('input', { type: 'checkbox', checked: (r.destinations || []).includes(d.id) || (d.kind === 'telegram' && (r.chats || []).includes(d.chat_id)) }) }));
  const groups = {
    threshold: () => [inp('threshold', 'Threshold', 'number'), inp('duration_s', 'Must hold for (seconds)', 'number')],
    count: () => [inp('count', 'Crash count', 'number'), inp('window_s', 'Window (seconds)', 'number')],
    log: () => [inp('count', 'Matching lines', 'number'), inp('window_s', 'Window (seconds)', 'number'), inp('pattern', 'Regex (empty = error/fatal/panic/exception)'), h('div', {}, h('label', {}, 'Stream'), f.stream)],
    logpat: () => [h('div', {}, h('label', {}, 'A log line'), f.mode), inp('pattern', `Text or expression (at most ${LOG_PATTERN_MAX} characters)`), h('div', {}, h('label', { class: 'check' }, f.ic, 'Ignore case')), inp('count', 'Matching lines', 'number'), inp('window_s', 'Within (seconds)', 'number'), inp('duration_s', 'Must hold for (seconds)', 'number'), h('div', {}, h('label', {}, 'Stream'), f.stream), h('div', {}, h('label', {}, 'Count and alert per'), f.scope), h('div', { class: 'sub full' }, 'The alert shows the last matching line with secrets masked. Regular expressions use RE2 (no backreferences or lookaround). A rule checks at most 2000 lines per second; extra lines are skipped and the alert says so.')],
    window: () => [inp('window_s', 'Stay active for (seconds, empty = 60)', 'number')],
    dur: () => [inp('duration_s', 'Must hold for (seconds)', 'number')],
    days: () => [inp('threshold', 'Days the newer version has been out before alerting', 'number')],
    ufail: () => [inp('window_s', 'Stay active for (seconds, empty = 24 hours)', 'number')],
    route: () => [inp('route', 'Route (as shown on the process page, empty = every route)'), inp('threshold', 'Threshold (ms for p95, percent for error rate)', 'number'), inp('window_s', 'Window (seconds, empty = 300)', 'number'), inp('count', 'Fewest requests in the window (empty = 10)', 'number'), inp('duration_s', 'Must hold for (seconds)', 'number')],
    mount: () => [inp('mount', 'Mount point (glob such as /data or /mnt/*, empty = every mount)'), inp('threshold', 'Used percent', 'number'), inp('duration_s', 'Must hold for (seconds)', 'number')],
    custom: () => [inp('metric', 'Metric name (as reported by the SDK, e.g. queue_len or latency.p95)'), h('div', {}, h('label', {}, 'Alert when the value is'), f.cmp), inp('threshold', 'Threshold', 'number'), inp('duration_s', 'Must hold for (seconds)', 'number')],
  };
  const dyn = h('div', { class: 'form full', style: 'grid-column:1/-1' });
  function sync() {
    const kind = RULE_TYPES[f.type.value][1];
    dyn.replaceChildren(...(groups[kind] || groups.dur)());
  }
  const modal = h('div', { class: 'modal', on: { click: e => { if (e.target === modal) modal.remove(); } } }, h('div', { class: 'card' },
    h('h1', {}, rule ? 'Edit rule' : 'New rule'),
    h('div', { class: 'form' }, inp('name', 'Name', 'text', 'full'), h('div', {}, h('label', {}, 'Level'), f.level), h('div', {}, h('label', {}, 'Type'), f.type),
      inp('server', 'Server (empty = all)'), inp('process', 'Process (empty = all)'), dyn,
      inp('repeat_s', 'Remind every (seconds, 0 = never)', 'number'),
      inp('description', 'Description (shown with the alert and in messages)', 'text', 'full'), inp('runbook_url', 'Runbook link (https:// or http://)', 'text', 'full'),
      h('div', { class: 'full' }, h('label', { class: 'check' }, f.flapOn, 'Detect flapping (hold firing and resolved messages while the alert flips)'),
        h('div', { class: 'row' }, h('div', {}, h('label', {}, 'More than this many cycles (empty = 4)'), f.flapCount), h('div', {}, h('label', {}, 'within minutes (empty = 30)'), f.flapWin)),
        h('label', { class: 'check' }, f.flapCrit, 'Critical rules: send one reminder an hour while flapping')),
      h('div', { class: 'full' }, h('label', { class: 'check' }, f.enabled, 'Enabled'), h('label', { class: 'check' }, f.nr, 'Send a message when resolved')),
      h('div', { class: 'full' }, h('label', {}, 'Send to (none ticked = every enabled channel whose minimum level allows it)'),
        destBoxes.length ? destBoxes.map(({ d, box }) => h('label', { class: 'check' }, box, `${d.name} (${CHANNEL_LABEL[d.kind] || d.kind}, min ${d.min_level}${d.enabled ? '' : ', disabled'})`)) : h('div', { class: 'sub' }, 'No channels yet. Add one under Channels.'))),
    h('div', { class: 'row', style: 'margin-top:14px' }, h('button', { class: 'primary', on: { click: async () => {
      const kind = RULE_TYPES[f.type.value][1];
      const vis = { threshold: ['threshold', 'duration_s'], count: ['count', 'window_s'], log: ['count', 'window_s', 'pattern'], logpat: ['count', 'window_s', 'pattern', 'duration_s'], window: ['window_s'], custom: ['threshold', 'duration_s'], mount: ['threshold', 'duration_s'], route: ['threshold', 'duration_s', 'window_s', 'count'], days: ['threshold'], ufail: ['window_s'], '': ['duration_s'] }[kind] || [];
      const num = k => (f[k] && vis.includes(k) ? Number(f[k].value) || 0 : (k === 'repeat_s' ? Number(f[k].value) || 0 : 0));
      const body = { name: f.name.value.trim(), enabled: f.enabled.checked, level: f.level.value, type: f.type.value, server: f.server.value.trim(), process: f.process.value.trim(),
        threshold: num('threshold'), duration_s: num('duration_s'), window_s: num('window_s'), count: num('count'), pattern: (kind === 'log' || kind === 'logpat') && f.pattern ? f.pattern.value : '', stream: kind === 'log' || kind === 'logpat' ? f.stream.value : '',
        match_mode: kind === 'logpat' ? f.mode.value : '', ignore_case: kind === 'logpat' && f.ic.checked, scope: kind === 'logpat' ? f.scope.value : '',
        metric: kind === 'custom' ? f.metric.value.trim() : '', comparison: kind === 'custom' ? f.cmp.value : '', route: kind === 'route' ? f.route.value.trim() : '', mount: kind === 'mount' ? f.mount.value.trim() : '',
        repeat_s: num('repeat_s'), notify_resolved: f.nr.checked, destinations: destBoxes.filter(x => x.box.checked).map(x => x.d.id),
        description: f.description.value.trim(), runbook_url: f.runbook_url.value.trim(),
        flap_count: f.flapOn.checked ? Math.max(0, Math.floor(Number(f.flapCount.value) || 0)) : -1, flap_window_s: Math.max(0, Math.floor(Number(f.flapWin.value) || 0)) * 60, flap_notify_critical: f.flapCrit.checked,
        chats: (r.chats || []).filter(id => !dests.some(d => d.kind === 'telegram' && d.chat_id === id)) }; // keep only chat ids no channel covers, so the rule's reach never widens
      const bad = kind === 'logpat' ? logPatternProblem(body) : '';
      if (bad) { toast(bad, true); return; }
      try { await api(rule ? '/api/alerts/rules/' + rule.id : '/api/alerts/rules', { method: rule ? 'PUT' : 'POST', body }); modal.remove(); done(); }
      catch (e) { toast(e.message, true); } } } }, 'Save'), h('button', { on: { click: () => modal.remove() } }, 'Cancel'))));
  document.body.append(modal);
  sync();
}
registerNav('#/alerts', 'Alerts');
registerPage('alerts', pageAlerts);

if (typeof module !== 'undefined' && module.exports) module.exports = { logPatternProblem, LOG_PATTERN_MAX };
