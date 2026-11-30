package hub

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func scrape(t *testing.T, url, token string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestMetricsAuth(t *testing.T) {
	srv, api, _ := newAPI(t)
	readyAdmin(t, api)
	if res, _ := scrape(t, srv.URL+"/metrics", ""); res.StatusCode != 401 {
		t.Fatalf("no token = %d", res.StatusCode)
	}
	if res, _ := scrape(t, srv.URL+"/metrics", "pm2go_wrong"); res.StatusCode != 401 {
		t.Fatalf("bad token = %d", res.StatusCode)
	}
	// a session cookie is not a metrics credential
	u, _, _ := api.store.userWithHash("admin")
	cookie := mkSession(t, api, u)
	req, _ := http.NewRequest("GET", srv.URL+"/metrics", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("session = %d, want 403", res.StatusCode)
	}
	tok := mkToken(t, api, "admin", roleViewer)
	res, body := scrape(t, srv.URL+"/metrics", tok)
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("token scrape = %d %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if _, err := common.ParseProm(body); err != nil {
		t.Fatalf("not valid exposition format: %v", err)
	}
	// the secret never appears
	if strings.Contains(body, tok) {
		t.Fatal("token leaked into the document")
	}
}

func TestMetricsContentAndEscaping(t *testing.T) {
	e := setup(t)
	nasty := "a\"b\\c\nd"
	e.setSnapshot("srv-1", 12, proc(nasty, 5, "online"), proc("web", 7, "online"), proc("web", 3, "errored"))
	e.setSnapshot("srv-2", 1)
	e.reg.mu.Lock()
	e.reg.servers["srv-2"].Online = false
	e.reg.mu.Unlock()
	hubStats.delivery(KindTelegram, DeliveryOK)
	hubStats.delivery(KindTelegram, DeliveryFailed)
	c := &Collector{Reg: e.reg, Engine: e.eng, Notif: e.notif, Store: e.store, Home: t.TempDir()}
	w := common.NewPromWriter()
	c.Write(w)
	d, err := common.ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatalf("%v\n%s", err, w.Bytes())
	}
	if s, ok := d.Find("pm2go_process_cpu_percent", map[string]string{"server": "srv-1", "process": nasty}); !ok || s.Value != 5 {
		t.Fatalf("escaped process label: %+v %v", s, ok)
	}
	if s, _ := d.Find("pm2go_process_cpu_percent", map[string]string{"process": "web"}); s.Value != 10 {
		t.Fatalf("instances are summed, got %v", s.Value)
	}
	if s, _ := d.Find("pm2go_agents_connected", nil); s.Value != 1 {
		t.Fatalf("agents connected = %v", s.Value)
	}
	if s, _ := d.Find("pm2go_server_up", map[string]string{"server": "srv-2"}); s.Value != 0 {
		t.Fatal("offline server not 0")
	}
	if s, _ := d.Find("pm2go_processes", map[string]string{"server": "srv-1", "status": "errored"}); s.Value != 1 {
		t.Fatal("status count")
	}
	if _, ok := d.Find("pm2go_notifications_total", map[string]string{"kind": KindTelegram, "result": "failed"}); !ok {
		t.Fatal("notification counter missing")
	}
	if s, ok := d.Find("pm2go_build_info", nil); !ok || s.Labels["go"] == "" {
		t.Fatal("build info")
	}
}

func TestMetricsCardinalityCap(t *testing.T) {
	e := setup(t)
	procs := make([]common.ProcessInfo, 10000)
	for i := range procs {
		procs[i] = proc(fmt.Sprintf("p%d", i), 1, "online")
	}
	e.setSnapshot("big", 1, procs...)
	c := &Collector{Reg: e.reg, Home: t.TempDir()}
	w := common.NewPromWriter()
	c.Write(w)
	d, err := common.ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if n := d.Count("pm2go_process_cpu_percent"); n != maxProcessSeries {
		t.Fatalf("series = %d, want cap %d", n, maxProcessSeries)
	}
	if s, _ := d.Find("pm2go_metrics_dropped_series", map[string]string{"kind": "process"}); s.Value != float64(10000-maxProcessSeries) {
		t.Fatalf("dropped = %v", s.Value)
	}
	// all 10000 instances still show in the status count
	if s, _ := d.Find("pm2go_processes", map[string]string{"status": "online"}); s.Value != 10000 {
		t.Fatalf("status count = %v", s.Value)
	}
}

func TestMetricsHTTPCountsRoutesNotPaths(t *testing.T) {
	srv, api, _ := newAPI(t)
	readyAdmin(t, api)
	tok := mkToken(t, api, "admin", roleViewer)
	for i := 0; i < 3; i++ {
		http.Get(srv.URL + "/api/servers/never-" + fmt.Sprint(i)) // 401, same pattern
	}
	http.Get(srv.URL + "/no/such/path/xyz")
	_, body := scrape(t, srv.URL+"/metrics", tok)
	d, err := common.ParseProm(body)
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := d.Find("pm2go_http_requests_total", map[string]string{"route": "GET /api/servers/{name}", "code": "4xx"}); !ok || s.Value < 3 {
		t.Fatalf("route pattern count: %+v %v", s, ok)
	}
	if strings.Contains(body, "never-0") || strings.Contains(body, "xyz") {
		t.Fatal("raw path used as a label")
	}
}

