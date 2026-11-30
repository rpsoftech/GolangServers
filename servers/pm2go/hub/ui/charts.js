'use strict';
// Line chart and chart colours.
// marks: optional [{ t, label }] drawn as vertical lines (deployments); label is the tooltip.
// chartGeometry computes the scales, grid, series paths and mark positions of a line chart in
// SVG units. It touches no DOM, so it is unit tested (hub/uitest). Returns null with fewer than
// two points in total.
function chartGeometry({ series, max = null, marks = [], W = 420, H = 130, L = 38, R = 8, T = 6, B = 18 }) {
  const pts = series.flatMap(s => s.points);
  if (pts.length < 2) return null;
  const t0 = Math.min(...pts.map(p => p.t)), t1 = Math.max(...pts.map(p => p.t));
  let top = max ?? Math.max(...pts.map(p => p.v)) * 1.15; if (top <= 0) top = 1;
  const x = t => L + (t1 === t0 ? 0 : (t - t0) / (t1 - t0)) * (W - L - R);
  const y = v => T + (1 - Math.min(v, top) / top) * (H - T - B);
  return {
    W, H, L, R, T, B, t0, t1, top,
    grid: [0, 1, 2, 3].map(i => { const v = top * i / 3; return { v, y: y(v) }; }),
    paths: series.filter(s => s.points.length >= 2).map(s => ({
      d: s.points.map((p, i) => (i ? 'L' : 'M') + x(p.t).toFixed(1) + ' ' + y(p.v).toFixed(1)).join(' '), color: s.color })),
    marks: marks.filter(m => m.t >= t0 && m.t <= t1).map(m => ({ x: x(m.t).toFixed(1), label: m.label })),
  };
}
function lineChart({ title, series, unit = '', max = null, fmt = v => v.toFixed(1), marks = [] }) {
  const box = h('div', { class: 'chart' });
  const latest = series.map(s => s.points.length ? s.points[s.points.length - 1].v : null).filter(v => v != null);
  box.append(h('div', { class: 't' }, h('span', {}, title), h('b', {}, latest.length ? fmt(latest[0]) + unit : '–')));
  const g = chartGeometry({ series, max, marks });
  if (!g) { box.append(h('div', { class: 'empty' }, 'collecting data…')); return box; }
  const { W, H, L, R, T, B } = g;
  const NS = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(NS, 'svg'); svg.setAttribute('viewBox', `0 0 ${W} ${H}`); svg.setAttribute('width', '100%');
  const el = (n, a, txt) => { const e = document.createElementNS(NS, n); for (const k in a) e.setAttribute(k, a[k]); if (txt != null) e.textContent = txt; svg.append(e); return e; };
  for (const { v, y: yy } of g.grid) {
    el('line', { x1: L, x2: W - R, y1: yy, y2: yy, stroke: cssVar('--grid', '#2a313c'), 'stroke-width': 1 });
    el('text', { x: L - 4, y: yy + 3, 'text-anchor': 'end' }, fmt(v));
  }
  el('text', { x: L, y: H - 4 }, clock(g.t0)); el('text', { x: W - R, y: H - 4, 'text-anchor': 'end' }, clock(g.t1));
  for (const p of g.paths) el('path', { d: p.d, fill: 'none', stroke: p.color, 'stroke-width': 1.6, 'stroke-linejoin': 'round' });
  for (const m of g.marks) {
    el('line', { x1: m.x, x2: m.x, y1: T, y2: H - B, stroke: C.amber, 'stroke-width': 1, 'stroke-dasharray': '3 3', class: 'mark' });
    // a wide transparent line is the hover target; the title child is the tooltip
    const hit = el('line', { x1: m.x, x2: m.x, y1: T, y2: H - B, stroke: 'transparent', 'stroke-width': 9, class: 'mark-hit' });
    const tip = document.createElementNS(NS, 'title'); tip.textContent = m.label || 'deployment'; hit.append(tip);
  }
  box.append(svg);
  if (series.length > 1) box.append(h('div', { class: 'legend' }, series.map(s => h('span', {}, h('i', { style: 'background:' + s.color }), s.label))));
  return box;
}
// cssVar reads a theme colour (theme.js); the fallbacks are the dark theme values and serve the unit tests.
const cssVar = (name, fallback) => typeof readCssVar === 'function' ? readCssVar(name, fallback) : fallback;
// C holds the chart colours. They are getters so a theme change shows at the next draw.
const C = {
  get blue() { return cssVar('--c-blue', '#4f8cff'); }, get green() { return cssVar('--c-green', '#3fb950'); },
  get amber() { return cssVar('--c-amber', '#d29922'); }, get red() { return cssVar('--c-red', '#f85149'); }, get purple() { return cssVar('--c-purple', '#a371f7'); },
};
const pointsOf = (arr, f) => (arr || []).map(p => ({ t: p.ts, v: f(p) }));
// Unit tests (node --test, hub/uitest) load this file with require; in the browser `module` does not exist.
if (typeof module !== 'undefined' && module.exports) module.exports = { chartGeometry, C, pointsOf };
