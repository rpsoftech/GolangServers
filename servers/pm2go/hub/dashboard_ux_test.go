package hub

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// ---- CSV helpers ----

func TestCSVTextGuardsFormulas(t *testing.T) {
	cases := map[string]string{
		"":          "",
		"plain":     "plain",
		"=1+1":      "'=1+1",
		"+cmd":      "'+cmd",
		"-2":        "'-2",
		"@SUM(A1)":  "'@SUM(A1)",
		"\tx":       "'\tx",
		"\rx":       "'\rx",
		"a=b":       "a=b",
		" =1":       " =1",
		"é=1":       "é=1",
		"-":         "'-",
		"==HYPER()": "'==HYPER()",
	}
	for in, want := range cases {
		if got := csvText(in); got != want {
			t.Errorf("csvText(%q) = %q, want %q", in, got, want)
		}
	}
}

// The golden output of the stream: RFC 4180 quoting, CRLF, unicode kept, formulas defused, numbers untouched.
func TestCSVStreamGolden(t *testing.T) {
	rec := httptest.NewRecorder()
	s := newCSVStream(rec, "golden", "a", "b", "c")
	s.row(csvText(`say "hi"`), csvText("one, two"), csvText("line1\nline2"))
	s.row(csvText("=HYPERLINK(\"http://x\")"), csvText("日本語 ü ✓"), csvFloat(-1.5))
	s.row(csvText("@x"), csvText("+1"), csvText("-1"))
	s.row("", csvInt(-3), csvBool(true))
	if err := s.done(); err != nil {
		t.Fatal(err)
	}
	want := "a,b,c\r\n" +
		"\"say \"\"hi\"\"\",\"one, two\",\"line1\r\nline2\"\r\n" + // embedded newlines become CRLF
		"\"'=HYPERLINK(\"\"http://x\"\")\",日本語 ü ✓,-1.5\r\n" +
		"'@x,'+1,'-1\r\n" +
		",-3,true\r\n"
	if got := rec.Body.String(); got != want {
		t.Fatalf("csv body\n got: %q\nwant: %q", got, want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("content type %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="golden.csv"` {
		t.Errorf("content disposition %q", cd)
	}
	// and a reader gets the cells back
	recs, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil || len(recs) != 5 || recs[1][0] != `say "hi"` || recs[1][2] != "line1\nline2" {
		t.Fatalf("round trip: %v %q", err, recs)
	}
}

func get(t *testing.T, srv *httptest.Server, path string, z authz) (int, string, http.Header) {
	t.Helper()
	r := do(t, srv, "GET", path, "", z)
	return r.StatusCode, bodyOf(r), r.Header
}

func adminAuthz(t *testing.T, api *API) authz {
	return authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
}

func TestCSVExportsEndToEnd(t *testing.T) {
	srv, api, _ := newAPI(t)
	z := adminAuthz(t, api)
	now := time.Now().UnixMilli()
	api.store.Audit(AuditEntry{TS: now, User: "=evil", IP: "1.2.3.4", Action: "x.y", Target: `t"1`, Detail: "a,b\nc", Success: false})
	api.store.Audit(AuditEntry{TS: now, User: "bob", IP: "1.2.3.5", Action: "x.z", Target: "-t", Detail: "日本", Success: true})
	if _, err := api.store.db.Exec(`INSERT INTO deployments(ts,server,name,revision,branch,subject,author,dirty,prev_revision) VALUES(?,?,?,?,?,?,?,?,?)`,
		now, "web1", "api", "abc1234", "main", "=cmd|' /C calc'!A0", "Ann, \"A\"", 1, "000"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.store.db.Exec(`INSERT INTO alert_history(ts,rule_id,rule_name,level,server,proc,state,message,value) VALUES(?,?,?,?,?,?,?,?,?)`,
		now, 1, "CPU, high", "critical", "web1", "api", "firing", "cpu = 99%", 99.5); err != nil {
		t.Fatal(err)
	}

	code, body, hd := get(t, srv, "/api/audit?format=csv&user=bob", z)
	if code != 200 || !strings.HasPrefix(hd.Get("Content-Type"), "text/csv") {
		t.Fatalf("audit csv: %d %v", code, hd)
	}
	rows := readCSV(t, body)
	if len(rows) != 2 || rows[1][1] != "bob" || rows[1][4] != "'-t" || rows[1][5] != "日本" || rows[1][6] != "true" {
		t.Fatalf("audit filter user=bob: %q", rows)
	}
	_, body, _ = get(t, srv, "/api/audit?format=csv&failed=1", z)
	rows = readCSV(t, body)
	if len(rows) != 2 || rows[1][1] != "'=evil" || rows[1][4] != `t"1` || rows[1][5] != "a,b\nc" {
		t.Fatalf("audit failed filter: %q", rows)
	}

	_, body, _ = get(t, srv, "/api/deployments?format=csv&server=web1", z)
	rows = readCSV(t, body)
	if len(rows) != 2 || rows[1][1] != "web1" || rows[1][6] != "'=cmd|' /C calc'!A0" || rows[1][7] != `Ann, "A"` || rows[1][8] != "true" {
		t.Fatalf("deployments csv: %q", rows)
	}
	_, body, _ = get(t, srv, "/api/deployments?format=csv&server=nope", z)
	if rows = readCSV(t, body); len(rows) != 1 {
		t.Fatalf("deployments filter should leave only the header: %q", rows)
	}

	_, body, _ = get(t, srv, "/api/alerts/history?format=csv", z)
	rows = readCSV(t, body)
	if len(rows) != 2 || rows[1][3] != "CPU, high" || rows[1][7] != "99.5" || rows[1][1] != "firing" {
		t.Fatalf("history csv: %q", rows)
	}
}

func readCSV(t *testing.T, body string) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("not valid csv: %v\n%s", err, body)
	}
	return rows
}

func TestCSVIssuesAndMetrics(t *testing.T) {
	srv, api, _ := newAPI(t)
	z := adminAuthz(t, api)
	api.reg.Attach(nil, common.Hello{Machine: "web1", Hostname: "h"})
	api.reg.Issues.Observe("web1", "api", "ERROR boom, \"quoted\" =x", time.Now().UnixMilli())
	_, body, _ := get(t, srv, "/api/issues?format=csv", z)
	rows := readCSV(t, body)
	if len(rows) != 2 || rows[1][2] != "web1" || !strings.Contains(rows[1][7], `"quoted"`) {
		t.Fatalf("issues csv: %q", rows)
	}
	_, body, _ = get(t, srv, "/api/issues?format=csv&status=resolved", z)
	if rows = readCSV(t, body); len(rows) != 1 {
		t.Fatalf("status filter: %q", rows)
	}

	ts := time.Now().UnixMilli()
	if _, err := api.store.db.Exec(`INSERT INTO sys_metrics(server,ts,cpu,mem_pct,load1,disk_pct,rx,tx) VALUES(?,?,?,?,?,?,?,?)`, "web1", ts, 12.5, 40, 0.5, 70, 100, 200); err != nil {
		t.Fatal(err)
	}
	if _, err := api.store.db.Exec(`INSERT INTO proc_metrics(server,name,inst,ts,cpu,mem,restarts,status) VALUES(?,?,?,?,?,?,?,?)`, "web1", "api", 0, ts, 3, 1024, 2, "online"); err != nil {
		t.Fatal(err)
	}
	_, body, _ = get(t, srv, "/api/servers/web1/metrics?format=csv&range=15m", z)
	rows = readCSV(t, body)
	if len(rows) != 2 || rows[0][1] != "cpu_percent" || rows[1][1] != "12.5" {
		t.Fatalf("metrics csv: %q", rows)
	}
	_, body, _ = get(t, srv, "/api/servers/web1/metrics?format=csv&series=procs", z)
	rows = readCSV(t, body)
	if len(rows) != 2 || rows[1][1] != "api" || rows[1][3] != "1024" {
		t.Fatalf("process metrics csv: %q", rows)
	}
}

// A big export streams in pages and honours ?limit=.
func TestCSVAuditStreamsLargeExport(t *testing.T) {
	srv, api, _ := newAPI(t)
	z := adminAuthz(t, api)
	tx, err := api.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	const n = 2300
	for i := 0; i < n; i++ {
		if _, err := tx.Exec(`INSERT INTO audit(ts,user,ip,action,target,detail,success) VALUES(?,?,?,?,?,?,1)`, 1000+i, "u", "ip", "bulk", fmt.Sprint(i), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_, body, _ := get(t, srv, "/api/audit?format=csv&action=bulk", z)
	rows := readCSV(t, body)
	if len(rows) != n+1 {
		t.Fatalf("rows = %d, want %d", len(rows), n+1)
	}
	if rows[1][4] != fmt.Sprint(n-1) || rows[n][4] != "0" {
		t.Fatalf("order: first %q last %q", rows[1][4], rows[n][4])
	}
	_, body, _ = get(t, srv, "/api/audit?format=csv&action=bulk&limit=700", z)
	if rows = readCSV(t, body); len(rows) != 701 {
		t.Fatalf("limit rows = %d", len(rows))
	}
}

// The JSON routes keep working when format is not csv.
func TestJSONRoutesUnchangedWithoutFormat(t *testing.T) {
	srv, api, _ := newAPI(t)
	z := adminAuthz(t, api)
	for _, p := range []string{"/api/deployments", "/api/issues", "/api/alerts/history", "/api/audit", "/api/deployments?format=json"} {
		code, body, hd := get(t, srv, p, z)
		if code != 200 || !strings.HasPrefix(hd.Get("Content-Type"), "application/json") || !json.Valid([]byte(body)) {
			t.Errorf("%s: %d %q %s", p, code, hd.Get("Content-Type"), body)
		}
	}
}

// ---- tags and groups ----

func TestNormalizeLabels(t *testing.T) {
	g, tags, bad := normalizeLabels("  EU West ", []string{"Prod", "eu", "prod", " db ", ""})
	if bad != "" || g != "EU West" || strings.Join(tags, ",") != "db,eu,prod" {
		t.Fatalf("got %q %v %q", g, tags, bad)
	}
	for _, in := range [][]string{{"has space"}, {"<script>"}, {"-start"}, {strings.Repeat("a", 33)}, {"a,b"}} {
		if _, _, bad := normalizeLabels("", in); bad == "" {
			t.Errorf("tags %v accepted", in)
		}
	}
	many := make([]string, 13)
	for i := range many {
		many[i] = fmt.Sprint("t", i)
	}
	if _, _, bad := normalizeLabels("", many); bad == "" {
		t.Error("13 tags accepted")
	}
	if _, _, bad := normalizeLabels("a,b", nil); bad == "" {
		t.Error("comma in group accepted")
	}
	if _, _, bad := normalizeLabels(strings.Repeat("g", 41), nil); bad == "" {
		t.Error("long group accepted")
	}
}

func TestTagsCRUDRolesAndPersistence(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(st, NewIssues(st))
	reg.Attach(nil, common.Hello{Machine: "web1", Hostname: "h"})
	e := setup(t)
	cfg := Config{AdminPassword: "pw", AgentKey: "key", SessionSecret: "secret", RetentionDays: 1}
	au, err := newAuth(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	api := &API{cfg: cfg, auth: au, store: st, reg: reg, engine: e.eng, notif: e.notif}
	srv := httptest.NewServer(api.Handler())
	defer srv.Close()
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "o", roleOperator))}

	if r := do(t, srv, "PUT", "/api/servers/web1/tags", `{"group":"EU","tags":["Prod","db"]}`, viewer); r.StatusCode != 403 {
		t.Fatalf("viewer put = %d", r.StatusCode)
	}
	if r := do(t, srv, "PUT", "/api/servers/ghost/tags", `{"tags":["a"]}`, op); r.StatusCode != 404 {
		t.Fatalf("unknown server = %d", r.StatusCode)
	}
	if r := do(t, srv, "PUT", "/api/servers/web1/tags", `{"tags":["bad tag"]}`, op); r.StatusCode != 400 {
		t.Fatalf("bad tag = %d", r.StatusCode)
	}
	r := do(t, srv, "PUT", "/api/servers/web1/tags", `{"group":"EU","tags":["Prod","db"]}`, op)
	if r.StatusCode != 200 {
		t.Fatalf("operator put = %d %s", r.StatusCode, bodyOf(r))
	}
	var list []ServerLabels
	if err := json.Unmarshal([]byte(bodyOf(do(t, srv, "GET", "/api/tags", "", viewer))), &list); err != nil || len(list) != 1 ||
		list[0].Server != "web1" || list[0].Group != "EU" || strings.Join(list[0].Tags, ",") != "db,prod" {
		t.Fatalf("list: %v %+v", err, list)
	}
	if es, _ := st.ListAudit(AuditFilter{Action: "server.tags"}); len(es) != 1 || es[0].User != "o" {
		t.Fatalf("audit: %+v", es)
	}

	// survives a restart of the store
	srv.Close()
	st.Close()
	st2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	got, err := st2.ListLabels()
	if err != nil || len(got) != 1 || got[0].Group != "EU" || len(got[0].Tags) != 2 {
		t.Fatalf("after restart: %v %+v", err, got)
	}
	if err := st2.SetLabels("web1", "", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = st2.ListLabels(); len(got) != 0 {
		t.Fatalf("clear left %+v", got)
	}
}

func TestMigration13Registered(t *testing.T) {
	found := false
	for _, m := range migrations {
		if m.version == 13 {
			found = strings.Contains(m.sql, "server_labels")
		}
	}
	if !found {
		t.Fatal("migration 13 (server_labels) missing")
	}
}
