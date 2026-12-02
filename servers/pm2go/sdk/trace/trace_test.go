package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// harness is a collector that sends to a slice instead of the SDK socket.
type harness struct {
	c     *collector
	mu    sync.Mutex
	lines [][]byte
	up    bool
}

func newHarness(t *testing.T, opts ...Option) *harness {
	t.Helper()
	h := &harness{up: true}
	c := newCollector()
	c.active = func() bool { return true }
	c.publish = func(b []byte) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.up {
			return false
		}
		h.lines = append(h.lines, append([]byte(nil), b...))
		return true
	}
	// background sending is off: tests call flush themselves
	c.configure(append([]Option{WithSampleRate(1), WithFlushInterval(time.Hour), WithStatsInterval(time.Hour),
		func(cfg *config) { cfg.tracesPerS = 1e9 }}, opts...)...)
	c.started.Store(true)
	h.c = c
	// the default collector serves OpenDB and the package-level helpers
	return h
}

func (h *harness) take() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.lines
	h.lines = nil
	return out
}

func (h *harness) traces(t *testing.T) []wireTrace {
	t.Helper()
	h.c.flushTraces()
	var out []wireTrace
	for _, l := range h.take() {
		var w wireTrace
		if err := json.Unmarshal(l, &w); err != nil || w.Type != "trace" {
			t.Fatalf("bad line %q: %v", l, err)
		}
		out = append(out, w)
	}
	return out
}

func (h *harness) stats(t *testing.T) []routeEntry {
	t.Helper()
	h.c.flushStats()
	var out []routeEntry
	for _, l := range h.take() {
		var m statsMsg
		if err := json.Unmarshal(l, &m); err != nil || m.Type != "route_stats" {
			t.Fatalf("bad line %q: %v", l, err)
		}
		out = append(out, m.Routes...)
	}
	return out
}

func serve(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestInactiveIsPassThrough(t *testing.T) {
	c := newCollector()
	c.active = func() bool { return false }
	before := runtime.NumGoroutine()
	called := false
	h := c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if _, sp := StartSpan(r.Context(), "x"); sp != nil {
			t.Error("a span was created while tracing is off")
		}
		w.Write([]byte("ok"))
	}))
	if rec := serve(h, "GET", "/a"); rec.Body.String() != "ok" || !called {
		t.Fatal("handler did not run")
	}
	if c.started.Load() || runtime.NumGoroutine() > before {
		t.Fatal("tracing off must start nothing")
	}
	var nilSpan *Span // every method of a nil span is a no-op
	nilSpan.End()
	nilSpan.SetError(errors.New("x"))
	nilSpan.SetAttr("a", "b")
}

func TestRootSpanAndNestedSpans(t *testing.T) {
	h := newHarness(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx, outer := StartSpan(r.Context(), "load", A("id", r.PathValue("id")))
		_, db := StartSpan(ctx, "db.query")
		time.Sleep(2 * time.Millisecond)
		db.End()
		_, http2 := StartSpan(ctx, "http.call")
		time.Sleep(2 * time.Millisecond)
		http2.SetError(errors.New("upstream down"))
		http2.End()
		outer.End()
		w.WriteHeader(201)
		w.Write([]byte("hello"))
	})
	serve(h.c.middleware(mux), "GET", "/users/77")
	trs := h.traces(t)
	if len(trs) != 1 {
		t.Fatalf("got %d traces", len(trs))
	}
	tr := trs[0]
	if tr.Route != "/users/{id}" || tr.Method != "GET" || tr.Status != 201 || len(tr.TraceID) != 32 || tr.DurationUs <= 0 {
		t.Fatalf("trace: %+v", tr)
	}
	byName := map[string]wireSpan{}
	for _, s := range tr.Spans {
		byName[s.Name] = s
	}
	root, load, db, call := byName["GET /users/{id}"], byName["load"], byName["db.query"], byName["http.call"]
	if root.ID != 1 || root.Parent != 0 || root.Kind != "server" || root.DurUs != tr.DurationUs {
		t.Fatalf("root: %+v", root)
	}
	if load.Parent != root.ID || db.Parent != load.ID || call.Parent != load.ID {
		t.Fatalf("nesting: %+v", tr.Spans)
	}
	if load.Attrs["id"] != "77" || call.Error != "upstream down" {
		t.Fatalf("attrs or error lost: %+v", tr.Spans)
	}
	// ordering and containment: db before call, both inside load, load inside root
	if !(db.StartUs+db.DurUs <= call.StartUs) || !(load.StartUs <= db.StartUs) || !(call.StartUs+call.DurUs <= load.StartUs+load.DurUs) || load.StartUs+load.DurUs > root.DurUs {
		t.Fatalf("span times are not nested and ordered: %+v", tr.Spans)
	}
	if db.DurUs < 1500 || call.DurUs < 1500 {
		t.Fatalf("durations too short: %+v", tr.Spans)
	}
}

