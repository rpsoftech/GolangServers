package sdk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// eventually polls cond until it holds. The limit only bounds a broken test;
// a slow machine just takes longer.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func reset(t *testing.T) {
	t.Helper()
	Close()
	registry.mu.Lock()
	registry.m = map[string]collector{}
	registry.mu.Unlock()
	actions.mu.Lock()
	actions.m = map[string]*action{}
	actions.mu.Unlock()
	t.Cleanup(Close)
}

// fakeDaemon is a stand-in for the daemon's socket server.
type fakeDaemon struct {
	t    *testing.T
	path string
	ln   net.Listener

	mu    sync.Mutex
	conns []net.Conn
	lines chan map[string]any
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "sdk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeDaemon{t: t, path: filepath.Join(dir, "s.sock"), lines: make(chan map[string]any, 1000)}
	f.ln, err = net.Listen("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.ln.Close(); f.dropAll() })
	go func() {
		for {
			c, err := f.ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns = append(f.conns, c)
			f.mu.Unlock()
			go func() {
				r := bufio.NewReaderSize(c, 1<<20)
				for {
					line, err := r.ReadBytes('\n')
					if err != nil {
						return
					}
					var m map[string]any
					if json.Unmarshal(line, &m) == nil {
						f.lines <- m
					}
				}
			}()
		}
	}()
	return f
}

func (f *fakeDaemon) dropAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

func (f *fakeDaemon) send(v any) {
	f.t.Helper()
	b, _ := json.Marshal(v)
	eventually(f.t, "an app connection", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.conns) > 0 })
	f.mu.Lock()
	c := f.conns[len(f.conns)-1]
	f.mu.Unlock()
	if _, err := c.Write(append(b, '\n')); err != nil {
		f.t.Fatal(err)
	}
}

// next returns the next message of the given type, skipping others.
func (f *fakeDaemon) next(typ string) map[string]any {
	f.t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case m := <-f.lines:
			if m["type"] == typ {
				return m
			}
		case <-timeout:
			f.t.Fatalf("no %q message arrived", typ)
		}
	}
}

func fast(c *config) {
	c.interval = 20 * time.Millisecond
	c.minBackoff, c.maxBackoff, c.forbidDelay = 10*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond
}

func TestNoopOutsidePm2go(t *testing.T) {
	reset(t)
	t.Setenv(EnvSocket, "")
	before := runtime.NumGoroutine()
	Init(WithRuntimeMetrics())
	Init()
	if Enabled() || Connected() {
		t.Fatal("SDK must be off without a socket")
	}
	c := NewCounter("noop_c")
	c.Inc()
	NewGauge("noop_g").Set(3)
	NewMeter("noop_m").Mark()
	NewHistogram("noop_h").Observe(1)
	Gauge("noop_f", func() float64 { return 1 })
	RegisterAction("noop", "", func(context.Context, map[string]any) (any, error) { return nil, nil })
	NotifyError(errors.New("boom"))
	NotifyError(nil)
	NotifyPanic("x")
	Flush()
	rec := httptest.NewRecorder()
	RecoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("handler") })).
		ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 500 {
		t.Fatalf("middleware status %d", rec.Code)
	}
	Close()
	Close()
	eventually(t, "no extra goroutines", func() bool { return runtime.NumGoroutine() <= before })
}

func TestUnreachableDaemonDoesNotBlockOrLeak(t *testing.T) {
	reset(t)
	before := runtime.NumGoroutine()
	start := time.Now()
	Init(WithSocket(filepath.Join(t.TempDir(), "missing.sock")), fast)
	NewCounter("x").Inc()
	NotifyError(errors.New("e"))
	if time.Since(start) > 5*time.Second {
		t.Fatal("Init blocked")
	}
	if Connected() {
		t.Fatal("cannot be connected")
	}
	Close()
	eventually(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before })
}

