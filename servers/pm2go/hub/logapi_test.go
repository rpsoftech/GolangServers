package hub

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

type logAPIEnv struct {
	srvURL        string
	api           *API
	ls            *LogStore
	viewer, admin authz
	do            func(method, path, body string, z authz) *http.Response
}

func newLogAPI(t *testing.T) *logAPIEnv {
	t.Helper()
	srv, api, _ := newAPI(t)
	ls := newLogs(t, LogOptions{})
	api.logdb = ls // before the first request
	seed(t, ls)
	e := &logAPIEnv{srvURL: srv.URL, api: api, ls: ls,
		viewer: authz{cookie: mkSession(t, api, mkUser(t, api, "vv", roleViewer))},
		admin:  authz{cookie: mkSession(t, api, mkUser(t, api, "aa", roleAdmin))}}
	e.do = func(method, path, body string, z authz) *http.Response { return do(t, srv, method, path, body, z) }
	return e
}

func decode[T any](t *testing.T, r *http.Response) T {
	t.Helper()
	var v T
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLogAPISearchContextStats(t *testing.T) {
	e := newLogAPI(t)
	r := e.do("GET", "/api/logs/search?server=box1&proc=api&q="+url.QueryEscape("login")+"&limit=5", "", e.viewer)
	if r.StatusCode != 200 {
		t.Fatalf("search = %d", r.StatusCode)
	}
	p := decode[LogPage](t, r)
	if len(p.Lines) != 1 || p.Lines[0].Line != "user login ok name=alice" || len(p.Terms) != 1 || p.Terms[0] != "login" {
		t.Fatalf("page = %+v", p)
	}
	for _, bad := range []string{"limit=x", "from=-5", "to=abc", "before_id=1.5", "stream=bogus"} {
		if c := e.do("GET", "/api/logs/search?"+bad, "", e.viewer).StatusCode; c != 400 {
			t.Errorf("%s = %d, want 400", bad, c)
		}
	}
	// injection through the HTTP layer
	for _, q := range []string{`"`, `%`, `*`, `NEAR(`, `a" OR "b`, `'; DROP TABLE logs; --`} {
		if c := e.do("GET", "/api/logs/search?q="+url.QueryEscape(q), "", e.viewer).StatusCode; c != 200 {
			t.Errorf("q=%q gave %d", q, c)
		}
	}
	if n := len(decode[LogPage](t, e.do("GET", "/api/logs/search?limit=1000", "", e.viewer)).Lines); n != 7 {
		t.Fatalf("table damaged: %d lines", n)
	}
	id := p.Lines[0].ID
	c := decode[struct{ Lines []LogRow }](t, e.do("GET", "/api/logs/context?n=1&id="+strconv.FormatInt(id, 10), "", e.viewer))
	if len(c.Lines) != 3 {
		t.Fatalf("context lines = %d", len(c.Lines))
	}
	if code := e.do("GET", "/api/logs/context?id=99999", "", e.viewer).StatusCode; code != 404 {
		t.Fatalf("context of missing line = %d", code)
	}
	if code := e.do("GET", "/api/logs/context", "", e.viewer).StatusCode; code != 400 {
		t.Fatalf("context without id = %d", code)
	}
	st := decode[LogStats](t, e.do("GET", "/api/logs/stats", "", e.viewer))
	if st.Rows != 7 || len(st.Sources) != 3 || st.RetentionDays != defaultLogRetentionDays {
		t.Fatalf("stats = %+v", st)
	}
}

func TestLogAPIAdminOnlyChanges(t *testing.T) {
	e := newLogAPI(t)
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/logs/retention", `{"days":1,"max_mb":32}`}, {"DELETE", "/api/logs?all=1", ""}} {
		if code := e.do(c.method, c.path, c.body, e.viewer).StatusCode; code != 403 {
			t.Errorf("viewer %s %s = %d", c.method, c.path, code)
		}
	}
	if st := e.ls.Stats(); st.Rows != 7 || st.RetentionDays != defaultLogRetentionDays {
		t.Fatal("a refused request changed something")
	}
	for _, body := range []string{`{"days":0,"max_mb":32}`, `{"days":1,"max_mb":1}`, `{"days":99999,"max_mb":32}`, `nope`} {
		if code := e.do("PUT", "/api/logs/retention", body, e.admin).StatusCode; code != 400 {
			t.Errorf("retention %s = %d", body, code)
		}
	}
	if code := e.do("DELETE", "/api/logs", "", e.admin).StatusCode; code != 400 {
		t.Fatalf("delete without a filter = %d", code)
	}
	r := e.do("DELETE", "/api/logs?server=box2", "", e.admin)
	if got := decode[map[string]int64](t, r); r.StatusCode != 200 || got["deleted"] != 1 {
		t.Fatalf("delete = %d %v", r.StatusCode, got)
	}
	if n := e.ls.Stats().Rows; n != 6 {
		t.Fatalf("rows = %d", n)
	}
	// (the retention change below prunes at once, in the background: the old test lines go)
	if code := e.do("PUT", "/api/logs/retention", `{"days":9,"max_mb":64}`, e.admin).StatusCode; code != 200 {
		t.Fatalf("retention = %d", code)
	}
	if d, mb := e.ls.limits(); d != 9 || mb != 64 {
		t.Fatalf("limits = %d, %d", d, mb)
	}
	var saved logRetention
	if ok, _ := e.api.store.GetSetting(logRetentionKey, &saved); !ok || saved.Days != 9 {
		t.Fatal("retention not saved")
	}
	ls2 := newLogs(t, LogOptions{})
	loadLogRetention(e.api.store, Config{LogRetentionDays: 2}, ls2)
	if d, _ := ls2.limits(); d != 9 {
		t.Fatalf("saved retention not applied at start: %d", d)
	}
	ls3 := newLogs(t, LogOptions{})
	loadLogRetention(newLogAPI(t).api.store, Config{LogRetentionDays: 2, LogMaxMB: 100}, ls3)
	if d, mb := ls3.limits(); d != 2 || mb != 100 {
		t.Fatalf("config.json values not used: %d, %d", d, mb)
	}
	var actions []string
	rows, _ := e.api.store.ListAudit(AuditFilter{Action: "logs.*"})
	for _, a := range rows {
		actions = append(actions, a.Action+":"+a.User)
	}
	if strings.Join(actions, ",") != "logs.retention:aa,logs.delete:aa" {
		t.Fatalf("audit = %v", actions)
	}
}

func TestLogAPIWithoutStoreIs503(t *testing.T) {
	srv, api, _ := newAPI(t)
	z := authz{cookie: mkSession(t, api, mkUser(t, api, "vv", roleViewer))}
	if c := do(t, srv, "GET", "/api/logs/search", "", z).StatusCode; c != 503 {
		t.Fatalf("search without store = %d", c)
	}
}

func TestOnLogsFeedsStoreAndRing(t *testing.T) {
	e := setup(t)
	ls := newLogs(t, LogOptions{})
	e.reg.AttachLogStore(ls)
	e.reg.OnLogs("box1", []common.LogLine{ll("api", "err", "ERROR boom", 5)})
	ls.Flush()
	if got := e.reg.LogsSince("box1", "api", time.UnixMilli(0)); len(got) != 1 {
		t.Fatalf("ring has %d lines", len(got))
	}
	if p := mustSearch(t, ls, LogQuery{Errors: true}); len(p.Lines) != 1 {
		t.Fatalf("store has %d lines", len(p.Lines))
	}
}