func TestSamplingKeepsErrorsAndSlowRequests(t *testing.T) {
	h := newHarness(t, WithSampleRate(0), WithSlowThreshold(time.Hour))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("GET /bad", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	mux.HandleFunc("GET /missing", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { panic("kaput") })
	hd := h.c.middleware(mux)
	for i := 0; i < 200; i++ {
		serve(hd, "GET", "/ok")
	}
	serve(hd, "GET", "/missing") // 4xx is not an error
	serve(hd, "GET", "/bad")
	func() {
		defer func() {
			if recover() != "kaput" {
				t.Error("the panic must be raised again")
			}
		}()
		serve(hd, "GET", "/boom")
	}()
	trs := h.traces(t)
	if len(trs) != 2 {
		t.Fatalf("want the 502 and the panic only, got %d traces", len(trs))
	}
	sort.Slice(trs, func(i, j int) bool { return trs[i].Route < trs[j].Route })
	if trs[0].Route != "/bad" || trs[0].Status != 502 || trs[0].Error != "HTTP 502" {
		t.Fatalf("502 trace: %+v", trs[0])
	}
	if trs[1].Route != "/boom" || trs[1].Status != 500 || !strings.Contains(trs[1].Error, "kaput") {
		t.Fatalf("panic trace: %+v", trs[1])
	}
	// the statistics counted every request, sampled or not
	got := map[string]routeEntry{}
	for _, e := range h.stats(t) {
		got[e.Route] = e
	}
	if got["/ok"].Count != 200 || got["/bad"].Errors != 1 || got["/boom"].Errors != 1 || got["/missing"].Count != 1 || got["/missing"].Errors != 0 {
		t.Fatalf("stats: %+v", got)
	}

	// slow requests are kept at rate 0
	h.c.configure(WithSlowThreshold(0))
	serve(hd, "GET", "/ok")
	if trs := h.traces(t); len(trs) != 1 {
		t.Fatalf("slow request not kept: %d", len(trs))
	}
}

func TestSampleRateIsHonoured(t *testing.T) {
	h := newHarness(t, WithSampleRate(0.1), WithSlowThreshold(time.Hour))
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	const n = 20000
	kept := 0
	for i := 0; i < n; i++ {
		serve(hd, "GET", "/x")
		if i%200 == 199 {
			kept += len(h.traces(t))
		}
	}
	// binomial(20000, 0.1): mean 2000, sd 42; the bounds are about 8 sd
	if kept < 1650 || kept > 2350 {
		t.Fatalf("kept %d of %d at rate 0.1", kept, n)
	}
}

func TestSpanCapPerTrace(t *testing.T) {
	h := newHarness(t, WithMaxSpans(10))
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 50; i++ {
			_, s := StartSpan(r.Context(), fmt.Sprint("s", i))
			s.End()
		}
	}))
	serve(hd, "GET", "/x")
	tr := h.traces(t)[0]
	if len(tr.Spans) != 10 || tr.DroppedSpans != 41 {
		t.Fatalf("%d spans, %d dropped", len(tr.Spans), tr.DroppedSpans)
	}
}

func TestRouteLabelCardinalityIsBounded(t *testing.T) {
	h := newHarness(t, WithSampleRate(0))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {})
	plain := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/chi/") {
			SetRoute(r.Context(), "/chi/{slug}")
		}
	})
	mx, px := h.c.middleware(mux), h.c.middleware(plain)
	for i := 0; i < 10000; i++ {
		serve(mx, "GET", fmt.Sprintf("/users/%d", i))                                             // pattern: one label
		serve(px, "GET", fmt.Sprintf("/orders/%d/items/%d", i, i*7919))                           // digits and short hex
		serve(px, "GET", fmt.Sprintf("/uuid/%s", fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i))) // uuid
		serve(px, "GET", fmt.Sprintf("/chi/%d-slug-%d", i, i))                                    // explicit label
		serve(mx, "GET", fmt.Sprintf("/nope/%d/x", i))                                            // 404 from the mux
	}
	labels := map[string]bool{}
	for _, e := range h.stats(t) {
		labels[e.Method+" "+e.Route] = true
	}
	for _, want := range []string{"GET /users/{id}", "GET /orders/:id/items/:id", "GET /uuid/:id", "GET /chi/{slug}", "GET " + unmatchedRoute} {
		if !labels[want] {
			t.Errorf("missing label %q in %v", want, labels)
		}
	}
	if len(labels) != 5 {
		t.Fatalf("10k distinct ids produced %d labels", len(labels))
	}

	// free-form slugs cannot be normalised: the hard cap catches them
	h2 := newHarness(t, WithSampleRate(0), WithMaxRoutes(20))
	p2 := h2.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for i := 0; i < 10000; i++ {
		serve(p2, "GET", fmt.Sprintf("/blog/post-%d-title", i))
	}
	var total int64
	labels = map[string]bool{}
	for _, e := range h2.stats(t) {
		labels[e.Route] = true
		total += e.Count
	}
	if len(labels) > 21 || !labels[overflowRoute] || total != 10000 {
		t.Fatalf("%d labels, total %d: %v", len(labels), total, labels)
	}
}