func TestHelloAndMetrics(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	t.Setenv("PMGO_NAME", "api")
	t.Setenv("PMGO_ID", "7")
	t.Setenv("PMGO_INSTANCE_ID", "2")
	g := NewGauge("queue")
	g.Set(4)
	g.Add(1)
	cnt := NewCounter("requests")
	cnt.Inc()
	cnt.Add(2)
	cnt.Add(-5) // ignored
	Gauge("answer", func() float64 { return 42 })
	Gauge("bad", func() float64 { panic("callback") })
	h := NewHistogram("latency")
	for i := 1; i <= 100; i++ {
		h.Observe(float64(i))
	}
	m := NewMeter("hits")
	m.MarkN(30)
	Init(WithSocket(f.path), fast)

	hello := f.next("hello")
	if hello["language"] != "go" || hello["name"] != "api" || hello["id"] != float64(7) || hello["instance"] != float64(2) ||
		hello["pid"] != float64(os.Getpid()) || hello["v"] != float64(1) {
		t.Fatalf("hello: %v", hello)
	}
	msg := f.next("metrics")
	vals, types := msg["values"].(map[string]any), msg["types"].(map[string]any)
	want := map[string]struct {
		v float64
		t string
	}{
		"queue": {5, "gauge"}, "requests": {3, "counter"}, "answer": {42, "gauge"},
		"latency.count": {100, "histogram"}, "latency.mean": {50.5, "histogram"},
		"latency.p50": {50, "histogram"}, "latency.p95": {95, "histogram"}, "latency.p99": {99, "histogram"},
	}
	for k, w := range want {
		if vals[k] != w.v || types[k] != w.t {
			t.Errorf("%s = %v (%v), want %v (%s)", k, vals[k], types[k], w.v, w.t)
		}
	}
	if _, ok := vals["bad"]; ok {
		t.Error("panicking gauge must be skipped")
	}
	if r, ok := vals["hits"].(float64); !ok || r <= 0 || types["hits"] != "meter" {
		t.Errorf("hits = %v (%v)", vals["hits"], types["hits"])
	}
	// the connected flag is set by the client goroutine, which may still be
	// running when the daemon has already read the messages
	eventually(t, "connected", Connected)
	// metrics keep coming at the interval
	cnt.Inc()
	eventually(t, "updated counter", func() bool {
		v := f.next("metrics")["values"].(map[string]any)["requests"]
		return v == float64(4)
	})
}

func TestRuntimeMetrics(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	EnableRuntimeMetrics()
	EnableRuntimeMetrics()
	Init(WithSocket(f.path), fast)
	vals := f.next("metrics")["values"].(map[string]any)
	for _, k := range []string{"go.goroutines", "go.heap_alloc", "go.gc_pause_ms", "go.gc_count"} {
		if _, ok := vals[k]; !ok {
			t.Errorf("missing %s in %v", k, vals)
		}
	}
	if vals["go.goroutines"].(float64) < 1 {
		t.Error("goroutines")
	}
}

func TestActionsRegisterAndCall(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	RegisterAction("add", "Adds numbers", func(ctx context.Context, args map[string]any) (any, error) {
		return map[string]any{"sum": args["a"].(float64) + args["b"].(float64)}, nil
	}, Arg{Name: "a", Type: "number"}, Arg{Name: "b", Type: "number"})
	RegisterAction("fail", "", func(context.Context, map[string]any) (any, error) { return nil, errors.New("nope") })
	RegisterAction("panic", "", func(context.Context, map[string]any) (any, error) { panic("kaboom") })
	RegisterAction("unjson", "", func(context.Context, map[string]any) (any, error) { return make(chan int), nil })
	RegisterAction("", "ignored", func(context.Context, map[string]any) (any, error) { return nil, nil })
	Init(WithSocket(f.path), fast)

	reg := f.next("action_register")
	acts := reg["actions"].([]any)
	if len(acts) != 4 {
		t.Fatalf("registered %d actions: %v", len(acts), acts)
	}
	// late registration is announced again
	RegisterAction("late", "added after connect", func(context.Context, map[string]any) (any, error) { return "ok", nil })
	if reg := f.next("action_register"); len(reg["actions"].([]any)) != 5 {
		t.Fatalf("second register: %v", reg)
	}

	call := func(id, name string, args any) map[string]any {
		f.send(map[string]any{"type": "action_call", "id": id, "name": name, "args": args})
		for {
			r := f.next("action_result")
			if r["id"] == id {
				return r
			}
		}
	}
	if r := call("1", "add", map[string]any{"a": 2, "b": 3}); r["ok"] != true || r["result"].(map[string]any)["sum"] != float64(5) {
		t.Errorf("add: %v", r)
	}
	if r := call("2", "fail", nil); r["ok"] != false || r["error"] != "nope" {
		t.Errorf("fail: %v", r)
	}
	if r := call("3", "panic", nil); r["ok"] != false || !strings.Contains(r["error"].(string), "kaboom") {
		t.Errorf("panic: %v", r)
	}
	if r := call("4", "missing", nil); r["ok"] != false || !strings.Contains(r["error"].(string), "unknown action") {
		t.Errorf("missing: %v", r)
	}
	if r := call("5", "unjson", nil); r["ok"] != false || !strings.Contains(r["error"].(string), "not JSON") {
		t.Errorf("unjson: %v", r)
	}
	if r := call("6", "add", []int{1}); r["ok"] != false || !strings.Contains(r["error"].(string), "JSON object") {
		t.Errorf("bad args: %v", r)
	}
}

func TestErrorReports(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	Init(WithSocket(f.path), fast)
	f.next("hello")
	NotifyError(errors.New("db down"), WithLevel(LevelWarning), WithFingerprint("db"))
	m := f.next("error")
	if m["message"] != "db down" || m["level"] != "warning" || m["fingerprint"] != "db" || !strings.Contains(m["stack"].(string), "TestErrorReports") {
		t.Fatalf("error report: %v", m)
	}
	h := RecoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("handler broke") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	m = f.next("error")
	if rec.Code != 500 || m["message"] != "panic: handler broke" || m["level"] != "fatal" || !strings.Contains(m["stack"].(string), "RecoverMiddleware") {
		t.Fatalf("panic report: %v (status %d)", m, rec.Code)
	}
	// http.ErrAbortHandler passes through and is not reported
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Error("ErrAbortHandler must be re-panicked")
			}
		}()
		RecoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	}()
}