func TestValidateMetricsListen(t *testing.T) {
	for addr, force := range map[string]bool{"": false, "127.0.0.1:9109": false, "[::1]:9109": false, "localhost:9109": false, "0.0.0.0:9109": true, ":9109": true} {
		if err := ValidateMetricsListen(addr, force); err != nil {
			t.Errorf("%q force=%v: %v", addr, force, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:9109", ":9109", "10.0.0.5:9109", "example.com:9109"} {
		if err := ValidateMetricsListen(addr, false); err == nil {
			t.Errorf("%q accepted without force", addr)
		}
	}
	if ValidateMetricsListen("nonsense", true) == nil {
		t.Error("bad address accepted")
	}
}

func TestMetricsListenerLoopbackNoTokenOtherRoutesGone(t *testing.T) {
	_, api, _ := newAPI(t)
	loop := httptest.NewServer(api.metricsHandler(true))
	defer loop.Close()
	if res, body := scrape(t, loop.URL+"/metrics", ""); res.StatusCode != 200 || !strings.Contains(body, "pm2go_build_info") {
		t.Fatalf("loopback scrape = %d", res.StatusCode)
	}
	if res, _ := scrape(t, loop.URL+"/api/servers", ""); res.StatusCode != 404 {
		t.Fatalf("other route on metrics listener = %d", res.StatusCode)
	}
	forced := httptest.NewServer(api.metricsHandler(false))
	defer forced.Close()
	if res, _ := scrape(t, forced.URL+"/metrics", ""); res.StatusCode != 401 {
		t.Fatalf("forced non-loopback without token = %d", res.StatusCode)
	}
	readyAdmin(t, api)
	if res, _ := scrape(t, forced.URL+"/metrics", mkToken(t, api, "admin", roleViewer)); res.StatusCode != 200 {
		t.Fatalf("forced with token = %d", res.StatusCode)
	}
}

func TestMetricsConfigKeysAccepted(t *testing.T) {
	for _, k := range []string{"metrics_listen", "metrics_listen_force"} {
		if bad, err := unknownKeys([]byte(`{"` + k + `": "x"}`)); err != nil || len(bad) != 0 {
			t.Errorf("%s flagged unknown: %v %v", k, bad, err)
		}
	}
}

// BenchmarkScrape50Agents measures the cost of one scrape of a hub with 50
// agents of 20 processes each. The result is in docs/knowledge-base/pm2go-metrics.md.
func BenchmarkScrape50Agents(b *testing.B) {
	store, err := OpenStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	reg := NewRegistry(store, NewIssues(store))
	for i := 0; i < 50; i++ {
		var procs []common.ProcessInfo
		for j := 0; j < 20; j++ {
			procs = append(procs, common.ProcessInfo{Name: fmt.Sprintf("app%d", j), Status: "online", CPU: 3, MemoryB: 1 << 20})
		}
		reg.servers[fmt.Sprintf("host%d", i)] = &ServerState{Name: fmt.Sprintf("host%d", i), Online: true, LastSeen: time.Now().UnixMilli(),
			Snapshot: &common.Snapshot{TS: time.Now().UnixMilli(), Processes: procs}}
	}
	c := &Collector{Reg: reg, Home: b.TempDir()}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := common.NewPromWriter()
		c.Write(w)
	}
}

// TestScrapeUnder100msAndRegistryLockShort checks the two numbers the docs
// promise: a 50-agent scrape stays far below 100 ms, and the registry lock is
// held only for the copy of the host table. The limits are generous because CI
// is slower than a laptop; the real figures are in the doc.
func TestScrapeUnder100msAndRegistryLockShort(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reg := NewRegistry(store, NewIssues(store))
	for i := 0; i < 50; i++ {
		var procs []common.ProcessInfo
		for j := 0; j < 20; j++ {
			procs = append(procs, common.ProcessInfo{Name: fmt.Sprintf("app%d", j), Status: "online"})
		}
		reg.servers[fmt.Sprintf("host%d", i)] = &ServerState{Name: fmt.Sprintf("host%d", i), Online: true, LastSeen: time.Now().UnixMilli(), Snapshot: &common.Snapshot{Processes: procs}}
	}
	c := &Collector{Reg: reg, Home: t.TempDir()}
	best := time.Hour
	for i := 0; i < 5; i++ {
		s := time.Now()
		c.Write(common.NewPromWriter())
		if d := time.Since(s); d < best {
			best = d
		}
	}
	if best > 100*time.Millisecond {
		t.Fatalf("scrape of 50 agents took %v", best)
	}
	lockBest := time.Hour
	for i := 0; i < 20; i++ {
		s := time.Now()
		reg.States()
		if d := time.Since(s); d < lockBest {
			lockBest = d
		}
	}
	if lockBest > 5*time.Millisecond {
		t.Fatalf("registry copy took %v", lockBest)
	}
}