func TestMethodsAreBounded(t *testing.T) {
	h := newHarness(t, WithSampleRate(0))
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for i := 0; i < 100; i++ {
		req := httptest.NewRequest("GET", "/x", nil)
		req.Method = fmt.Sprintf("WEIRD%d", i)
		hd.ServeHTTP(httptest.NewRecorder(), req)
	}
	for _, e := range h.stats(t) {
		if e.Method != "OTHER" {
			t.Fatalf("method %q", e.Method)
		}
	}
}

func TestPathNormalizer(t *testing.T) {
	for in, want := range map[string]string{
		"/users/123":         "/users/:id",
		"/users/123/posts/9": "/users/:id/posts/:id",
		"/a/550e8400-e29b-41d4-a716-446655440000": "/a/:id",
		"/a/deadbeefdeadbeef00":                   "/a/:id",
		"/static/app.js":                          "/static/app.js",
		"/cafe":                                   "/cafe", // short hex words stay
		"/":                                       "/",
		"/v1/orders":                              "/v1/orders",
	} {
		if got := normalizePath(in); got != want {
			t.Errorf("normalizePath(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"GET /a/{b}": "/a/{b}", "/a": "/a", "POST example.com/x/{y}": "/x/{y}", "": "", "GET example.com": ""} {
		if got := patternPath(in); got != want {
			t.Errorf("patternPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHistogramAccuracy(t *testing.T) {
	// durations spread over four decades; the percentile read from the buckets must stay within 3 percent
	h := newHarness(t, WithSampleRate(0))
	c := h.c
	a := c.acc("GET", "/x", c.cfg.Load())
	var ref []float64
	for i := 0; i < 20000; i++ {
		us := int64(200 + math.Pow(float64(i%2000), 1.7)) // 200 us .. ~800 ms
		a.observe(time.Now().UnixMilli(), us, false)
		ref = append(ref, float64(us))
	}
	sort.Float64s(ref)
	es := h.stats(t)
	var buckets = map[int]uint32{}
	var total int64
	for _, e := range es {
		for i, n := range e.Buckets {
			buckets[i] += n
		}
		total += e.Count
	}
	if total != 20000 {
		t.Fatalf("count %d", total)
	}
	for _, q := range []float64{0.5, 0.95, 0.99} {
		want := ref[int(math.Ceil(q*float64(len(ref))))-1]
		var cum int64
		idx := make([]int, 0)
		for i := range buckets {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		var got float64
		for _, i := range idx {
			cum += int64(buckets[i])
			if cum >= int64(math.Ceil(q*20000)) {
				got = 2 * math.Pow(histGamma, float64(i)) / (histGamma + 1)
				break
			}
		}
		if math.Abs(got-want)/want > 0.03 {
			t.Errorf("p%.0f = %.0f us, want %.0f us", q*100, got, want)
		}
	}
}

func TestStatsMinuteBucketsAndBacklog(t *testing.T) {
	h := newHarness(t)
	a := h.c.acc("GET", "/x", h.c.cfg.Load())
	base := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC).UnixMilli()
	a.observe(base, 5000, false)
	a.observe(base+1000, 7000, true)
	a.observe(base+40000, 9000, false) // next minute
	h.mu.Lock()
	h.up = false // daemon away: nothing is lost
	h.mu.Unlock()
	h.c.flushStats()
	a.observe(base+41000, 1000, false)
	h.mu.Lock()
	h.up = true
	h.mu.Unlock()
	// entries are deltas: the hub adds the ones of the same minute
	merged := map[int64]routeEntry{}
	for _, e := range h.stats(t) {
		m := merged[e.TS]
		if m.First == 0 || e.First < m.First {
			m.First = e.First
		}
		m.TS, m.Count, m.Errors, m.SumUs, m.MaxUs = e.TS, m.Count+e.Count, m.Errors+e.Errors, m.SumUs+e.SumUs, max(m.MaxUs, e.MaxUs)
		merged[e.TS] = m
	}
	m0 := base / 60000 * 60000
	a0, a1 := merged[m0], merged[m0+60000]
	if len(merged) != 2 || a0.Count != 2 || a0.Errors != 1 || a0.SumUs != 12000 || a0.MaxUs != 7000 {
		t.Fatalf("first minute: %+v", merged)
	}
	if a1.Count != 2 || a1.SumUs != 10000 || a1.First != base+40000-9 { // the request started 9 ms before it ended
		t.Fatalf("second minute: %+v", merged)
	}
	if got := h.stats(t); len(got) != 0 {
		t.Fatalf("sent twice: %+v", got)
	}
}

func TestTraceRateCap(t *testing.T) {
	h := newHarness(t)
	h.c.configure(func(cfg *config) { cfg.tracesPerS = 5 })
	now := time.Now()
	h.c.now = func() time.Time { return now }
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	for i := 0; i < 100; i++ {
		serve(hd, "GET", "/x")
	}
	kept := len(h.traces(t))
	if kept != 10 || Dropped() < 0 || h.c.droppedTraces.Load() != 90 { // burst of two seconds of tokens
		t.Fatalf("kept %d, dropped %d", kept, h.c.droppedTraces.Load())
	}
	for _, e := range h.stats(t) {
		if e.Count != 100 || e.Errors != 100 {
			t.Fatalf("statistics must not be capped: %+v", e)
		}
	}
}

func TestResponseWriterPassThrough(t *testing.T) {
	h := newHarness(t, WithSampleRate(0))
	var flushed bool
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush through the wrapper: %v", err)
		}
		flushed = true
		io.Copy(w, strings.NewReader("streamed"))
	}))
	rec := serve(hd, "GET", "/s")
	if !flushed || rec.Body.String() != "streamed" || !rec.Flushed {
		t.Fatal("wrapper lost Flush or ReadFrom")
	}
}

func TestOutboundTransport(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			w.WriteHeader(503)
			return
		}
		w.Write([]byte("body"))
	}))
	defer up.Close()
	h := newHarness(t)
	client := &http.Client{Transport: Transport(nil)}
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range []string{"/ok", "/boom"} {
			req, _ := http.NewRequestWithContext(r.Context(), "GET", up.URL+p, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		// no trace in the context: nothing recorded, still works
		resp, err := client.Get(up.URL + "/ok")
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
	}))
	serve(hd, "GET", "/x")
	tr := h.traces(t)[0]
	var calls []wireSpan
	for _, s := range tr.Spans {
		if s.Kind == "http" {
			calls = append(calls, s)
		}
	}
	if len(calls) != 2 || calls[0].Parent != 1 || calls[0].Attrs["http.status"] != "200" || calls[1].Attrs["http.status"] != "503" || calls[1].Error != "HTTP 503" {
		t.Fatalf("outbound spans: %+v", tr.Spans)
	}
	if !strings.HasPrefix(calls[0].Name, "HTTP GET 127.0.0.1:") || calls[0].StartUs+calls[0].DurUs > calls[1].StartUs {
		t.Fatalf("outbound spans: %+v", calls)
	}
}

