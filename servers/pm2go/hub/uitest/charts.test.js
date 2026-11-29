'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { ui } = require('./env.js');
const { chartGeometry, pointsOf, C } = ui('charts.js');

const line = (...pts) => ({ color: '#fff', points: pts.map(([t, v]) => ({ t, v })) });

test('chartGeometry needs two points in total', () => {
  assert.equal(chartGeometry({ series: [] }), null);
  assert.equal(chartGeometry({ series: [line([0, 1])] }), null);
  assert.notEqual(chartGeometry({ series: [line([0, 1]), line([5, 2])] }), null, 'two series with one point each are enough');
});

test('chartGeometry scales time to the plot width and value to its height', () => {
  const g = chartGeometry({ series: [line([0, 0], [100, 10])] });
  assert.ok(Math.abs(g.top - 11.5) < 1e-9, 'headroom is 15% above the highest value');
  assert.equal(g.paths.length, 1);
  assert.equal(g.paths[0].d, 'M38.0 112.0 L412.0 19.8');
  assert.equal(g.paths[0].color, '#fff');
});

test('chartGeometry honours an explicit max and clamps values above it', () => {
  const g = chartGeometry({ series: [line([0, 50], [10, 500])], max: 100 });
  assert.equal(g.top, 100);
  assert.equal(g.paths[0].d, 'M38.0 59.0 L412.0 6.0');
  assert.deepEqual(g.grid.map(t => t.v), [0, 100 / 3, 200 / 3, 100]);
  assert.equal(g.grid[0].y, 112);
  assert.equal(g.grid[3].y, 6);
});

test('chartGeometry survives all-zero values and identical timestamps', () => {
  const g = chartGeometry({ series: [line([5, 0], [5, 0])] });
  assert.equal(g.top, 1, 'top never reaches 0 (division by zero)');
  assert.equal(g.paths[0].d, 'M38.0 112.0 L38.0 112.0', 'one timestamp: x does not become NaN');
  assert.ok(!JSON.stringify(g).includes('NaN') && !JSON.stringify(g).includes('null'));
});

test('chartGeometry draws only series with two points but scales on all of them', () => {
  const g = chartGeometry({ series: [line([0, 1], [10, 2]), line([20, 100])], max: 100 });
  assert.equal(g.paths.length, 1);
  assert.equal(g.t1, 20, 'the lone point still widens the time range');
});

test('chartGeometry keeps only marks inside the time range', () => {
  const g = chartGeometry({ series: [line([0, 1], [100, 2])], marks: [{ t: -1, label: 'before' }, { t: 50, label: 'mid' }, { t: 100, label: 'edge' }, { t: 101, label: 'after' }] });
  assert.deepEqual(g.marks.map(m => m.label), ['mid', 'edge']);
  assert.equal(g.marks[0].x, '225.0');
  assert.equal(g.marks[1].x, '412.0');
});

test('pointsOf maps API rows and tolerates a missing list', () => {
  assert.deepEqual(pointsOf([{ ts: 1, cpu: 2 }, { ts: 3, cpu: 4 }], p => p.cpu), [{ t: 1, v: 2 }, { t: 3, v: 4 }]);
  assert.deepEqual(pointsOf(null, p => p), []);
  assert.deepEqual(pointsOf(undefined, p => p), []);
});

test('the palette has the colours the pages ask for', () => {
  for (const k of ['blue', 'green', 'amber', 'red', 'purple']) assert.match(C[k], /^#[0-9a-f]{6}$/);
});
