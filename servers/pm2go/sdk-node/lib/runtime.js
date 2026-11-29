'use strict';

const { registerCollector } = require('./metrics');

let enabled = false;

// enableRuntimeMetrics reports node.eventloop_lag_ms (mean) and
// node.eventloop_lag_p99_ms of the last interval, node.heap_used and node.rss
// (bytes), node.gc_count (counter) and node.gc_pause_ms (the latest pause).
function enableRuntimeMetrics() {
  if (enabled) return;
  enabled = true;
  let loop = null;
  try {
    const { monitorEventLoopDelay, PerformanceObserver } = require('perf_hooks');
    loop = monitorEventLoopDelay({ resolution: 10 });
    loop.enable();
    if (loop.unref) loop.unref();
    var state = { gcCount: 0, gcPause: 0 };
    try {
      const obs = new PerformanceObserver((list) => {
        for (const e of list.getEntries()) { state.gcCount++; state.gcPause = e.duration; }
      });
      obs.observe({ entryTypes: ['gc'] });
      if (obs.unref) obs.unref();
    } catch (_) { /* gc entries not available */ }
  } catch (_) { /* perf_hooks missing: heap numbers only */ }
  const st = state || { gcCount: 0, gcPause: 0 };
  registerCollector('node.runtime', {
    kind: 'node.runtime',
    collect(emit) {
      const mem = process.memoryUsage();
      let mean = 0;
      let p99 = 0;
      if (loop && loop.count > 0) { mean = loop.mean / 1e6; p99 = loop.percentile(99) / 1e6; }
      if (loop) loop.reset();
      emit('node.eventloop_lag_ms', mean, 'gauge');
      emit('node.eventloop_lag_p99_ms', p99, 'gauge');
      emit('node.heap_used', mem.heapUsed, 'gauge');
      emit('node.rss', mem.rss, 'gauge');
      emit('node.gc_count', st.gcCount, 'counter');
      emit('node.gc_pause_ms', st.gcPause, 'gauge');
    },
  });
}

module.exports = { enableRuntimeMetrics };
