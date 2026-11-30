'use strict';

// Metric registry. Metrics work (and are cheap) when the app does not run
// under pm2go: they are simply never reported.

const MAX_NAME = 128;
const MAX_METRICS = 200;
const HIST_RESERVOIR = 1024;
const METER_WINDOW_S = 60;

const registry = new Map(); // name -> collector
const clock = { now: () => Date.now() }; // replaced in tests

const finite = (v) => typeof v === 'number' && Number.isFinite(v);

function register(name, collector, kind) {
  if (typeof name !== 'string' || name === '' || Buffer.byteLength(name) > MAX_NAME) return { c: collector, ok: false };
  const old = registry.get(name);
  if (old) {
    if (kind && old.kind === kind) return { c: old, ok: true };
    registry.set(name, collector); // another kind, or a new callback, replaces
    return { c: collector, ok: true };
  }
  if (registry.size >= MAX_METRICS) return { c: collector, ok: false };
  registry.set(name, collector);
  return { c: collector, ok: true };
}

class Gauge {
  constructor(name) { this.kind = 'gauge'; this.name = name; this.v = 0; }
  set(v) { if (finite(v)) this.v = v; }
  add(d) { if (finite(d)) this.v += d; }
  collect(emit) { emit(this.name, this.v, 'gauge'); }
}

class GaugeFn {
  constructor(name, fn) { this.kind = 'gaugefn'; this.name = name; this.fn = fn; }
  collect(emit) {
    try {
      const v = this.fn();
      if (finite(v)) emit(this.name, v, 'gauge');
    } catch (_) { /* a throwing callback must not stop the report */ }
  }
}

class Counter {
  constructor(name) { this.kind = 'counter'; this.name = name; this.v = 0; }
  inc() { this.v += 1; }
  add(d) { if (finite(d) && d > 0) this.v += d; }
  collect(emit) { emit(this.name, this.v, 'counter'); }
}

class Meter {
  constructor(name) {
    this.kind = 'meter'; this.name = name;
    this.b = new Array(METER_WINDOW_S).fill(0);
    this.last = 0;
    this.born = Math.floor(clock.now() / 1000);
  }
  advance(s) {
    if (this.last === 0 || s - this.last >= METER_WINDOW_S) {
      this.b.fill(0);
      this.last = s;
      return;
    }
    for (; this.last < s; this.last++) this.b[(this.last + 1) % METER_WINDOW_S] = 0;
  }
  mark(n = 1) {
    if (!finite(n) || n <= 0) return;
    const s = Math.floor(clock.now() / 1000);
    if (s < this.last) return;
    this.advance(s);
    this.b[s % METER_WINDOW_S] += n;
  }
  rate() {
    const s = Math.floor(clock.now() / 1000);
    if (s > this.last) this.advance(s);
    let sum = 0;
    for (const v of this.b) sum += v;
    const w = Math.min(Math.max(s - this.born + 1, 1), METER_WINDOW_S);
    return sum / w;
  }
  collect(emit) { emit(this.name, this.rate(), 'meter'); }
}

class Histogram {
  constructor(name) { this.kind = 'histogram'; this.name = name; this.vals = []; this.next = 0; this.count = 0; }
  observe(v) {
    if (!finite(v)) return;
    if (this.vals.length < HIST_RESERVOIR) this.vals.push(v);
    else { this.vals[this.next] = v; this.next = (this.next + 1) % HIST_RESERVOIR; }
    this.count++;
  }
  collect(emit) {
    if (this.vals.length === 0) return;
    const vals = this.vals.slice().sort((a, b) => a - b);
    const sum = vals.reduce((a, b) => a + b, 0);
    const pct = (p) => vals[Math.ceil(p * vals.length) - 1];
    emit(this.name + '.count', this.count, 'histogram');
    emit(this.name + '.mean', sum / vals.length, 'histogram');
    emit(this.name + '.p50', pct(0.5), 'histogram');
    emit(this.name + '.p95', pct(0.95), 'histogram');
    emit(this.name + '.p99', pct(0.99), 'histogram');
  }
}

// gauge(name) returns a settable gauge; gauge(name, fn) reports fn() on every send.
function gauge(name, fn) {
  if (typeof fn === 'function') {
    register(name, new GaugeFn(name, fn));
    return undefined;
  }
  return register(name, new Gauge(name), 'gauge').c;
}
const counter = (name) => register(name, new Counter(name), 'counter').c;
const meter = (name) => register(name, new Meter(name), 'meter').c;
const histogram = (name) => register(name, new Histogram(name), 'histogram').c;

// Adds a collector that is not tied to one name (runtime metrics).
function registerCollector(name, collector) {
  register(name, collector, collector.kind);
}

function collectAll() {
  const values = {};
  const types = {};
  for (const c of Array.from(registry.values())) {
    try {
      c.collect((name, v, typ) => {
        if (name && Buffer.byteLength(name) <= MAX_NAME + '.count'.length && finite(v) && (name in values || Object.keys(values).length < MAX_METRICS)) {
          values[name] = v;
          types[name] = typ;
        }
      });
    } catch (_) { /* never throw into the app */ }
  }
  return { values, types };
}

module.exports = { gauge, counter, meter, histogram, collectAll, registerCollector, clock, registry, MAX_NAME };