func TestDatabaseSpans(t *testing.T) {
	h := newHarness(t, WithSQL(SQLKind))
	old := def
	def = h.c // OpenDB reads the default collector's settings
	t.Cleanup(func() { def = old })
	db, err := OpenDB("sqlite", "file:"+t.TempDir()+"/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE u (id INTEGER, name TEXT)`); err != nil { // no trace: untouched
		t.Fatal(err)
	}
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if _, err := db.ExecContext(ctx, `/* hint */ INSERT INTO u(id,name) VALUES(?,?)`, 7, "secret-password-value"); err != nil {
			t.Error(err)
		}
		var name string
		if err := db.QueryRowContext(ctx, `select name from u where id = ?`, 7).Scan(&name); err != nil || name != "secret-password-value" {
			t.Errorf("query: %v %q", err, name)
		}
		if _, err := db.QueryContext(ctx, `SELECT nope FROM missing`); err == nil {
			t.Error("want an error")
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Error(err)
			return
		}
		tx.ExecContext(ctx, `DELETE FROM u WHERE id = 7`)
		tx.Commit()
	}))
	serve(hd, "GET", "/x")
	tr := h.traces(t)[0]
	var ops []string
	failed := 0
	for _, s := range tr.Spans {
		if s.Kind != "db" {
			continue
		}
		ops = append(ops, s.Attrs["db.operation"])
		if s.Error != "" {
			failed++
		}
		raw, _ := json.Marshal(s)
		if strings.Contains(string(raw), "secret-password-value") || s.Attrs["db.statement"] != "" {
			t.Fatalf("a parameter or the statement was recorded: %s", raw)
		}
		if s.Parent != 1 {
			t.Fatalf("db span parent %d", s.Parent)
		}
	}
	if got := strings.Join(ops, ","); got != "INSERT,SELECT,SELECT,BEGIN,DELETE,COMMIT" || failed != 1 {
		t.Fatalf("ops %s, failed %d", got, failed)
	}
}

