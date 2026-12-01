package hub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

var statusT0 = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func ev(at time.Time, server, name string, inst int, up, manual bool) uptimeEvent {
	return uptimeEvent{ts: at.UnixMilli(), server: server, name: name, inst: inst, up: up, manual: manual}
}

func matchAll(string, string) bool { return true }

func TestComputeUptime(t *testing.T) {
	to := statusT0
	from := to.Add(-10 * time.Hour)
	h := func(n float64) time.Time { return from.Add(time.Duration(n * float64(time.Hour))) }
	// up before the window, down from hour 2 to 3 (crash), up again: 9 of 10 hours.
	evs := []uptimeEvent{
		ev(from.Add(-48*time.Hour), "s", "web", 0, true, false),
		ev(h(2), "s", "web", 0, false, false),
		ev(h(3), "s", "web", 0, true, false),
	}
	pct, last := computeUptime(evs, matchAll, from, to)
	if pct == nil || *pct != 90 {
		t.Fatalf("uptime = %v, want 90", pct)
	}
	if last == nil || *last != h(2).Unix() {
		t.Fatalf("last incident = %v, want %d", last, h(2).Unix())
	}

	// A manual stop counts as downtime but is not an incident.
	evs = []uptimeEvent{ev(from.Add(-time.Hour), "s", "web", 0, true, false), ev(h(5), "s", "web", 0, false, true)}
	pct, last = computeUptime(evs, matchAll, from, to)
	if pct == nil || *pct != 50 || last != nil {
		t.Fatalf("manual stop: pct=%v last=%v", pct, last)
	}

	// Time before the first event is unknown: first event at hour 6, down at 7, up at 8.
	evs = []uptimeEvent{ev(h(6), "s", "web", 0, true, false), ev(h(7), "s", "web", 0, false, false), ev(h(8), "s", "web", 0, true, false)}
	pct, _ = computeUptime(evs, matchAll, from, to)
	if pct == nil || *pct != 75 { // known from hour 6: up 1 h, down 1 h, up 2 h = 3 of 4
		t.Fatalf("unknown prefix: %v", pct)
	}

	// Two instances: the process is up while one of them is.
	evs = []uptimeEvent{ev(from, "s", "web", 0, true, false), ev(from, "s", "web", 1, true, false), ev(h(4), "s", "web", 0, false, false)}
	pct, last = computeUptime(evs, matchAll, from, to)
	if pct == nil || *pct != 100 || last != nil {
		t.Fatalf("one instance down: %v %v", pct, last)
	}

	// A group is up only while all of its processes are.
	evs = []uptimeEvent{ev(from, "s", "a", 0, true, false), ev(from, "s", "b", 0, true, false), ev(h(5), "s", "b", 0, false, false)}
	pct, _ = computeUptime(evs, matchAll, from, to)
	if pct == nil || *pct != 50 {
		t.Fatalf("group: %v", pct)
	}

	// Nothing recorded: no data, never a made-up 100.
	if pct, last = computeUptime(nil, matchAll, from, to); pct != nil || last != nil {
		t.Fatalf("no data: %v %v", pct, last)
	}
	// Other processes are ignored.
	only := func(s, n string) bool { return n == "x" }
	if pct, _ = computeUptime(evs, only, from, to); pct != nil {
		t.Fatalf("filter: %v", pct)
	}
}

func TestStatusRateFromEnv(t *testing.T) {
	if c, off := statusRateFromEnv(""); off || c.perMin != 60 || c.burst != 20 {
		t.Fatalf("default: %v %v", c, off)
	}
	if _, off := statusRateFromEnv("off"); !off {
		t.Fatal("off")
	}
	if c, _ := statusRateFromEnv("30"); c.perMin != 30 || c.burst != 10 {
		t.Fatalf("30: %v", c)
	}
	if c, _ := statusRateFromEnv("junk"); c.perMin != 60 {
		t.Fatalf("junk: %v", c)
	}
}

// statusEnv is a hub whose only server and process carry names that must never be public.
type statusEnv struct {
	api   *API
	h     http.Handler
	clock *fakeClock
}

const (
	secretHost  = "secret-host-77"
	secretProc  = "billing-worker-x9"
	secretGroup = "internal-team-zeta"
	secretLog   = "PASSWORD=hunter2-in-a-log-line"
	secretPath  = "/srv/private/app/billing"
)

