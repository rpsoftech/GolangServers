package hub

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Transaction tracing (issue #104): per-route statistics and request traces
// reported by apps that use servers/pm2go/sdk/trace. Wire format:
// pm2go-sdk-protocol.md, behaviour: pm2go-tracing.md.

const schemaV7 = `
CREATE TABLE route_stats_1m (
  server TEXT NOT NULL, proc TEXT NOT NULL, route TEXT NOT NULL, method TEXT NOT NULL, ts INTEGER NOT NULL,
  count INTEGER NOT NULL, errors INTEGER NOT NULL, sum_us INTEGER NOT NULL, max_us INTEGER NOT NULL,
  first_ts INTEGER NOT NULL, last_ts INTEGER NOT NULL, buckets TEXT NOT NULL,
  PRIMARY KEY (server, proc, ts, route, method)) WITHOUT ROWID;
CREATE INDEX route_stats_ts ON route_stats_1m(ts);
CREATE TABLE traces (
  id INTEGER PRIMARY KEY AUTOINCREMENT, trace_id TEXT NOT NULL, server TEXT NOT NULL, proc TEXT NOT NULL,
  inst INTEGER NOT NULL, ts INTEGER NOT NULL, duration_us INTEGER NOT NULL, route TEXT NOT NULL,
  method TEXT NOT NULL, status INTEGER NOT NULL, error TEXT NOT NULL, nspans INTEGER NOT NULL,
  enc TEXT NOT NULL, spans BLOB NOT NULL);
CREATE INDEX traces_proc_ts ON traces(server, proc, ts);
CREATE INDEX traces_ts ON traces(ts);
`

const (
	// histGamma and histMaxIdx are the latency histogram of sdk/trace/stats.go.
	histGamma = 1.05

	statMinute        = int64(60000)
	statMemKeep       = 70 * time.Minute // minutes kept in memory for alert rules
	traceCompressOver = 4096             // span JSON larger than this is gzipped
	maxPendingTraces  = 5000
	maxAlertWindowS   = 3600
)

var histLogGamma = math.Log(histGamma)

// bucketValueUs is the representative duration of histogram bucket i, with a
// relative error of at most (gamma-1)/(gamma+1).
func bucketValueUs(i int) float64 { return 2 * math.Exp(float64(i)*histLogGamma) / (histGamma + 1) }

type statKey struct {
	server, proc, route, method string
	ts                          int64
}

// routeAgg is the merged statistics of one or more minute rows.
type routeAgg struct {
	count, errors, sumUs, maxUs int64
	first, last                 int64
	buckets                     map[int]uint32
}

func (a *routeAgg) add(b *routeAgg) {
	a.count += b.count
	a.errors += b.errors
	a.sumUs += b.sumUs
	a.maxUs = max(a.maxUs, b.maxUs)
	if b.first > 0 && (a.first == 0 || b.first < a.first) {
		a.first = b.first
	}
	a.last = max(a.last, b.last)
	if a.buckets == nil {
		a.buckets = make(map[int]uint32, len(b.buckets))
	}
	for i, n := range b.buckets {
		a.buckets[i] += n
	}
}

// quantileMs returns the q-quantile in milliseconds, 0 without data.
func (a *routeAgg) quantileMs(q float64) float64 {
	var total int64
	idx := make([]int, 0, len(a.buckets))
	for i, n := range a.buckets {
		total += int64(n)
		idx = append(idx, i)
	}
	if total == 0 {
		return 0
	}
	sort.Ints(idx)
	rank := int64(math.Ceil(q * float64(total)))
	if rank < 1 {
		rank = 1
	}
	var cum int64
	for _, i := range idx {
		cum += int64(a.buckets[i])
		if cum >= rank {
			v := bucketValueUs(i)
			if a.maxUs > 0 {
				v = math.Min(v, float64(a.maxUs))
			}
			return v / 1000
		}
	}
	return float64(a.maxUs) / 1000
}

type statRow struct {
	routeAgg
	dirty bool
}

type traceRow struct {
	server string
	t      common.TraceReport
}

// Tracing stores route statistics and traces. Statistics are merged into
// per-minute rows in memory (the rows alert rules read) and written to SQLite
// every few seconds; traces are queued and written in batches.
type Tracing struct {
	store *Store
	now   func() time.Time

	// Retention of traces: by age and by number of rows (oldest deleted first).
	// Statistics follow retention_days (Store.Prune).
	TraceRetention time.Duration
	MaxTraces      int

	mu      sync.Mutex
	rows    map[statKey]*statRow
	pending []traceRow
	dropped int64
}

func NewTracing(store *Store) *Tracing {
	return &Tracing{store: store, now: time.Now, TraceRetention: 24 * time.Hour, MaxTraces: 20000, rows: map[statKey]*statRow{}}
}

// Run flushes every 5 seconds and prunes traces every minute until stop closes.
func (t *Tracing) Run(stop <-chan struct{}) {
	fl, pr := time.NewTicker(5*time.Second), time.NewTicker(time.Minute)
	defer fl.Stop()
	defer pr.Stop()
	for {
		select {
		case <-stop:
			t.Flush()
			return
		case <-fl.C:
			t.Flush()
		case <-pr.C:
			t.Prune()
		}
	}
}

// ---- ingest ----

// OnRouteStats merges a statistics report of one app process into the minute rows.
func (t *Tracing) OnRouteStats(server string, r common.RouteStatsReport) {
	if r.Name == "" {
		return
	}
	now := t.now().UnixMilli()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, e := range r.Routes {
		if e.Route == "" || e.Count <= 0 || e.TS > now+10*60000 || e.TS < now-30*24*3600*1000 {
			continue
		}
		k := statKey{server, r.Name, e.Route, e.Method, e.TS / statMinute * statMinute}
		row := t.rows[k]
		if row == nil {
			row = t.loadRow(k) // a hub restart inside the minute must not lose the first part
			t.rows[k] = row
		}
		row.add(&routeAgg{count: e.Count, errors: e.Errors, sumUs: e.SumUs, maxUs: e.MaxUs, first: e.First, last: e.Last, buckets: e.Buckets})
		row.dirty = true
	}
}

// loadRow reads a stored row, or returns an empty one. Caller holds t.mu.
func (t *Tracing) loadRow(k statKey) *statRow {
	row := &statRow{}
	var buckets string
	err := t.store.db.QueryRow(`SELECT count, errors, sum_us, max_us, first_ts, last_ts, buckets FROM route_stats_1m
		WHERE server=? AND proc=? AND ts=? AND route=? AND method=?`, k.server, k.proc, k.ts, k.route, k.method).
		Scan(&row.count, &row.errors, &row.sumUs, &row.maxUs, &row.first, &row.last, &buckets)
	if err == nil {
		_ = json.Unmarshal([]byte(buckets), &row.buckets)
	}
	return row
}

// OnTrace queues a trace for storage.
func (t *Tracing) OnTrace(server string, tr common.TraceReport) {
	if tr.Name == "" || len(tr.Spans) == 0 {
		return
	}
	t.mu.Lock()
	if len(t.pending) >= maxPendingTraces {
		t.dropped++
	} else {
		t.pending = append(t.pending, traceRow{server, tr})
	}
	t.mu.Unlock()
}

// Dropped returns the number of traces dropped because the write queue was full.
func (t *Tracing) Dropped() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dropped
}

