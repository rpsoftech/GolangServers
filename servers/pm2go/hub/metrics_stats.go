package hub

import (
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Hub self-metrics. Everything here is an atomic counter or a tiny map behind
// sync.Map, so the hot paths (snapshot ingest, delivery, requests) never wait
// for a scrape. See docs/knowledge-base/pm2go-metrics.md.

// durStat is a count, a sum and a maximum of durations in nanoseconds.
type durStat struct{ n, sum, last, max atomic.Int64 }

func (d *durStat) observe(since time.Time) { d.add(time.Since(since)) }

func (d *durStat) add(v time.Duration) {
	ns := v.Nanoseconds()
	d.n.Add(1)
	d.sum.Add(ns)
	d.last.Store(ns)
	for {
		m := d.max.Load()
		if ns <= m || d.max.CompareAndSwap(m, ns) {
			return
		}
	}
}

type deliveryStat struct{ ok, failed, dropped, suppressed atomic.Int64 }

type hubStatsT struct {
	events     atomic.Int64 // rows written to the events table
	evalDur    durStat      // one alert evaluation pass
	sqliteDur  durStat      // one metrics persist transaction (hub.db write)
	deliveries sync.Map     // channel kind -> *deliveryStat
	routes     sync.Map     // "pattern|class" -> *routeStat
	wsClients  sync.Map     // pattern -> *atomic.Int64
}

var hubStats hubStatsT

// delivery counts one notification result by channel kind. The kind is one of
// the fixed channel kinds, never user text, so the cardinality is bounded.
func (h *hubStatsT) delivery(kind, status string) {
	v, _ := h.deliveries.LoadOrStore(kind, &deliveryStat{})
	d := v.(*deliveryStat)
	switch status {
	case DeliveryOK:
		d.ok.Add(1)
	case DeliveryFailed:
		d.failed.Add(1)
	case DeliveryDropped:
		d.dropped.Add(1)
	case DeliverySuppressed:
		d.suppressed.Add(1)
	}
}

// runEvaluate is Engine.Run with the duration of each pass recorded.
func runEvaluate(e *Engine, every time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			start := time.Now()
			e.Evaluate()
			hubStats.evalDur.observe(start)
		}
	}
}

// ---- HTTP request metrics ----

var httpBuckets = []float64{0.005, 0.025, 0.1, 0.25, 1, 2.5, 10}

type routeStat struct {
	buckets [8]atomic.Int64 // len(httpBuckets)+1: the last slot is above every bound
	sumNs   atomic.Int64
	count   atomic.Int64
}

type metricsWriter struct {
	http.ResponseWriter
	status int
}

func (w *metricsWriter) WriteHeader(c int) {
	if w.status == 0 {
		w.status = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *metricsWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *metricsWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// routeLabel is the mux pattern, which is a fixed set (never the raw path).
func routeLabel(r *http.Request) string {
	if r.Pattern == "" {
		return "unmatched"
	}
	return r.Pattern
}

// wsPaths are the websocket routes; they stay open for hours, so they are
// counted as connected clients and not as request latency.
var wsPaths = map[string]string{"/agent/ws": "agent", "/api/logs/ws": "logs"}

// httpMetrics counts requests and times them by route pattern and status class.
func httpMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kind, ok := wsPaths[r.URL.Path]; ok {
			v, _ := hubStats.wsClients.LoadOrStore(kind, &atomic.Int64{})
			g := v.(*atomic.Int64)
			g.Add(1)
			defer g.Add(-1)
			next.ServeHTTP(w, r)
			return
		}
		mw := &metricsWriter{ResponseWriter: w}
		start := time.Now()
		next.ServeHTTP(mw, r) // the mux sets r.Pattern on this request while routing
		el := time.Since(start)
		st := mw.status
		if st == 0 {
			st = 200
		}
		key := routeLabel(r) + "|" + strconv.Itoa(st/100) + "xx"
		v, ok := hubStats.routes.Load(key)
		if !ok {
			v, _ = hubStats.routes.LoadOrStore(key, &routeStat{})
		}
		rs := v.(*routeStat)
		i := 0
		for i < len(httpBuckets) && el.Seconds() > httpBuckets[i] {
			i++
		}
		rs.buckets[i].Add(1)
		rs.sumNs.Add(el.Nanoseconds())
		rs.count.Add(1)
	})
}