func TestErrorStormIsBounded(t *testing.T) {
	reset(t)
	// not connected: the queue holds 64 and drops the rest without blocking
	Init(WithSocket(filepath.Join(t.TempDir(), "none.sock")), fast)
	for i := 0; i < 10000; i++ {
		NotifyError(errors.New("storm"))
	}
	if n := len(current().errs); n > 64 {
		t.Fatalf("queue grew to %d", n)
	}
}

func TestReconnectsAndResends(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	RegisterAction("a", "", func(context.Context, map[string]any) (any, error) { return 1, nil })
	NewGauge("g").Set(1)
	Init(WithSocket(f.path), fast)
	f.next("hello")
	f.next("action_register")
	for round := 0; round < 3; round++ {
		f.dropAll() // the daemon restarted
		f.next("hello")
		f.next("action_register")
		if v := f.next("metrics")["values"].(map[string]any)["g"]; v != float64(1) {
			t.Fatalf("round %d: g = %v", round, v)
		}
	}
	eventually(t, "connected again", Connected)
}

func TestFatalNoticeLeadsToRetry(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	Init(WithSocket(f.path), fast)
	f.next("hello")
	f.send(map[string]any{"type": "notice", "code": "forbidden", "fatal": true})
	f.next("hello") // retried after the (short test) delay
}

func TestOversizedLineFromDaemonDropsConnection(t *testing.T) {
	reset(t)
	f := newFakeDaemon(t)
	Init(WithSocket(f.path), fast)
	f.next("hello")
	f.mu.Lock()
	c := f.conns[0]
	f.mu.Unlock()
	go c.Write([]byte(strings.Repeat("x", 2<<20) + "\n"))
	f.next("hello") // reconnected
}

func TestCloseWaitsForNothingAndStopsGoroutines(t *testing.T) {
	reset(t)
	before := runtime.NumGoroutine()
	f := newFakeDaemon(t)
	Init(WithSocket(f.path), fast)
	f.next("hello")
	eventually(t, "connected", Connected)
	Close()
	if Enabled() || Connected() {
		t.Fatal("closed")
	}
	f.ln.Close()
	f.dropAll()
	eventually(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before+2 }) // +2: fake daemon readers
}

// ---- metric types ----

func TestMeterRateUsesWindow(t *testing.T) {
	reset(t)
	clock := time.Unix(1_000_000, 0)
	old := now
	now = func() time.Time { return clock }
	defer func() { now = old }()
	m := NewMeter("m")
	m.MarkN(10)
	if r := m.Rate(); r != 10 { // one second old: 10 events in 1 s
		t.Fatalf("rate %v", r)
	}
	clock = clock.Add(9 * time.Second)
	m.MarkN(10)
	if r := m.Rate(); r != 2 { // 20 events over 10 s
		t.Fatalf("rate %v", r)
	}
	clock = clock.Add(70 * time.Second) // everything left the window
	if r := m.Rate(); r != 0 {
		t.Fatalf("rate after the window %v", r)
	}
	m.Mark()
	if r := m.Rate(); r < 1.0/60-1e-9 || r > 1.0/60+1e-9 {
		t.Fatalf("rate %v", r)
	}
}

func TestMetricsReuseAndCaps(t *testing.T) {
	reset(t)
	a, b := NewCounter("same"), NewCounter("same")
	if a != b {
		t.Fatal("same name must give the same counter")
	}
	g := NewGauge("same") // different kind replaces, no panic
	g.Set(1)
	if NewGauge(strings.Repeat("n", 129)) == nil || NewGauge("") == nil {
		t.Fatal("invalid names still give a usable metric")
	}
	for i := 0; i < 300; i++ {
		NewGauge("g" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('A'+i/26))).Set(1)
	}
	vals, _ := collectAll()
	if len(vals) > maxMetrics {
		t.Fatalf("%d metrics registered", len(vals))
	}
	NewGauge("nan").Set(nan())
	if v, ok := collectAll(); ok == nil || v["nan"] != 0 {
		t.Errorf("NaN must be ignored: %v", v["nan"])
	}
}

func nan() float64 { var z float64; return z / z }

func TestHistogramKeepsRecentWindow(t *testing.T) {
	reset(t)
	h := NewHistogram("h")
	for i := 0; i < 5000; i++ {
		h.Observe(1000)
	}
	for i := 0; i < histReservoir; i++ {
		h.Observe(1)
	}
	h.Observe(nan())
	vals, _ := collectAll()
	if vals["h.p99"] != 1 || vals["h.count"] != 5000+histReservoir {
		t.Fatalf("%v", vals)
	}
}
