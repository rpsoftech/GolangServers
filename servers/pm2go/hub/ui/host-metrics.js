'use strict';
// Host metrics charts (issue #165): disk per mount, network per interface and
// errors on the server page; file descriptors, threads and IO on the process
// page; the setting for how often the hub stores a sample.
const MOUNT_COLORS = () => [C.blue, C.green, C.purple, C.amber, C.red];
const mountLabel = p => p.length > 24 ? '…' + p.slice(-23) : p;

// hostMetricCharts returns the extra charts of the server page. An empty list
// (host without mounts or interfaces, or an older agent) shows nothing.
async function hostMetricCharts(server, range, marks) {
  const m = await api(`/api/servers/${encodeURIComponent(server)}/host-metrics?range=${range}`);
  const out = [], colors = MOUNT_COLORS();
  const mounts = Object.keys(m.mounts || {}).sort();
  if (mounts.length) {
    out.push(lineChart({
      marks, title: 'Disk per mount', unit: '%', max: 100, fmt: v => v.toFixed(0),
      series: mounts.map((k, i) => ({ label: mountLabel(k), color: colors[i % colors.length], points: pointsOf(m.mounts[k], p => p.pct) })),
    }));
  }
  const nets = Object.keys(m.nets || {}).sort();
  if (nets.length) {
    out.push(lineChart({
      marks, title: 'Network in per interface', unit: '/s', fmt: fmtBytes,
      series: nets.map((k, i) => ({ label: k, color: colors[i % colors.length], points: pointsOf(m.nets[k], p => p.rx) })),
    }));
    out.push(lineChart({
      marks, title: 'Network out per interface', unit: '/s', fmt: fmtBytes,
      series: nets.map((k, i) => ({ label: k, color: colors[i % colors.length], points: pointsOf(m.nets[k], p => p.tx) })),
    }));
    out.push(lineChart({
      marks, title: 'Network errors (since boot)', fmt: v => v.toFixed(0),
      series: nets.flatMap((k, i) => [
        { label: k + ' rx', color: colors[i % colors.length], points: pointsOf(m.nets[k], p => p.rx_err) },
        { label: k + ' tx', color: colors[(i + 3) % colors.length], points: pointsOf(m.nets[k], p => p.tx_err) }]),
    }));
  }
  return out;
}

// procHostCharts returns the file descriptor, thread and IO charts of a process
// (summed over its instances). The charts stay empty on hosts that do not report them.
async function procHostCharts(server, name, range, marks) {
  const m = await api(`/api/servers/${encodeURIComponent(server)}/host-metrics?range=${range}&proc=${encodeURIComponent(name)}`);
  const pr = (m.procs || {})[name];
  if (!pr || !pr.length || !pr.some(p => p.fds || p.threads || p.io_r || p.io_w)) return [];
  return [
    lineChart({ marks, title: 'Open file descriptors', fmt: v => v.toFixed(0), series: [{ label: 'fds', color: C.blue, points: pointsOf(pr, p => p.fds) }] }),
    lineChart({ marks, title: 'Threads', fmt: v => v.toFixed(0), series: [{ label: 'threads', color: C.purple, points: pointsOf(pr, p => p.threads) }] }),
    lineChart({ marks, title: 'Disk IO', unit: '/s', fmt: fmtBytes, series: [{ label: 'read', color: C.green, points: pointsOf(pr, p => p.io_r) }, { label: 'write', color: C.amber, points: pointsOf(pr, p => p.io_w) }] }),
  ];
}

// hostMetricsCard is the setting of how often the hub stores a sample.
async function hostMetricsCard() {
  const s = await api('/api/settings/host-metrics');
  const iv = h('input', { type: 'number', min: s.min_s, max: s.max_s, value: s.interval_s || '', placeholder: String(s.effective_s), style: 'width:90px' });
  return h('div', { class: 'card' },
    h('div', { class: 'sub' }, `How often the hub stores a host and process sample for the charts, in seconds (${s.min_s} to ${s.max_s}, empty = 10). The daemon samples every 2 seconds by default (pm2go daemon --sample-interval). A longer interval keeps the database smaller.`),
    h('div', { class: 'row' }, h('label', {}, 'Store every (s)'), iv,
      h('button', { class: 'primary', on: { click: async () => {
        try { await api('/api/settings/host-metrics', { method: 'PUT', body: { interval_s: Number(iv.value) || 0 } }); toast('saved'); } catch (e) { toast(e.message, true); }
      } } }, 'Save')));
}