func newStatusEnv(t *testing.T) *statusEnv {
	t.Helper()
	e := setup(t)
	cfg := Config{AdminPassword: "pw", AgentKey: "key", SessionSecret: "secret", RetentionDays: 1}
	au, err := newAuth(cfg, e.store)
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: statusT0}
	api := &API{cfg: cfg, auth: au, store: e.store, reg: e.reg, engine: e.eng, notif: e.notif, limitClock: clock.Now}
	// A connected server with private data on it.
	e.reg.mu.Lock()
	e.reg.servers[secretHost] = &ServerState{Name: secretHost, Online: true, LastSeen: time.Now().UnixMilli(),
		Hello: common.Hello{Hostname: secretHost, OS: "linux", Machine: secretHost},
		Snapshot: &common.Snapshot{TS: time.Now().UnixMilli(), Processes: []common.ProcessInfo{
			{Name: secretProc, Status: "online", OutLog: secretPath + "/out.log", ErrLog: secretPath + "/err.log", PID: 4242,
				Config: common.AppConfig{Name: secretProc, Script: secretPath + "/run.sh", Cwd: secretPath}}}}}
	e.reg.mu.Unlock()
	if err := e.store.SetLabels(secretHost, secretGroup, []string{"prod"}); err != nil {
		t.Fatal(err)
	}
	e.reg.OnLogs(secretHost, []common.LogLine{{TS: time.Now().UnixMilli(), Name: secretProc, Stream: "out", Line: secretLog}})
	put := func(ts time.Time, typ string, manual bool) {
		m := 0
		if manual {
			m = 1
		}
		if _, err := e.store.db.Exec(`INSERT INTO events(ts,server,name,inst,type,status,manual) VALUES(?,?,?,?,?,?,?)`,
			ts.UnixMilli(), secretHost, secretProc, 0, typ, typ, m); err != nil {
			t.Fatal(err)
		}
	}
	put(statusT0.Add(-24*time.Hour), "online", false)
	put(statusT0.Add(-12*time.Hour), "errored", false)
	put(statusT0.Add(-11*time.Hour), "online", false)
	return &statusEnv{api: api, h: api.Handler(), clock: clock}
}

func (s *statusEnv) get(path, ip string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.RemoteAddr = ip + ":5555"
	r.Header.Set("Cookie", "pm2go_session=anything")
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	return w
}

func (s *statusEnv) enable(t *testing.T, c StatusPageSettings) {
	t.Helper()
	c.Enabled = true
	if err := s.api.store.PutSetting(settingStatusPage, c); err != nil {
		t.Fatal(err)
	}
	s.api.statusPage().invalidate()
}

func TestStatusPageDisabledByDefault(t *testing.T) {
	s := newStatusEnv(t)
	for _, p := range []string{"/status", "/status/data.json", "/status/status.js", "/status/status.css"} {
		if w := s.get(p, "1.1.1.1"); w.Code != 404 {
			t.Fatalf("%s = %d while disabled", p, w.Code)
		}
	}
	// Enabled but nothing opted in: an empty list, not everything.
	s.enable(t, StatusPageSettings{})
	var p statusPayload
	w := s.get("/status/data.json", "1.1.1.1")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || len(p.Items) != 0 || p.Overall != "unknown" {
		t.Fatalf("empty page: %d %s", w.Code, w.Body.String())
	}
}