// ---- storage ----

// Flush writes the dirty statistics rows and the queued traces to SQLite and
// forgets rows older than the in-memory window.
func (t *Tracing) Flush() {
	t.mu.Lock()
	type kv struct {
		k statKey
		r routeAgg
	}
	var dirty []kv
	for k, row := range t.rows {
		if row.dirty {
			cp := row.routeAgg
			cp.buckets = make(map[int]uint32, len(row.buckets))
			for i, n := range row.buckets {
				cp.buckets[i] = n
			}
			dirty = append(dirty, kv{k, cp})
			row.dirty = false
		}
	}
	cut := t.now().Add(-statMemKeep).UnixMilli()
	for k, row := range t.rows {
		if k.ts < cut && !row.dirty {
			delete(t.rows, k)
		}
	}
	pend := t.pending
	t.pending = nil
	t.mu.Unlock()
	if len(dirty) == 0 && len(pend) == 0 {
		return
	}
	tx, err := t.store.db.Begin()
	if err != nil {
		log.Printf("tracing: %v", err)
		return
	}
	for _, d := range dirty {
		b, _ := json.Marshal(d.r.buckets)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO route_stats_1m(server,proc,route,method,ts,count,errors,sum_us,max_us,first_ts,last_ts,buckets)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, d.k.server, d.k.proc, d.k.route, d.k.method, d.k.ts, d.r.count, d.r.errors, d.r.sumUs, d.r.maxUs, d.r.first, d.r.last, string(b)); err != nil {
			log.Printf("tracing: %v", err)
		}
	}
	for _, p := range pend {
		spans, enc := encodeSpans(p.t.Spans)
		if _, err := tx.Exec(`INSERT INTO traces(trace_id,server,proc,inst,ts,duration_us,route,method,status,error,nspans,enc,spans)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, p.t.TraceID, p.server, p.t.Name, p.t.Instance, p.t.TS, p.t.DurationUs, p.t.Route, p.t.Method,
			p.t.Status, p.t.Error, len(p.t.Spans), enc, spans); err != nil {
			log.Printf("tracing: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("tracing: %v", err)
		return
	}
	if len(pend) > 0 {
		t.capTraces()
	}
}

func encodeSpans(spans []common.TraceSpan) ([]byte, string) {
	b, _ := json.Marshal(spans)
	if len(b) <= traceCompressOver {
		return b, "json"
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Bytes(), "gzip"
}

func decodeSpans(b []byte, enc string) ([]common.TraceSpan, error) {
	if enc == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		if b, err = io.ReadAll(zr); err != nil {
			return nil, err
		}
	}
	var out []common.TraceSpan
	return out, json.Unmarshal(b, &out)
}

// capTraces deletes the oldest traces beyond MaxTraces.
func (t *Tracing) capTraces() {
	if t.MaxTraces <= 0 {
		return
	}
	if _, err := t.store.db.Exec(`DELETE FROM traces WHERE id <= (SELECT id FROM traces ORDER BY id DESC LIMIT 1 OFFSET ?)`, t.MaxTraces); err != nil {
		log.Printf("tracing: %v", err)
	}
}

// Prune deletes traces older than TraceRetention and beyond MaxTraces.
func (t *Tracing) Prune() {
	cut := t.now().Add(-t.TraceRetention).UnixMilli()
	if _, err := t.store.db.Exec(`DELETE FROM traces WHERE ts<?`, cut); err != nil {
		log.Printf("tracing: %v", err)
	}
	t.capTraces()
}

// ---- queries ----

// RouteSummary is one row of the route table.
type RouteSummary struct {
	Route     string  `json:"route"`
	Method    string  `json:"method"`
	Count     int64   `json:"count"`
	Errors    int64   `json:"errors"`
	ErrorRate float64 `json:"error_rate"` // 0..1
	RPS       float64 `json:"rps"`
	MeanMs    float64 `json:"mean_ms"`
	P50Ms     float64 `json:"p50_ms"`
	P95Ms     float64 `json:"p95_ms"`
	P99Ms     float64 `json:"p99_ms"`
	MaxMs     float64 `json:"max_ms"`
}

// SeriesPoint is one bucket of the throughput and latency charts.
type SeriesPoint struct {
	TS     int64   `json:"ts"`
	Count  int64   `json:"count"`
	Errors int64   `json:"errors"`
	RPS    float64 `json:"rps"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	P99Ms  float64 `json:"p99_ms"`
}

// RouteReport is the answer of GET /api/servers/{name}/routes.
type RouteReport struct {
	From    int64          `json:"from"`
	To      int64          `json:"to"`
	Seconds float64        `json:"seconds"` // the time rps is computed over
	StepMs  int64          `json:"step_ms"` // width of a series bucket
	Routes  []RouteSummary `json:"routes"`
	Series  []SeriesPoint  `json:"series"`
}

func summarize(route, method string, a *routeAgg, seconds float64) RouteSummary {
	s := RouteSummary{Route: route, Method: method, Count: a.count, Errors: a.errors,
		P50Ms: a.quantileMs(0.5), P95Ms: a.quantileMs(0.95), P99Ms: a.quantileMs(0.99), MaxMs: float64(a.maxUs) / 1000}
	if a.count > 0 {
		s.ErrorRate = float64(a.errors) / float64(a.count)
		s.MeanMs = float64(a.sumUs) / float64(a.count) / 1000
		s.RPS = float64(a.count) / seconds
	}
	return s
}

// Routes returns the route table and the series of a process between from and
// to (unix ms). Minute rows that overlap the range count as a whole. rps is
// the count divided by the time from the first request the process reported
// in the range (or from) until to (or now), at least one second. route and
// method, when set, restrict the series to one route.
func (t *Tracing) Routes(server, proc string, from, to int64, route, method string, step int64) (RouteReport, error) {
	t.Flush()
	now := t.now().UnixMilli()
	if to <= 0 || to > now {
		to = now
	}
	rows, err := t.store.db.Query(`SELECT route, method, ts, count, errors, sum_us, max_us, first_ts, last_ts, buckets
		FROM route_stats_1m WHERE server=? AND proc=? AND ts>=? AND ts<=?`, server, proc, from/statMinute*statMinute, to)
	if err != nil {
		return RouteReport{}, err
	}
	defer rows.Close()
	type rk struct{ route, method string }
	byRoute := map[rk]*routeAgg{}
	byStep := map[int64]*routeAgg{}
	var firstAll int64
	for rows.Next() {
		var rt, m, buckets string
		var ts int64
		var a routeAgg
		if err := rows.Scan(&rt, &m, &ts, &a.count, &a.errors, &a.sumUs, &a.maxUs, &a.first, &a.last, &buckets); err != nil {
			return RouteReport{}, err
		}
		_ = json.Unmarshal([]byte(buckets), &a.buckets)
		if a.first > 0 && (firstAll == 0 || a.first < firstAll) {
			firstAll = a.first
		}
		k := rk{rt, m}
		g := byRoute[k]
		if g == nil {
			g = &routeAgg{}
			byRoute[k] = g
		}
		g.add(&a)
		if (route == "" || route == rt) && (method == "" || method == m) {
			sk := ts / step * step
			sg := byStep[sk]
			if sg == nil {
				sg = &routeAgg{}
				byStep[sk] = sg
			}
			sg.add(&a)
		}
	}
	if err := rows.Err(); err != nil {
		return RouteReport{}, err
	}
	start := from
	if firstAll > start {
		start = firstAll
	}
	seconds := math.Max(float64(to-start)/1000, 1)
	rep := RouteReport{From: from, To: to, Seconds: seconds, StepMs: step, Routes: []RouteSummary{}, Series: []SeriesPoint{}}
	for k, a := range byRoute {
		rep.Routes = append(rep.Routes, summarize(k.route, k.method, a, seconds))
	}
	sort.Slice(rep.Routes, func(i, j int) bool {
		if rep.Routes[i].Count != rep.Routes[j].Count {
			return rep.Routes[i].Count > rep.Routes[j].Count
		}
		return rep.Routes[i].Route+rep.Routes[i].Method < rep.Routes[j].Route+rep.Routes[j].Method
	})
	keys := make([]int64, 0, len(byStep))
	for k := range byStep {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		a := byStep[k]
		span := float64(step) / 1000
		rep.Series = append(rep.Series, SeriesPoint{TS: k, Count: a.count, Errors: a.errors, RPS: float64(a.count) / span,
			P50Ms: a.quantileMs(0.5), P95Ms: a.quantileMs(0.95), P99Ms: a.quantileMs(0.99)})
	}
	return rep, nil
}

// RouteWindow merges the in-memory minute rows of a process that overlap
// [from, to] (unix ms) per route, for alert rules. Rows older than 70 minutes
// are not available.
func (t *Tracing) RouteWindow(server, proc string, from, to int64) map[string]*routeAgg {
	out := map[string]*routeAgg{}
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, row := range t.rows {
		if k.server != server || k.proc != proc || k.ts+statMinute <= from || k.ts > to {
			continue
		}
		a := out[k.route]
		if a == nil {
			a = &routeAgg{}
			out[k.route] = a
		}
		a.add(&row.routeAgg)
	}
	return out
}

// TraceSummary is one row of the request list.
type TraceSummary struct {
	ID         int64  `json:"id"`
	TraceID    string `json:"trace_id"`
	Server     string `json:"server"`
	Proc       string `json:"proc"`
	Instance   int    `json:"instance"`
	TS         int64  `json:"ts"`
	DurationUs int64  `json:"duration_us"`
	Route      string `json:"route"`
	Method     string `json:"method"`
	Status     int    `json:"status"`
	Error      string `json:"error,omitempty"`
	NSpans     int    `json:"n_spans"`
}

// TraceDetail is one trace with its spans.
type TraceDetail struct {
	TraceSummary
	Spans []common.TraceSpan `json:"spans"`
}

// TraceFilter selects traces; zero fields are not applied.
type TraceFilter struct {
	Server, Proc, Route, Method string
	MinUs                       int64
	Status                      string // "error" (status >= 500), "ok" or an exact code
	Before                      int64  // id: only older traces (paging)
	Limit                       int
	From                        int64
}

func (t *Tracing) ListTraces(f TraceFilter) ([]TraceSummary, error) {
	t.Flush()
	var where []string
	var args []any
	add := func(cond string, v ...any) { where = append(where, cond); args = append(args, v...) }
	if f.Server != "" {
		add("server=?", f.Server)
	}
	if f.Proc != "" {
		add("proc=?", f.Proc)
	}
	if f.Route != "" {
		add("route=?", f.Route)
	}
	if f.Method != "" {
		add("method=?", f.Method)
	}
	if f.MinUs > 0 {
		add("duration_us>=?", f.MinUs)
	}
	if f.From > 0 {
		add("ts>=?", f.From)
	}
	if f.Before > 0 {
		add("id<?", f.Before)
	}
	switch f.Status {
	case "":
	case "error":
		add("(status>=500)")
	case "ok":
		add("status<500")
	default:
		var code int
		if _, err := fmtSscan(f.Status, &code); err == nil {
			add("status=?", code)
		}
	}
	q := `SELECT id,trace_id,server,proc,inst,ts,duration_us,route,method,status,error,nspans FROM traces`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := t.store.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TraceSummary{}
	for rows.Next() {
		var s TraceSummary
		if err := rows.Scan(&s.ID, &s.TraceID, &s.Server, &s.Proc, &s.Instance, &s.TS, &s.DurationUs, &s.Route, &s.Method, &s.Status, &s.Error, &s.NSpans); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetTrace returns one trace by row id; found is false when it does not exist.
func (t *Tracing) GetTrace(id int64) (d TraceDetail, found bool, err error) {
	t.Flush()
	var spans []byte
	var enc string
	err = t.store.db.QueryRow(`SELECT id,trace_id,server,proc,inst,ts,duration_us,route,method,status,error,nspans,enc,spans FROM traces WHERE id=?`, id).
		Scan(&d.ID, &d.TraceID, &d.Server, &d.Proc, &d.Instance, &d.TS, &d.DurationUs, &d.Route, &d.Method, &d.Status, &d.Error, &d.NSpans, &enc, &spans)
	if err == sql.ErrNoRows {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	d.Spans, err = decodeSpans(spans, enc)
	return d, err == nil, err
}

func fmtSscan(s string, v *int) (int, error) { return fmt.Sscanf(s, "%d", v) }

// ---- alert rule types route_latency and route_error_rate ----

const (
	defaultRouteWindowS = 300
	defaultRouteMinReqs = 10
)

// validateRoute checks a route_latency or route_error_rate rule. Threshold is
// milliseconds (p95) or percent of 5xx responses; WindowS is the sliding
// window (default 300 s, at most 3600 s); Count is the fewest requests the
// window must hold before the rule can fire (default 10), so one slow request
// of a quiet route does not alert.
func (r *Rule) validateRoute() error {
	if r.Threshold <= 0 {
		return errors.New("threshold must be > 0")
	}
	if r.Type == TypeRouteErrors && r.Threshold > 100 {
		return errors.New("threshold is a percentage, at most 100")
	}
	if r.WindowS < 0 || r.WindowS > maxAlertWindowS {
		return fmt.Errorf("window_s must be between 0 and %d", maxAlertWindowS)
	}
	if r.Count < 0 || len(r.Route) > 200 {
		return errors.New("count must be >= 0 and route at most 200 characters")
	}
	return nil
}

// observeRoutes builds one observation per process: it fires when any route
// of the process (or the one route the rule names) is over the threshold in
// the window, and names the worst route. A process without enough traffic in
// the window has no observation, so its alert resolves.
func (e *Engine) observeRoutes(r *Rule, sv ServerState, now time.Time) []observation {
	window := r.WindowS
	if window <= 0 {
		window = defaultRouteWindowS
	}
	minReqs := int64(r.Count)
	if minReqs <= 0 {
		minReqs = defaultRouteMinReqs
	}
	names := map[string]bool{}
	for _, p := range sv.Snapshot.Processes {
		if matches(r.Process, p.Name) {
			names[p.Name] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	var out []observation
	for _, n := range sorted {
		routes := e.reg.Trace.RouteWindow(sv.Name, n, now.Add(-time.Duration(window)*time.Second).UnixMilli(), now.UnixMilli())
		var worst string
		var worstV float64
		var worstCount int64
		seen := false
		for route, a := range routes {
			if !matches(r.Route, route) || a.count < minReqs {
				continue
			}
			v := a.quantileMs(0.95)
			if r.Type == TypeRouteErrors {
				v = float64(a.errors) / float64(a.count) * 100
			}
			if !seen || v > worstV || (v == worstV && route < worst) {
				seen, worst, worstV, worstCount = true, route, v, a.count
			}
		}
		if !seen {
			continue
		}
		what := fmt.Sprintf("p95 %s ms", fmtNum(worstV))
		if r.Type == TypeRouteErrors {
			what = fmt.Sprintf("%s%% of responses were 5xx", fmtNum(worstV))
		}
		out = append(out, observation{server: sv.Name, proc: n, hit: worstV > r.Threshold, value: worstV,
			detail: fmt.Sprintf("route %s: %s over %d requests in %s (alert above %s)", worst, what, worstCount,
				(time.Duration(window) * time.Second).String(), fmtNum(r.Threshold))})
	}
	return out
}
