package hub

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// ---- schema ----

func TestMigrationSixUpgradesAVersionTwoDatabase(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+dir+"/hub.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, migrations[:2]); err != nil { // as an older release left it
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO issues(fp,server,name,sample,count,first_seen,last_seen) VALUES('f','s','n','old line',2,1,2)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var sample, stack, source string
	if err := st.db.QueryRow(`SELECT sample, stack, source FROM issues WHERE fp='f'`).Scan(&sample, &stack, &source); err != nil || sample != "old line" || stack != "" || source != "log" {
		t.Fatalf("issue after upgrade: %q %q %q %v", sample, stack, source, err)
	}
	if _, err := st.db.Exec(`INSERT INTO custom_metrics(server,proc,inst,metric,kind,ts,value) VALUES('s','p',0,'m','gauge',1,1)`); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := st.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != migrations[len(migrations)-1].version {
		t.Fatalf("version %d %v", v, err)
	}
}

func TestPruneRemovesOldCustomMetrics(t *testing.T) {
	e := setup(t)
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	for _, ts := range []int64{old, time.Now().UnixMilli()} {
		e.store.db.Exec(`INSERT INTO custom_metrics(server,proc,inst,metric,kind,ts,value) VALUES('s','p',0,'m','gauge',?,1)`, ts)
	}
	if err := e.store.Prune(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	var n int
	e.store.db.QueryRow(`SELECT COUNT(*) FROM custom_metrics`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d rows left, want 1", n)
	}
}

// ---- history ----

func custom(name string, inst int, vals map[string]float64, types map[string]string) common.ProcessInfo {
	return common.ProcessInfo{Name: name, Instance: inst, Status: "online", Custom: vals, CustomTypes: types}
}

func TestCustomHistoryCombinesInstancesAndBuckets(t *testing.T) {
	e := setup(t)
	types := map[string]string{"queue": "gauge", "reqs": "counter", "rate": "meter", "lat.count": "histogram", "lat.p95": "histogram"}
	base := int64(1_000_000_000_000)
	snap := func(ts int64, q0, q1, r0, r1 float64) {
		e.reg.persistCustom("s1", common.Snapshot{TS: ts, Processes: []common.ProcessInfo{
			custom("api", 0, map[string]float64{"queue": q0, "reqs": r0, "rate": 2, "lat.count": 10, "lat.p95": 100}, types),
			custom("api", 1, map[string]float64{"queue": q1, "reqs": r1, "rate": 3, "lat.count": 5, "lat.p95": 200}, types),
			custom("other", 0, map[string]float64{"queue": 999}, types),
		}}, ts)
	}
	snap(base, 10, 20, 100, 50)
	snap(base+10_000, 30, 40, 110, 60) // same 60 s bucket
	snap(base+120_000, 50, 50, 200, 70)
	got, err := e.store.CustomHistory("s1", "api", base-1, 60_000)
	if err != nil {
		t.Fatal(err)
	}
	pts := func(m string) []float64 {
		var out []float64
		for _, p := range got[m].Points {
			out = append(out, p.Value)
		}
		return out
	}
	eq := func(m string, want ...float64) {
		t.Helper()
		g := pts(m)
		if len(g) != len(want) {
			t.Fatalf("%s: %v, want %v", m, g, want)
		}
		for i := range g {
			if g[i] != want[i] {
				t.Fatalf("%s: %v, want %v", m, g, want)
			}
		}
	}
	eq("queue", 25, 50)     // instances averaged per timestamp (15, 35), then the bucket (25)
	eq("reqs", 170, 270)    // instances summed (150, 170), bucket keeps the maximum
	eq("rate", 5, 5)        // meters add up
	eq("lat.count", 15, 15) // histogram counts add up
	eq("lat.p95", 150, 150) // percentiles average
	if got["queue"].Kind != "gauge" || got["reqs"].Kind != "counter" {
		t.Fatalf("kinds: %+v", got)
	}
	if len(got) != 5 {
		t.Fatalf("another process leaked in: %v", got)
	}
}

// ---- alerts ----

func TestCustomMetricAlertFiresAndResolvesAndReachesTelegram(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "queue deep", Enabled: true, Level: "warning", Type: TypeCustomMetric,
		Metric: "queue", Comparison: ">", Threshold: 100, DurationS: 60, NotifyResolved: true, Process: "api"}); err != nil {
		t.Fatal(err)
	}
	set := func(a, b float64) {
		e.setSnapshot("s1", 5,
			custom("api", 0, map[string]float64{"queue": a}, map[string]string{"queue": "gauge"}),
			custom("api", 1, map[string]float64{"queue": b}, map[string]string{"queue": "gauge"}),
			custom("worker", 0, map[string]float64{"queue": 5000}, nil)) // not matched by the rule's process
	}
	set(150, 150) // average 150
	e.eng.Evaluate()
	act := e.eng.Active()
	if len(act) != 1 || act[0].State != "pending" || act[0].Process != "api" || act[0].Value != 150 {
		t.Fatalf("want one pending alert for api, got %+v", act)
	}
	e.advance(30 * time.Second)
	if e.tg.count() != 0 {
		t.Fatal("notified before the duration elapsed")
	}
	set(50, 250) // the average (150) still holds
	e.advance(31 * time.Second)
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" {
		t.Fatalf("want firing, got %+v", a)
	}
	msg := e.tg.wait(t, 1)[0]["text"].(string)
	if !strings.Contains(msg, "queue deep") || !strings.Contains(msg, "queue = 150") || !strings.Contains(msg, "api") {
		t.Fatalf("telegram text: %s", msg)
	}
	set(10, 10)
	e.advance(time.Second)
	e.advance(11 * time.Second)
	if len(e.eng.Active()) != 0 {
		t.Fatalf("still active: %+v", e.eng.Active())
	}
	if got := e.tg.wait(t, 2)[1]["text"].(string); !strings.Contains(strings.ToLower(got), "resolved") {
		t.Fatalf("resolved message: %s", got)
	}
}