// TestStatusPayloadLeaksNothing is the privacy test: the page, the script and the
// JSON must not contain the host, the process name, the group, paths, ids, logs or metrics.
func TestStatusPayloadLeaksNothing(t *testing.T) {
	s := newStatusEnv(t)
	s.enable(t, StatusPageSettings{Title: "Acme status", Incident: "Database maintenance tonight",
		Items: []StatusItemConfig{
			{Kind: statusKindProcess, Server: secretHost, Name: secretProc, Label: "Billing"},
			{Kind: statusKindGroup, Group: secretGroup, Label: "Everything"},
		}})
	var all strings.Builder
	for _, p := range []string{"/status", "/status/data.json", "/status/status.js", "/status/status.css"} {
		w := s.get(p, "2.2.2.2")
		if w.Code != 200 {
			t.Fatalf("%s = %d", p, w.Code)
		}
		all.WriteString(w.Body.String())
	}
	low := strings.ToLower(all.String())
	for _, bad := range []string{secretHost, secretProc, secretGroup, secretLog, secretPath, "hunter2", "4242", "linux", "prod", "cpu", "memory", "hostname"} {
		if strings.Contains(low, strings.ToLower(bad)) {
			t.Errorf("public output contains %q", bad)
		}
	}

	// The JSON has exactly these keys: a new field must be added here on purpose.
	var raw map[string]any
	body := s.get("/status/data.json", "2.2.2.2").Body.Bytes()
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"title": true, "incident": true, "overall": true, "updated_at": true, "window_days": true, "items": true}
	for k := range raw {
		if !want[k] {
			t.Errorf("unexpected top-level key %q", k)
		}
	}
	items := raw["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %d", len(items))
	}
	wantItem := map[string]bool{"name": true, "status": true, "uptime_pct": true, "last_incident": true}
	for _, it := range items {
		for k := range it.(map[string]any) {
			if !wantItem[k] {
				t.Errorf("unexpected item key %q", k)
			}
		}
	}
	first := items[0].(map[string]any)
	if first["name"] != "Billing" || first["status"] != "up" {
		t.Fatalf("item = %v", first)
	}
	// 1 hour down in the 24 hours known: 23 of 24 hours = 95.83.
	if first["uptime_pct"].(float64) != 95.83 {
		t.Fatalf("uptime = %v", first["uptime_pct"])
	}
	if first["last_incident"].(float64) != float64(statusT0.Add(-12*time.Hour).Unix()) {
		t.Fatalf("last incident = %v", first["last_incident"])
	}
}

