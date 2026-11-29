package hub

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// bucketOfUs mirrors sdk/trace/stats.go: the wire format of the histogram.
func bucketOfUs(us int64) int {
	if us <= 1 {
		return 0
	}
	return int(math.Ceil(math.Log(float64(us)) / math.Log(histGamma)))
}

// statsFor builds a route statistics entry from durations in microseconds.
func statsFor(route, method string, minute int64, durs []int64, errs int64) common.RouteStat {
	e := common.RouteStat{Route: route, Method: method, TS: minute, Count: int64(len(durs)), Errors: errs, Buckets: map[int]uint32{}}
	for _, d := range durs {
		e.SumUs += d
		e.MaxUs = max(e.MaxUs, d)
		e.Buckets[bucketOfUs(d)]++
	}
	e.First, e.Last = minute+1000, minute+59000
	return e
}

func report(name string, routes ...common.RouteStat) common.RouteStatsReport {
	return common.RouteStatsReport{Name: name, WindowMs: 60000, Routes: routes}
}

func percentile(durs []int64, q float64) float64 {
	s := append([]int64(nil), durs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return float64(s[int(math.Ceil(q*float64(len(s))))-1])
}

func TestMigrationSevenAddsTracingTables(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+dir+"/hub.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, migrations[:5]); err != nil { // versions 1, 2, 3, 4, 6 as a release left them
		t.Fatal(err)
	}
	db.Close()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, q := range []string{`SELECT COUNT(*) FROM route_stats_1m`, `SELECT COUNT(*) FROM traces`} {
		var n int
		if err := st.db.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var v int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=7`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("version 7 not recorded: %v %d", err, v)
	}
}

func TestRouteStatisticsMergeAndQuery(t *testing.T) {
	e := setup(t)
	tr := e.reg.Trace
	// A minute that is fully in the past: with the current minute the query end
	// is clipped to "now", and in the first second of a minute the expected
	// rps below has a zero or negative denominator (flaky on a loaded runner).
	minute := time.Now().Truncate(time.Minute).Add(-2 * time.Minute).UnixMilli()
	var fast, slow []int64
	for i := 0; i < 1000; i++ {
		fast = append(fast, int64(2000+i*10))    // 2 ms .. 12 ms
		slow = append(slow, int64(100000+i*500)) // 100 ms .. 600 ms
	}
	// two instances report the same minute, and a restart happens in between
	tr.OnRouteStats("s1", report("api", statsFor("/fast", "GET", minute, fast[:600], 0), statsFor("/slow", "GET", minute, slow[:500], 25)))
	tr.Flush()
	tr.mu.Lock()
	tr.rows = map[statKey]*statRow{} // a hub restart: memory is gone, the database keeps the first part
	tr.mu.Unlock()
	tr.OnRouteStats("s1", report("api", statsFor("/fast", "GET", minute, fast[600:], 0), statsFor("/slow", "GET", minute, slow[500:], 25)))
	tr.OnRouteStats("s1", report("other", statsFor("/x", "GET", minute, fast[:10], 0)))

	to := minute + 60000
	rep, err := tr.Routes("s1", "api", minute-1000, to, "", "", 60000)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]RouteSummary{}
	first := rep
	for _, r := range rep.Routes {
		by[r.Route] = r
	}
	if len(by) != 2 || by["/fast"].Count != 1000 || by["/slow"].Count != 1000 || by["/slow"].Errors != 50 {
		t.Fatalf("routes: %+v", rep.Routes)
	}
	if math.Abs(by["/slow"].ErrorRate-0.05) > 1e-9 || by["/fast"].ErrorRate != 0 {
		t.Fatalf("error rate: %+v", by)
	}
	for route, durs := range map[string][]int64{"/fast": fast, "/slow": slow} {
		for q, got := range map[float64]float64{0.5: by[route].P50Ms, 0.95: by[route].P95Ms, 0.99: by[route].P99Ms} {
			want := percentile(durs, q) / 1000
			if math.Abs(got-want)/want > 0.03 {
				t.Errorf("%s p%.0f = %.2f ms, want %.2f ms", route, q*100, got, want)
			}
		}
	}
	if m := by["/slow"].MaxMs; m != 599.5 {
		t.Errorf("max %v", m)
	}
	if len(rep.Series) != 1 || rep.Series[0].Count != 2000 || rep.Series[0].P95Ms < by["/fast"].P95Ms {
		t.Fatalf("series: %+v", rep.Series)
	}
	// the route filter narrows the series, not the table
	rep, _ = tr.Routes("s1", "api", minute-1000, to, "/fast", "GET", 60000)
	if len(rep.Routes) != 2 || rep.Series[0].Count != 1000 {
		t.Fatalf("filtered: %+v", rep)
	}
	// rps divides by the time since the first request the process reported
	if want := 1000 / (float64(first.To-(minute+1000)) / 1000); math.Abs(by["/fast"].RPS-want) > 1e-6 || first.To > time.Now().UnixMilli() {
		t.Errorf("rps %v want %v", by["/fast"].RPS, want)
	}
}

func TestRouteStatisticsRejectsNonsense(t *testing.T) {
	e := setup(t)
	now := time.Now().UnixMilli()
	e.reg.Trace.OnRouteStats("s1", report("", statsFor("/a", "GET", now, []int64{1}, 0)))                   // no process
	e.reg.Trace.OnRouteStats("s1", report("api", statsFor("/a", "GET", now+3600_000, []int64{1}, 0)))       // far future
	e.reg.Trace.OnRouteStats("s1", report("api", statsFor("/a", "GET", now-40*24*3600_000, []int64{1}, 0))) // too old
	e.reg.Trace.OnRouteStats("s1", report("api", common.RouteStat{Route: "/a", Count: 0, TS: now}))
	e.reg.Trace.Flush()
	var n int
	e.store.db.QueryRow(`SELECT COUNT(*) FROM route_stats_1m`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows stored", n)
	}
}

func mkTrace(proc string, ts, durUs int64, route string, status int, nspans int) common.TraceReport {
	t := common.TraceReport{TraceID: fmt.Sprintf("%032x", ts), TS: ts, DurationUs: durUs, Method: "GET", Route: route, Status: status, Name: proc, ID: 1}
	for i := 1; i <= nspans; i++ {
		parent := 1
		if i == 1 {
			parent = 0
		}
		t.Spans = append(t.Spans, common.TraceSpan{ID: i, Parent: parent, Name: strings.Repeat("span-", 3) + fmt.Sprint(i), Kind: "db",
			StartUs: int64(i * 10), DurUs: 5, Attrs: map[string]string{"db.operation": "SELECT", "k": strings.Repeat("v", 100)}})
	}
	return t
}

func TestTraceStorageFiltersAndCompression(t *testing.T) {
	e := setup(t)
	tr := e.reg.Trace
	now := time.Now().UnixMilli()
	tr.OnTrace("s1", mkTrace("api", now-5000, 20_000, "/a", 200, 3))
	tr.OnTrace("s1", mkTrace("api", now-4000, 2_000_000, "/slow", 200, 100)) // big: compressed
	tr.OnTrace("s1", mkTrace("api", now-3000, 30_000, "/a", 500, 2))
	tr.OnTrace("s2", mkTrace("web", now-2000, 10_000, "/a", 404, 1))
	tr.OnTrace("s1", common.TraceReport{Name: "api"}) // no spans: ignored
	list, err := tr.ListTraces(TraceFilter{})
	if err != nil || len(list) != 4 || list[0].TS != now-2000 {
		t.Fatalf("%v %+v", err, list)
	}
	for name, f := range map[string]TraceFilter{
		"server": {Server: "s1"}, "proc": {Proc: "web"}, "route": {Route: "/a"}, "min": {MinUs: 1_000_000}, "error": {Status: "error"}, "code": {Status: "404"}, "ok": {Status: "ok"}, "limit": {Limit: 1},
	} {
		got, err := tr.ListTraces(f)
		want := map[string]int{"server": 3, "proc": 1, "route": 3, "min": 1, "error": 1, "code": 1, "ok": 3, "limit": 1}[name]
		if err != nil || len(got) != want {
			t.Errorf("%s: %d traces, want %d (%v)", name, len(got), want, err)
		}
	}
	page, _ := tr.ListTraces(TraceFilter{Before: list[1].ID})
	if len(page) != 2 || page[0].ID != list[2].ID {
		t.Fatalf("paging: %+v", page)
	}
	big, ok, err := tr.GetTrace(list[2].ID) // the slow one with 100 spans
	if err != nil || !ok || len(big.Spans) != 100 || big.Spans[99].Attrs["db.operation"] != "SELECT" {
		t.Fatalf("%v %v %d", err, ok, len(big.Spans))
	}
	var enc string
	var size int
	e.store.db.QueryRow(`SELECT enc, length(spans) FROM traces WHERE id=?`, big.ID).Scan(&enc, &size)
	raw, _ := json.Marshal(big.Spans)
	if enc != "gzip" || size >= len(raw)/2 {
		t.Fatalf("large span lists must be compressed: %s %d of %d", enc, size, len(raw))
	}
	small, _, _ := tr.GetTrace(list[0].ID)
	e.store.db.QueryRow(`SELECT enc FROM traces WHERE id=?`, small.ID).Scan(&enc)
	if enc != "json" || len(small.Spans) != 1 {
		t.Fatalf("small trace: %s %+v", enc, small)
	}
	if _, ok, err := tr.GetTrace(99999); ok || err != nil {
		t.Fatalf("missing trace: %v %v", ok, err)
	}
}

func TestTraceRetentionAndRowCap(t *testing.T) {
	e := setup(t)
	tr := e.reg.Trace
	tr.MaxTraces = 50
	now := time.Now().UnixMilli()
	for i := 0; i < 80; i++ {
		tr.OnTrace("s1", mkTrace("api", now-int64(i), 1000, "/a", 200, 1))
	}
	tr.Flush()
	var n int
	e.store.db.QueryRow(`SELECT COUNT(*) FROM traces`).Scan(&n)
	if n != 50 {
		t.Fatalf("%d rows kept, want 50", n)
	}
	tr.MaxTraces = 1000
	e.clock = time.Now()
	tr.now = func() time.Time { return e.clock.Add(25 * time.Hour) }
	tr.Prune()
	e.store.db.QueryRow(`SELECT COUNT(*) FROM traces`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d traces survived the retention period", n)
	}
	// statistics follow retention_days
	minute := time.Now().Truncate(time.Minute).UnixMilli()
	tr.now = time.Now
	tr.OnRouteStats("s1", report("api", statsFor("/a", "GET", minute-2*24*3600_000, []int64{1000}, 0), statsFor("/a", "GET", minute, []int64{1000}, 0)))
	tr.Flush()
	if err := e.store.Prune(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	e.store.db.QueryRow(`SELECT COUNT(*) FROM route_stats_1m`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d statistics rows after pruning, want 1", n)
	}
}

func TestTraceQueueIsBounded(t *testing.T) {
	e := setup(t)
	for i := 0; i < maxPendingTraces+10; i++ {
		e.reg.Trace.OnTrace("s1", mkTrace("api", int64(i+1), 1000, "/a", 200, 1))
	}
	if e.reg.Trace.Dropped() != 10 {
		t.Fatalf("dropped %d", e.reg.Trace.Dropped())
	}
}

// ---- alert rules ----

func (e *env) routeStats(server, proc, route string, durs []int64, errs int64) {
	minute := e.clock.Truncate(time.Minute).UnixMilli()
	e.reg.Trace.now = func() time.Time { return e.clock }
	e.reg.Trace.OnRouteStats(server, report(proc, statsFor(route, "GET", minute, durs, errs)))
}

func repeat(us int64, n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = us
	}
	return out
}

func TestRouteLatencyAlertFiresAndResolves(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "slow route", Enabled: true, Level: "warning", Type: TypeRouteLatency, Threshold: 500, WindowS: 120, DurationS: 60, Count: 20, NotifyResolved: true}); err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 5, proc("api", 1, "online"))
	e.clock = time.Date(2026, 3, 1, 12, 0, 10, 0, time.UTC)
	// too few requests: nothing is evaluated
	e.routeStats("s1", "api", "/slow", repeat(900_000, 5), 0)
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("alert with too little traffic: %+v", a)
	}
	e.routeStats("s1", "api", "/slow", repeat(900_000, 50), 0)
	e.routeStats("s1", "api", "/fast", repeat(5_000, 500), 0)
	e.eng.Evaluate()
	a := e.eng.Active()
	if len(a) != 1 || a[0].State != "pending" || a[0].Process != "api" || !strings.Contains(a[0].Detail, "/slow") || !strings.Contains(a[0].Detail, "p95") {
		t.Fatalf("want one pending alert naming /slow: %+v", a)
	}
	if a[0].Value < 800 || a[0].Value > 1000 {
		t.Fatalf("value %v ms", a[0].Value)
	}
	e.advance(30 * time.Second)
	if e.tg.count() != 0 {
		t.Fatal("notified before the duration elapsed")
	}
	e.routeStats("s1", "api", "/slow", repeat(900_000, 50), 0)
	e.advance(40 * time.Second)
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" {
		t.Fatalf("want firing: %+v", a)
	}
	msgs := e.tg.wait(t, 1)
	if !strings.Contains(fmt.Sprint(msgs[0]["text"]), "slow route") {
		t.Fatalf("message: %v", msgs[0])
	}
	// the slow minutes leave the window and fast traffic arrives: the alert resolves
	e.clock = e.clock.Add(5 * time.Minute)
	e.routeStats("s1", "api", "/slow", repeat(20_000, 100), 0)
	e.eng.Evaluate()
	e.advance(recoverAfter + time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("alert did not resolve: %+v", a)
	}
	e.tg.wait(t, 2)
	e.idle(t)
}

func TestRouteLatencyAlertRouteFilterAndNoTraffic(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "checkout slow", Enabled: true, Level: "critical", Type: TypeRouteLatency, Route: "/checkout", Threshold: 100, WindowS: 300, Count: 5}); err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 5, proc("api", 1, "online"))
	e.clock = time.Date(2026, 3, 1, 12, 0, 10, 0, time.UTC)
	e.routeStats("s1", "api", "/other", repeat(900_000, 50), 0) // slow, but not the watched route
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("rule matched another route: %+v", a)
	}
	e.routeStats("s1", "api", "/checkout", repeat(300_000, 10), 0)
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" { // no duration: fires at once
		t.Fatalf("%+v", a)
	}
	// no traffic in the window at all: the alert resolves instead of sticking
	e.clock = e.clock.Add(time.Hour)
	e.eng.Evaluate()
	e.advance(recoverAfter + time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("alert stuck without traffic: %+v", a)
	}
	e.idle(t)
}

func TestRouteErrorRateAlert(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "errors", Enabled: true, Level: "critical", Type: TypeRouteErrors, Threshold: 5, WindowS: 300, DurationS: 30, NotifyResolved: true}); err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 5, proc("api", 1, "online"), proc("web", 1, "online"))
	e.clock = time.Date(2026, 3, 1, 12, 0, 10, 0, time.UTC)
	e.routeStats("s1", "api", "/ok", repeat(1000, 1000), 20)   // 2 %: below the threshold
	e.routeStats("s1", "api", "/pay", repeat(1000, 100), 12)   // 12 %
	e.routeStats("s1", "web", "/home", repeat(1000, 1000), 10) // 1 %
	e.eng.Evaluate()
	a := e.eng.Active()
	if len(a) != 1 || a[0].Process != "api" || !strings.Contains(a[0].Detail, "/pay") || a[0].Value < 11.9 || a[0].Value > 12.1 {
		t.Fatalf("only api /pay should alert: %+v", a)
	}
	e.advance(31 * time.Second)
	e.tg.wait(t, 1)
	if a := e.eng.Active(); a[0].State != "firing" {
		t.Fatalf("%+v", a)
	}
	// errors stop: a clean window, the alert resolves and says so
	e.clock = e.clock.Add(10 * time.Minute)
	e.routeStats("s1", "api", "/pay", repeat(1000, 100), 0)
	e.eng.Evaluate()
	e.advance(recoverAfter + time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("%+v", a)
	}
	e.tg.wait(t, 2)
	e.idle(t)
}

func TestRouteRuleValidation(t *testing.T) {
	ok := Rule{Name: "r", Level: "info", Type: TypeRouteLatency, Threshold: 100}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Rule){
		"no threshold":   func(r *Rule) { r.Threshold = 0 },
		"percent > 100":  func(r *Rule) { r.Type = TypeRouteErrors; r.Threshold = 150 },
		"window too big": func(r *Rule) { r.WindowS = 7200 },
		"negative count": func(r *Rule) { r.Count = -1 },
	} {
		r := ok
		mod(&r)
		if r.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// ---- API ----

func TestTracingAPIAndAgentIngest(t *testing.T) {
	srv, api, _ := newAPI(t)
	u := mkUser(t, api, "v", roleViewer)
	z := authz{cookie: mkSession(t, api, u)}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/agent/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Authorization": {"Bearer key"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	send := func(typ string, v any) {
		b, _ := json.Marshal(v)
		if err := conn.WriteJSON(common.Envelope{Type: typ, Data: b}); err != nil {
			t.Fatal(err)
		}
	}
	send(common.MsgHello, common.Hello{Machine: "box1"})
	now := time.Now()
	minute := now.Truncate(time.Minute).UnixMilli()
	send(common.MsgRouteStats, report("api", statsFor("/users/{id}", "GET", minute, repeat(10_000, 40), 4)))
	send(common.MsgTrace, mkTrace("api", now.UnixMilli(), 30_000, "/users/{id}", 500, 4))

	get := func(path string, out any) int {
		r := do(t, srv, "GET", path, "", z)
		if out != nil && r.StatusCode == 200 {
			if err := json.NewDecoder(r.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
		return r.StatusCode
	}
	var rep RouteReport
	deadline := time.Now().Add(60 * time.Second)
	for {
		rep = RouteReport{}
		if get("/api/servers/box1/routes?proc=api&range=1h", &rep) != 200 {
			t.Fatal("routes failed")
		}
		var list []TraceSummary
		get("/api/traces?server=box1&status=error", &list)
		if len(rep.Routes) == 1 && len(list) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("data did not arrive: %+v %+v", rep, list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := rep.Routes[0]; r.Route != "/users/{id}" || r.Count != 40 || r.Errors != 4 || math.Abs(r.P95Ms-10) > 0.3 || r.ErrorRate != 0.1 {
		t.Fatalf("route: %+v", r)
	}
	var list []TraceSummary
	get("/api/traces?server=box1&proc=api&route=/users/%7Bid%7D&min_ms=10", &list)
	if len(list) != 1 || list[0].NSpans != 4 {
		t.Fatalf("%+v", list)
	}
	var d TraceDetail
	if code := get(fmt.Sprintf("/api/traces/%d", list[0].ID), &d); code != 200 || len(d.Spans) != 4 || d.Server != "box1" || d.Status != 500 {
		t.Fatalf("detail %d: %+v", code, d)
	}
	if code := get("/api/traces/999999", nil); code != 404 {
		t.Fatalf("missing trace: %d", code)
	}
	if code := get("/api/traces/abc", nil); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
	if code := get("/api/servers/box1/routes", nil); code != 400 {
		t.Fatalf("missing proc: %d", code)
	}
	if code := get("/api/servers/box1/routes?proc=api&from=100&to=50", nil); code != 400 {
		t.Fatalf("bad range: %d", code)
	}
	// explicit from and to
	rep = RouteReport{}
	get(fmt.Sprintf("/api/servers/box1/routes?proc=api&from=%d&to=%d", minute-1000, minute+30000), &rep)
	if len(rep.Routes) != 1 {
		t.Fatalf("%+v", rep)
	}
}