func TestCustomMetricLessThanAndMissingMetric(t *testing.T) {
	e := setup(t)
	e.eng.AddRule(Rule{Name: "no jobs", Enabled: true, Level: "warning", Type: TypeCustomMetric, Metric: "jobs_per_min", Comparison: "<", Threshold: 1})
	e.setSnapshot("s1", 5, proc("api", 1, "online")) // does not report the metric: nothing to compare
	e.eng.Evaluate()
	if len(e.eng.Active()) != 0 {
		t.Fatalf("a process without the metric must not alert: %+v", e.eng.Active())
	}
	e.setSnapshot("s1", 5, custom("api", 0, map[string]float64{"jobs_per_min": 0}, map[string]string{"jobs_per_min": "meter"}))
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].Value != 0 {
		t.Fatalf("want an alert for 0 < 1, got %+v", a)
	}
	// the app stops reporting (stopped or disconnected): the alert resolves
	e.setSnapshot("s1", 5, proc("api", 1, "stopped"))
	e.advance(time.Second)
	e.advance(11 * time.Second)
	if len(e.eng.Active()) != 0 {
		t.Fatalf("alert did not resolve when the metric vanished: %+v", e.eng.Active())
	}
}

func TestCustomMetricRuleValidation(t *testing.T) {
	base := Rule{Name: "x", Level: "warning", Type: TypeCustomMetric, Metric: "m", Comparison: ">", Threshold: 1}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mut := range []func(*Rule){
		func(r *Rule) { r.Metric = "" },
		func(r *Rule) { r.Metric = strings.Repeat("m", 201) },
		func(r *Rule) { r.Comparison = "" },
		func(r *Rule) { r.Comparison = ">=" },
	} {
		r := base
		mut(&r)
		if r.Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	neg := base
	neg.Threshold, neg.Comparison = -5, "<" // a threshold of zero or below is fine here
	if err := neg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// ---- API with a fake agent ----

type fakeAgent struct {
	conn *websocket.Conn
	mu   sync.Mutex
	cmds []common.Command
}

func (f *fakeAgent) send(t *testing.T, typ string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.conn.WriteJSON(common.Envelope{Type: typ, Data: b}); err != nil {
		t.Fatal(err)
	}
}

// connectAgent opens an agent session as machine "box1". reply decides the
// answer to each command; returning false means no answer at all.
func connectAgent(t *testing.T, srv *httptest.Server, reply func(common.Command) (common.CommandResult, bool)) *fakeAgent {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/agent/ws", http.Header{"Authorization": {"Bearer key"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakeAgent{conn: conn}
	f.send(t, common.MsgHello, common.Hello{Machine: "box1", Hostname: "h", OS: "linux", CPUCount: 2})
	go func() {
		for {
			var env common.Envelope
			if conn.ReadJSON(&env) != nil {
				return
			}
			var c common.Command
			if env.Type != common.MsgCommand || json.Unmarshal(env.Data, &c) != nil {
				continue
			}
			f.mu.Lock()
			f.cmds = append(f.cmds, c)
			f.mu.Unlock()
			if res, ok := reply(c); ok {
				res.ID = c.ID
				b, _ := json.Marshal(res)
				f.mu.Lock()
				conn.WriteJSON(common.Envelope{Type: common.MsgResult, Data: b})
				f.mu.Unlock()
			}
		}
	}()
	return f
}

func waitServer(t *testing.T, api *API, name string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := api.reg.State(name); ok && st.Online {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("agent never attached")
}

func TestCallActionThroughHub(t *testing.T) {
	srv, api, _ := newAPI(t)
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	agent := connectAgent(t, srv, func(c common.Command) (common.CommandResult, bool) {
		switch c.Name {
		case "echo":
			return common.CommandResult{OK: true, Result: c.Args}, true
		case "boom":
			return common.CommandResult{OK: false, Error: "cache is locked"}, true
		case "unknown":
			return common.CommandResult{OK: false, Error: `unknown action "unknown"`}, true
		case "silent":
			return common.CommandResult{}, false
		}
		return common.CommandResult{OK: true}, true
	})
	waitServer(t, api, "box1")

	const path = "/api/servers/box1/action"
	body := `{"target":"api","name":"echo","args":{"secret":"hunter2","n":3},"instance":1}`
	if r := do(t, srv, "POST", path, body, viewer); r.StatusCode != 403 {
		t.Fatalf("viewer called an action: %d", r.StatusCode)
	}
	r := do(t, srv, "POST", path, body, op)
	if r.StatusCode != 200 {
		t.Fatalf("success path = %d %s", r.StatusCode, bodyOf(r))
	}
	var ok struct {
		OK     bool
		Result map[string]any
	}
	if err := json.NewDecoder(r.Body).Decode(&ok); err != nil || !ok.OK || ok.Result["n"] != float64(3) {
		t.Fatalf("response: %+v %v", ok, err)
	}
	agent.mu.Lock()
	got := agent.cmds[0]
	agent.mu.Unlock()
	if got.Action != "call_action" || got.Target != "api" || got.Name != "echo" || got.Instance == nil || *got.Instance != 1 {
		t.Fatalf("command to the agent: %+v", got)
	}

	// the app's error text, an unknown action, malformed requests
	if r := do(t, srv, "POST", path, `{"target":"api","name":"boom"}`, op); r.StatusCode != 502 || !strings.Contains(bodyOf(r), "cache is locked") {
		t.Fatalf("app error = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", path, `{"target":"api","name":"unknown"}`, op); r.StatusCode != 502 || !strings.Contains(bodyOf(r), "unknown action") {
		t.Fatalf("unknown action = %d", r.StatusCode)
	}
	for _, bad := range []string{`{"name":"echo"}`, `{"target":"api"}`, `{"target":"api","name":"echo","args":[1]}`, `nonsense`} {
		if r := do(t, srv, "POST", path, bad, op); r.StatusCode != 400 {
			t.Errorf("%s = %d, want 400", bad, r.StatusCode)
		}
	}
	// no answer from the agent: the call times out
	old := actionWait
	actionWait = 300 * time.Millisecond
	defer func() { actionWait = old }()
	if r := do(t, srv, "POST", path, `{"target":"api","name":"silent"}`, op); r.StatusCode != 502 || !strings.Contains(bodyOf(r), "timed out") {
		t.Fatalf("timeout = %d", r.StatusCode)
	}
	// offline server
	if r := do(t, srv, "POST", "/api/servers/ghost/action", `{"target":"api","name":"echo"}`, op); r.StatusCode != 502 || !strings.Contains(bodyOf(r), "offline") {
		t.Fatalf("offline = %d", r.StatusCode)
	}

	// audit: every call is a row; names yes, argument values never
	admin := authz{cookie: mkSession(t, api, mkUser(t, api, "adm", roleAdmin))}
	raw := bodyOf(do(t, srv, "GET", "/api/audit?action=action.call&limit=50", "", admin))
	var rows []AuditEntry
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) < 5 {
		t.Fatalf("%d audit rows (%v): %s", len(rows), err, raw)
	}
	if strings.Contains(raw, "hunter2") {
		t.Fatalf("argument value in the audit log: %s", raw)
	}
	var okRow, failRow bool
	for _, r := range rows {
		if r.User == "op" && r.Success && r.Target == "box1/api" && strings.Contains(r.Detail, "echo") && strings.Contains(r.Detail, "secret") {
			okRow = true
		}
		if r.User == "op" && !r.Success && strings.Contains(r.Detail, "cache is locked") {
			failRow = true
		}
	}
	if !okRow || !failRow {
		t.Fatalf("audit rows incomplete: %s", raw)
	}
}

func TestCallActionWhenAgentDisconnectsMidCall(t *testing.T) {
	srv, api, _ := newAPI(t)
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	got := make(chan struct{}, 1)
	agent := connectAgent(t, srv, func(common.Command) (common.CommandResult, bool) {
		got <- struct{}{}
		return common.CommandResult{}, false
	})
	waitServer(t, api, "box1")
	done := make(chan *http.Response, 1)
	go func() { done <- do(t, srv, "POST", "/api/servers/box1/action", `{"target":"api","name":"x"}`, op) }()
	<-got
	agent.conn.Close()
	r := <-done
	if r.StatusCode != 502 || !strings.Contains(bodyOf(r), "disconnected") {
		t.Fatalf("status %d", r.StatusCode)
	}
}

func TestCustomEndpointShowsHistoryAndLatest(t *testing.T) {
	srv, api, _ := newAPI(t)
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	now := time.Now().UnixMilli()
	api.reg.persistCustom("box1", common.Snapshot{Processes: []common.ProcessInfo{
		custom("api", 0, map[string]float64{"queue": 7}, map[string]string{"queue": "gauge"})}}, now-300_000) // five minutes ago, far from the live snapshot
	// snapshots arrive over the real websocket path too
	agent := connectAgent(t, srv, func(common.Command) (common.CommandResult, bool) { return common.CommandResult{}, false })
	waitServer(t, api, "box1")
	agent.send(t, common.MsgSnapshot, common.Snapshot{TS: now, Processes: []common.ProcessInfo{
		custom("api", 0, map[string]float64{"queue": 9, "reqs": 4}, map[string]string{"queue": "gauge", "reqs": "counter"})}})
	deadline := time.Now().Add(30 * time.Second)
	var resp struct {
		Metrics map[string]struct {
			Kind   string
			Points []struct {
				TS int64
				V  float64
			}
		}
		Latest map[string]float64
	}
	for {
		r := do(t, srv, "GET", "/api/servers/box1/custom?proc=api&range=15m", "", viewer)
		if r.StatusCode != 200 {
			t.Fatalf("status %d %s", r.StatusCode, bodyOf(r))
		}
		resp.Latest = nil
		json.NewDecoder(r.Body).Decode(&resp)
		if resp.Latest["queue"] == 9 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if resp.Latest["queue"] != 9 || resp.Latest["reqs"] != 4 {
		t.Fatalf("latest: %v", resp.Latest)
	}
	// The stored point is there. The live snapshot is persisted a moment after
	// it becomes visible as "latest", so a second point may or may not exist yet.
	if m := resp.Metrics["queue"]; m.Kind != "gauge" || len(m.Points) == 0 || m.Points[0].V != 7 {
		t.Fatalf("history: %+v", resp.Metrics)
	}
	if r := do(t, srv, "GET", "/api/servers/box1/custom", "", viewer); r.StatusCode != 400 {
		t.Fatalf("missing proc = %d", r.StatusCode)
	}
}

func TestSnapshotPersistsCustomMetricsWithOtherMetrics(t *testing.T) {
	e := setup(t)
	e.reg.OnSnapshot("nobody", common.Snapshot{}) // unknown server: ignored
	e.reg.mu.Lock()
	e.reg.servers["s1"] = &ServerState{Name: "s1"}
	e.reg.mu.Unlock()
	e.reg.OnSnapshot("s1", common.Snapshot{TS: time.Now().UnixMilli(), Processes: []common.ProcessInfo{
		custom("api", 0, map[string]float64{"m": 1}, nil)}})
	var kind string
	if err := e.store.db.QueryRow(`SELECT kind FROM custom_metrics WHERE server='s1' AND metric='m'`).Scan(&kind); err != nil || kind != "gauge" {
		t.Fatalf("kind %q (%v): a metric without a type is stored as gauge", kind, err)
	}
}

// ---- error reports ----

func TestAppErrorsGroupIntoIssues(t *testing.T) {
	srv, api, _ := newAPI(t)
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	agent := connectAgent(t, srv, func(common.Command) (common.CommandResult, bool) { return common.CommandResult{}, false })
	waitServer(t, api, "box1")
	now := time.Now().UnixMilli()
	rep := func(msg, stack, fp string) {
		agent.send(t, common.MsgAppError, common.AppError{TS: now, Name: "api", Message: msg, Stack: stack, Fingerprint: fp, Level: "error"})
	}
	rep("db timeout after 31 ms", "main.handler\n\tmain.go:10\n", "")
	rep("db timeout after 47 ms", "main.handler\n\tmain.go:10\n", "") // same shape: grouped
	rep("cache miss storm", "main.cache\n\tcache.go:7\n", "cache")
	rep("cache miss storm again", "main.cache\n\tcache.go:7\n", "cache") // grouped by key, latest text wins
	agent.send(t, common.MsgAppError, common.AppError{Name: "", Message: "no process name"})
	agent.send(t, common.MsgAppError, common.AppError{Name: "api", Message: ""})
	deadline := time.Now().Add(30 * time.Second)
	var list []Issue
	for time.Now().Before(deadline) {
		list = api.reg.Issues.List("")
		total := int64(0)
		for _, i := range list {
			total += i.Count
		}
		if total >= 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(list) != 2 {
		t.Fatalf("want 2 issues, got %+v", list)
	}
	by := map[string]Issue{}
	for _, i := range list {
		by[i.Sample] = i
	}
	db, ok := by["db timeout after 47 ms"]
	if !ok || db.Count != 2 || db.Source != "app" || !strings.Contains(db.Stack, "main.go:10") || db.Server != "box1" || db.Name != "api" {
		t.Fatalf("db issue: %+v (all: %+v)", db, list)
	}
	if c, ok := by["cache miss storm again"]; !ok || c.Count != 2 || c.Fingerprint != "k:cache" {
		t.Fatalf("cache issue: %+v", by)
	}
	// they are served and persisted with stack and source
	r := do(t, srv, "GET", "/api/issues", "", viewer)
	if b := bodyOf(r); !strings.Contains(b, `"stack":"main.handler`) || !strings.Contains(b, `"source":"app"`) {
		t.Fatalf("api output: %s", b)
	}
	api.reg.Issues.Flush()
	reloaded := NewIssues(api.store).List("")
	if len(reloaded) != 2 {
		t.Fatalf("reloaded %d issues", len(reloaded))
	}
	for _, i := range reloaded {
		if i.Source != "app" || i.Stack == "" {
			t.Errorf("lost on reload: %+v", i)
		}
	}
	// a resolved issue reopens when the error comes back
	api.reg.Issues.SetStatus("box1", "api", db.Fingerprint, "resolved")
	rep("db timeout after 5 ms", "main.handler\n\tmain.go:10\n", "")
	deadline = time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if i := api.reg.Issues.List("open"); len(i) == 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("resolved issue did not reopen")
}

func TestLogIssuesStillWorkAndAreMarkedAsLog(t *testing.T) {
	e := setup(t)
	e.reg.OnLogs("s1", []common.LogLine{{TS: 1, Name: "api", Line: "ERROR it broke"}})
	e.reg.Issues.Flush()
	list := NewIssues(e.store).List("")
	if len(list) != 1 || list[0].Source != "log" || list[0].Stack != "" {
		t.Fatalf("%+v", list)
	}
}