func TestStatusHeadersAndNoCookies(t *testing.T) {
	s := newStatusEnv(t)
	s.enable(t, StatusPageSettings{Items: []StatusItemConfig{{Kind: statusKindProcess, Server: secretHost, Name: secretProc, Label: "Billing"}}})
	for _, p := range []string{"/status", "/status/data.json", "/status/status.js", "/status/status.css"} {
		w := s.get(p, "3.3.3.3")
		h := w.Header()
		if h.Get("Set-Cookie") != "" {
			t.Errorf("%s sets a cookie", p)
		}
		csp := h.Get("Content-Security-Policy")
		for _, need := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, need) {
				t.Errorf("%s: csp %q lacks %q", p, csp, need)
			}
		}
		if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("%s: csp allows inline code: %s", p, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers %v", p, h)
		}
	}
	if ct := s.get("/status/data.json", "3.3.3.3").Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type %q", ct)
	}
	// The page has no inline script or style and no inline handlers.
	page := s.get("/status", "3.3.3.3").Body.String()
	for _, bad := range []string{"<script>", "style=", " onclick", " onload", "javascript:"} {
		if strings.Contains(page, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	if w := s.get("/status/other", "3.3.3.3"); w.Code != 404 {
		t.Errorf("unknown file = %d", w.Code)
	}
}

func TestStatusCacheAndRateLimit(t *testing.T) {
	s := newStatusEnv(t)
	s.enable(t, StatusPageSettings{Title: "One", Items: []StatusItemConfig{{Kind: statusKindProcess, Server: secretHost, Name: secretProc, Label: "Billing"}}})
	first := s.get("/status/data.json", "4.4.4.4").Body.String()
	// Settings written behind the cache's back (no invalidate) stay unseen inside the TTL.
	if err := s.api.store.PutSetting(settingStatusPage, StatusPageSettings{Enabled: true, Title: "Two", Items: []StatusItemConfig{}}); err != nil {
		t.Fatal(err)
	}
	s.clock.Advance(statusCacheTTL - time.Second)
	if got := s.get("/status/data.json", "4.4.4.4").Body.String(); got != first {
		t.Fatalf("payload rebuilt inside the TTL:\n%s\n%s", got, first)
	}
	s.clock.Advance(2 * time.Second)
	if got := s.get("/status/data.json", "4.4.4.4").Body.String(); !strings.Contains(got, `"Two"`) {
		t.Fatalf("payload not rebuilt after the TTL: %s", got)
	}

	// Rate limit per address: the burst passes, then 429 with Retry-After; another address is not affected.
	ip := "5.5.5.5"
	var limited *httptest.ResponseRecorder
	for i := 0; i < 40 && limited == nil; i++ {
		if w := s.get("/status/data.json", ip); w.Code == 429 {
			limited = w
		}
	}
	if limited == nil || limited.Header().Get("Retry-After") == "" {
		t.Fatal("no 429 with Retry-After after a burst")
	}
	if w := s.get("/status/data.json", "6.6.6.6"); w.Code != 200 {
		t.Fatalf("other address = %d", w.Code)
	}
	s.clock.Advance(time.Minute)
	if w := s.get("/status/data.json", ip); w.Code != 200 {
		t.Fatalf("after refill = %d", w.Code)
	}
}

func TestStatusLiveDownAndOverall(t *testing.T) {
	s := newStatusEnv(t)
	s.enable(t, StatusPageSettings{Items: []StatusItemConfig{{Kind: statusKindProcess, Server: secretHost, Name: secretProc, Label: "Billing"},
		{Kind: statusKindProcess, Server: secretHost, Name: "missing", Label: "Ghost"}}})
	var p statusPayload
	_ = json.Unmarshal(s.get("/status/data.json", "7.7.7.7").Body.Bytes(), &p)
	if p.Items[0].Status != "up" || p.Items[1].Status != "unknown" || p.Overall != "ok" {
		t.Fatalf("%+v", p)
	}
	s.api.reg.mu.Lock()
	s.api.reg.servers[secretHost].Snapshot.Processes[0].Status = "errored"
	s.api.reg.mu.Unlock()
	s.clock.Advance(time.Minute)
	_ = json.Unmarshal(s.get("/status/data.json", "7.7.7.7").Body.Bytes(), &p)
	if p.Items[0].Status != "down" || p.Overall != "degraded" {
		t.Fatalf("%+v", p)
	}
}

func TestStatusSettingsValidation(t *testing.T) {
	bad := []StatusPageSettings{
		{Title: strings.Repeat("x", 81)},
		{Title: "a\nb"},
		{Incident: strings.Repeat("x", 501)},
		{Items: []StatusItemConfig{{Kind: "process", Server: "s", Name: "n"}}},                                        // no label
		{Items: []StatusItemConfig{{Kind: "process", Name: "n", Label: "x"}}},                                         // no server
		{Items: []StatusItemConfig{{Kind: "group", Label: "x"}}},                                                      // no group
		{Items: []StatusItemConfig{{Kind: "other", Label: "x"}}},                                                      // bad kind
		{Items: []StatusItemConfig{{Kind: "group", Group: "g", Label: "x"}, {Kind: "group", Group: "g", Label: "y"}}}, // duplicate
	}
	for i, c := range bad {
		if c.validate() == "" {
			t.Errorf("case %d accepted", i)
		}
	}
	ok := StatusPageSettings{Title: " T ", Incident: "line1\nline2", Items: []StatusItemConfig{{Kind: "process", Server: "s", Name: "n", Group: "ignored", Label: " L "}}}
	if msg := ok.validate(); msg != "" || ok.Title != "T" || ok.Items[0].Label != "L" || ok.Items[0].Group != "" {
		t.Fatalf("%q %+v", msg, ok)
	}
}

func TestStatusSettingsAPI(t *testing.T) {
	srv, api, _ := newAPI(t)
	adm := authz{cookie: mkSession(t, api, readyAdmin(t, api))}
	// Public routes need no login; settings do.
	if r, _ := http.Get(srv.URL + "/api/settings/status-page"); r.StatusCode != 401 {
		t.Fatalf("settings without login = %d", r.StatusCode)
	}
	if r, _ := http.Get(srv.URL + "/status"); r.StatusCode != 404 {
		t.Fatalf("disabled page = %d", r.StatusCode)
	}
	put := func(body string) (int, string) {
		r := do(t, srv, "PUT", "/api/settings/status-page", body, adm)
		return r.StatusCode, bodyOf(r)
	}
	if code, body := put(`{"enabled":true,"items":[{"kind":"group","label":"x"}]}`); code != 400 {
		t.Fatalf("bad item = %d %s", code, body)
	}
	if code, body := put(`{"enabled":true,"title":"Hello","items":[{"kind":"process","server":"a","name":"b","label":"Site"}]}`); code != 200 {
		t.Fatalf("put = %d %s", code, body)
	}
	if got := LoadStatusPageSettings(api.store); !got.Enabled || got.Title != "Hello" || len(got.Items) != 1 {
		t.Fatalf("stored %+v", got)
	}
	resp, err := http.Get(srv.URL + "/status/data.json")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("public after enable: %v %v", err, resp)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"Hello"`) || !strings.Contains(string(b), `"Site"`) {
		t.Fatalf("payload %s", b)
	}
	if code, _ := put(`{"enabled":false,"items":[]}`); code != 200 {
		t.Fatalf("disable = %d", code)
	}
	if r, _ := http.Get(srv.URL + "/status/data.json"); r.StatusCode != 404 {
		t.Fatalf("after disable = %d", r.StatusCode)
	}
}