func TestRedactedSQL(t *testing.T) {
	for in, want := range map[string]string{
		`SELECT * FROM u WHERE name = 'bob''s' AND id = 42 AND x = 3.5`: `SELECT * FROM u WHERE name = ? AND id = ? AND x = ?`,
		`select t1.id from t1 where a_1 = 1`:                            `select t1.id from t1 where a_1 = ?`,
	} {
		if got := redactSQL(in); got != want {
			t.Errorf("redactSQL(%q) = %q, want %q", in, got, want)
		}
	}
	h := newHarness(t, WithSQL(SQLRedacted))
	_, ctx := context.WithCancel(context.Background())
	_ = ctx
	ts := acquire(h.c, time.Now(), 5, true)
	cctx := context.WithValue(context.Background(), ctxKey{}, ts.rootSpan)
	_, sp := startDB(cctx, `SELECT 1 WHERE pw = 'hunter2'`)
	sp.End()
	if a := ts.children[0].attrs; len(a) != 2 || a[1].Value != `SELECT ? WHERE pw = ?` {
		t.Fatalf("attrs: %+v", a)
	}
}

func TestSQLKind(t *testing.T) {
	for in, want := range map[string]string{"  select 1": "SELECT", "-- x\nupdate t": "UPDATE", "/* a */ /* b */Insert into": "INSERT", "": "OTHER", "(select 1)": "SELECT", "123": "OTHER", "WITH a AS (SELECT 1) SELECT * FROM a": "WITH"} {
		if got := sqlKind(in); got != want {
			t.Errorf("sqlKind(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLateSpanAfterFinishIsIgnored(t *testing.T) {
	h := newHarness(t)
	var late context.Context
	hd := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { late = r.Context() }))
	serve(hd, "GET", "/x")
	if _, sp := StartSpan(late, "late"); sp != nil {
		t.Fatal("a span started after the request finished")
	}
	if tr := h.traces(t)[0]; len(tr.Spans) != 1 {
		t.Fatalf("%d spans", len(tr.Spans))
	}
}

func TestBackgroundSenderStartsAndStops(t *testing.T) {
	c := newCollector()
	var mu sync.Mutex
	var got []string
	c.active = func() bool { return true }
	c.publish = func(b []byte) bool {
		var m struct{ Type string }
		json.Unmarshal(b, &m)
		mu.Lock()
		got = append(got, m.Type)
		mu.Unlock()
		return true
	}
	c.configure(WithSampleRate(1), WithFlushInterval(10*time.Millisecond), WithStatsInterval(10*time.Millisecond))
	hd := c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	before := runtime.NumGoroutine()
	serve(hd, "GET", "/x")
	deadline := time.Now().Add(60 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing was sent by the background goroutine")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.shutdown()
	deadline = time.Now().Add(60 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			t.Fatal("goroutine leaked after shutdown")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStaleHandleCannotTouchAReusedState(t *testing.T) {
	h := newHarness(t, WithSampleRate(1))
	var oldCtx context.Context
	var oldSpan *Span
	first := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldCtx = r.Context()
		_, oldSpan = StartSpan(r.Context(), "kept by a goroutine")
	}))
	serve(first, "GET", "/a")
	h.traces(t)
	// the pooled state now serves other requests; the old handles must stay inert
	second := h.c.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 3; i++ {
			if _, sp := StartSpan(oldCtx, "late child"); sp != nil {
				t.Error("a span of a finished request attached itself to a new one")
			}
		}
		oldSpan.SetError(errors.New("late error"))
		oldSpan.End()
		SpanFromContext(oldCtx).SetAttr("late", "x")
		SetRoute(oldCtx, "/hijacked")
	}))
	for i := 0; i < 50; i++ {
		serve(second, "GET", "/b")
	}
	for _, tr := range h.traces(t) {
		if tr.Route != "/b" || len(tr.Spans) != 1 || tr.Spans[0].Error != "" || len(tr.Spans[0].Attrs) > 1 {
			t.Fatalf("a new trace was touched by an old handle: %+v", tr)
		}
	}
}
