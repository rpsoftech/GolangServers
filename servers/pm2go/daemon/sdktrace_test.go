//go:build !windows

package daemon

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/hub"
)

var (
	traceAppOnce sync.Once
	traceAppPath string
	traceAppErr  error
)

// traceApp compiles the instrumented example server once.
func traceApp(t *testing.T) string {
	t.Helper()
	traceAppOnce.Do(func() {
		dir, err := os.MkdirTemp("", "pmgo-traceapp")
		if err != nil {
			traceAppErr = err
			return
		}
		traceAppPath = filepath.Join(dir, "traceapp")
		if out, err := exec.Command("go", "build", "-o", traceAppPath, "../sdk/trace/example").CombinedOutput(); err != nil {
			traceAppErr = fmt.Errorf("build example: %v\n%s", err, out)
		}
	})
	if traceAppErr != nil {
		t.Fatal(traceAppErr)
	}
	return traceAppPath
}

type result struct {
	route    string
	status   int
	duration time.Duration
}

// startTraceServer starts the example app as "svc" and returns its address once
// it answers. The app binds the port itself, so the port cannot be held for it:
// when the app reports that somebody else took it, start again on the next one
// from pick. Any other failure ends the test.
func startTraceServer(t *testing.T, m *Manager, client *http.Client, pick func() string) string {
	t.Helper()
	for range 5 {
		addr, errLog := pick(), filepath.Join(t.TempDir(), "err.log")
		if _, err := m.Start(common.StartParams{Config: common.AppConfig{Name: "svc", Script: traceApp(t), Cwd: t.TempDir(), Instances: 1, KillTimeoutMs: 4000, ErrorFile: errLog,
			Env: map[string]string{"EXAMPLE_ADDR": addr, "EXAMPLE_FAST_MS": "100", "EXAMPLE_SLOW_MS": "400", "EXAMPLE_SLOW_THRESHOLD_MS": "300",
				"EXAMPLE_STATS_MS": "100", "EXAMPLE_SAMPLE": "1"}}}); err != nil {
			t.Fatal(err)
		}
		taken := false
		sdkEventually(t, "the example server", func() bool {
			if b, _ := os.ReadFile(errLog); strings.Contains(string(b), syscall.EADDRINUSE.Error()) {
				taken = true
				return true
			}
			r, err := client.Get("http://" + addr + "/upstream/0")
			if err != nil {
				return false
			}
			defer r.Body.Close()
			b, _ := io.ReadAll(r.Body)
			return r.StatusCode == 200 && string(b) == `{"id":"0"}`
		})
		if !taken {
			return addr
		}
		t.Logf("%s was taken, trying another port", addr)
		if _, err := m.Delete("svc"); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("no free port for the example server in 5 attempts")
	return ""
}

func TestTraceServerMovesOffATakenPort(t *testing.T) {
	m := sdkManager(t)
	other := httptest.NewServer(http.NotFoundHandler()) // somebody else got the first port
	defer other.Close()
	taken := other.Listener.Addr().String()
	picks := 0
	addr := startTraceServer(t, m, &http.Client{Timeout: 30 * time.Second}, func() string {
		if picks++; picks == 1 {
			return taken
		}
		return freeAddr(t)
	})
	if picks < 2 || addr == taken {
		t.Fatalf("server on %s after %d picks, want another port than %s", addr, picks, taken)
	}
}

// TestTracingEndToEnd runs the real example app under a real daemon, sends
// requests with a test client that keeps its own record, and compares the
// statistics the hub computes from what arrived: count, error rate, rps and
// p95 per route, route label cardinality, and the nesting and order of the
// spans of one trace.
func TestTracingEndToEnd(t *testing.T) {
	m := sdkManager(t)
	st, err := hub.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tracing := hub.NewTracing(st)
	m.SetTraceHooks(func(tr common.TraceReport) { tracing.OnTrace("box", tr) }, func(s common.RouteStatsReport) { tracing.OnRouteStats("box", s) })

	client := &http.Client{Timeout: 30 * time.Second}
	addr := startTraceServer(t, m, client, func() string { return freeAddr(t) })
	sdkEventually(t, "the app to connect to the daemon", func() bool {
		i, ok := infoOf(m, "svc", 0)
		return ok && len(i.Custom) > 0
	})
	// the readiness request above counted too; remember it and read it back later
	const (
		nFast, nSlow, nFail, nUsers = 60, 12, 30, 24
	)
	var jobs []string
	for i := 0; i < nFast; i++ {
		jobs = append(jobs, "/fast")
	}
	for i := 0; i < nSlow; i++ {
		jobs = append(jobs, "/slow")
	}
	for i := 0; i < nFail; i++ {
		jobs = append(jobs, "/fail")
	}
	for i := 0; i < nUsers; i++ {
		jobs = append(jobs, "/users/"+strconv.Itoa(1+i%50))
	}
	// interleave the routes so every route sees traffic for the whole run
	sort.SliceStable(jobs, func(i, j int) bool { return (i*7919)%len(jobs) < (j*7919)%len(jobs) })

	var mu sync.Mutex
	var results []result
	var wg sync.WaitGroup
	queue := make(chan string)
	begin := time.Now()
	for w := 0; w < 12; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range queue {
				t0 := time.Now()
				resp, err := client.Get("http://" + addr + p)
				if err != nil {
					t.Error(err)
					continue
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				d := time.Since(t0)
				label := p
				if len(p) > 7 && p[:7] == "/users/" {
					label = "/users/{id}"
				}
				mu.Lock()
				results = append(results, result{label, resp.StatusCode, d})
				mu.Unlock()
			}
		}()
	}
	for _, p := range jobs {
		queue <- p
	}
	close(queue)
	wg.Wait()
	end := time.Now()

	type ref struct {
		count, errors int
		durs          []float64
	}
	refs := map[string]*ref{}
	for _, r := range results {
		x := refs[r.route]
		if x == nil {
			x = &ref{}
			refs[r.route] = x
		}
		x.count++
		if r.status >= 500 {
			x.errors++
		}
		x.durs = append(x.durs, float64(r.duration.Microseconds())/1000)
	}
	// the example calls /upstream/{id} once per user request, plus the readiness probe
	wantCount := map[string]int{"/fast": nFast, "/slow": nSlow, "/fail": nFail, "/users/{id}": nUsers, "/upstream/{id}": nUsers + 1}

	var rep hub.RouteReport
	sdkEventually(t, "all route statistics to reach the hub", func() bool {
		var err error
		rep, err = tracing.Routes("box", "svc", begin.Add(-time.Second).UnixMilli(), end.UnixMilli(), "", "", 60000)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, r := range rep.Routes {
			got[r.Route] = r.Count
		}
		for route, n := range wantCount {
			if got[route] != int64(n) {
				return false
			}
		}
		return true
	})
	if len(rep.Routes) != len(wantCount) {
		t.Fatalf("route labels: %+v", rep.Routes)
	}
	// Every request is sampled, so each one is also stored as a trace with the
	// duration the server measured. Wait for them all: they reach the hub on a
	// different path than the statistics, and a loaded runner delays them.
	traceDurs := map[string][]float64{}
	sdkEventually(t, "all traces to reach the hub", func() bool {
		for route, x := range refs {
			list, err := tracing.ListTraces(hub.TraceFilter{Server: "box", Proc: "svc", Route: route, Limit: 500})
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != x.count {
				return false
			}
			traceDurs[route] = nil
			for _, tr := range list {
				traceDurs[route] = append(traceDurs[route], float64(tr.DurationUs)/1000)
			}
		}
		return true
	})
	// The statistics and the client are checked against numbers that do not
	// depend on how busy the machine is: counts and errors exactly, the p95
	// against the durations the server itself stored, and the client's own
	// durations only as an upper bound (a client sees the server time plus its
	// own scheduling delay, never less). rps is checked against the window the
	// hub reports, which has to cover the whole client run.
	window := end.Sub(begin).Seconds()
	if rep.Seconds < window-0.01 {
		t.Errorf("hub window %.2f s is shorter than the client run %.2f s", rep.Seconds, window)
	}
	for _, r := range rep.Routes {
		x := refs[r.Route]
		if x == nil {
			continue // /upstream/{id}: counted above, no client reference
		}
		if r.Errors != int64(x.errors) {
			t.Errorf("%s: %d errors, client saw %d", r.Route, r.Errors, x.errors)
		}
		sort.Float64s(x.durs)
		clientP95 := x.durs[int(math.Ceil(0.95*float64(len(x.durs))))-1]
		server := traceDurs[r.Route]
		sort.Float64s(server)
		serverP95 := server[int(math.Ceil(0.95*float64(len(server))))-1]
		if math.Abs(r.P95Ms-serverP95)/serverP95 > 0.10 {
			t.Errorf("%s: p95 %.1f ms, stored traces say %.1f ms", r.Route, r.P95Ms, serverP95)
		}
		if r.P95Ms > clientP95*1.10 {
			t.Errorf("%s: p95 %.1f ms is longer than the client measured %.1f ms", r.Route, r.P95Ms, clientP95)
		}
		if want := float64(x.count) / rep.Seconds; math.Abs(r.RPS-want)/want > 0.01 {
			t.Errorf("%s: rps %.2f, want %.2f (%d requests in %.2f s)", r.Route, r.RPS, want, x.count, rep.Seconds)
		}
		wantErr := float64(x.errors) / float64(x.count)
		if math.Abs(r.ErrorRate-wantErr) > 0.001 {
			t.Errorf("%s: error rate %.3f, client measured %.3f", r.Route, r.ErrorRate, wantErr)
		}
	}
	if refs["/fail"].errors != nFail || refs["/fast"].errors != 0 {
		t.Fatalf("test setup: %+v", refs)
	}

	// the waterfall of one user request: nested, ordered
	var user hub.TraceDetail
	sdkEventually(t, "a stored trace of /users/{id}", func() bool {
		list, err := tracing.ListTraces(hub.TraceFilter{Server: "box", Proc: "svc", Route: "/users/{id}"})
		if err != nil || len(list) == 0 {
			return false
		}
		d, ok, err := tracing.GetTrace(list[0].ID)
		if err != nil || !ok {
			return false
		}
		user = d
		return true
	})
	spans := map[string]common.TraceSpan{}
	var dbOps []string
	for _, s := range user.Spans {
		if s.Kind == "db" {
			dbOps = append(dbOps, s.Attrs["db.operation"])
			spans["db "+s.Attrs["db.operation"]] = s
		} else {
			spans[s.Kind+" "+s.Name] = s
		}
	}
	root, sel, enrich, call, upd := spans["server GET /users/{id}"], spans["db SELECT"], spans["internal enrich"], spans["http HTTP GET "+addr], spans["db UPDATE"]
	if root.ID != 1 || root.Parent != 0 || sel.Parent != root.ID || enrich.Parent != root.ID || call.Parent != enrich.ID || upd.Parent != enrich.ID {
		t.Fatalf("nesting wrong: %+v", user.Spans)
	}
	if !(sel.StartUs+sel.DurUs <= enrich.StartUs && enrich.StartUs <= call.StartUs && call.StartUs+call.DurUs <= upd.StartUs &&
		upd.StartUs+upd.DurUs <= enrich.StartUs+enrich.DurUs && enrich.StartUs+enrich.DurUs <= root.DurUs) {
		t.Fatalf("spans not ordered or not contained: %+v", user.Spans)
	}
	if call.Attrs["http.status"] != "200" || call.DurUs < 20_000 { // the upstream sleeps 25 ms
		t.Fatalf("outbound span: %+v", call)
	}

	// failing and slow requests are kept with their error
	var failed []hub.TraceSummary
	sdkEventually(t, "failed traces", func() bool {
		failed, _ = tracing.ListTraces(hub.TraceFilter{Server: "box", Route: "/fail", Status: "error"})
		return len(failed) == nFail
	})
	d, _, _ := tracing.GetTrace(failed[0].ID)
	if d.Status != 500 || d.Error != "upstream refused the request" {
		t.Fatalf("failed trace: %+v", d.TraceSummary)
	}
	sdkEventually(t, "slow traces", func() bool {
		slow, _ := tracing.ListTraces(hub.TraceFilter{Server: "box", Route: "/slow", MinUs: 300_000})
		return len(slow) == nSlow
	})

	// the app survives a daemon restart in production; here: stopping the app ends reports without errors
	m.StopAll()
}
