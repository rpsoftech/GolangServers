package hub

import (
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func gitProc(name, rev string) common.ProcessInfo {
	return common.ProcessInfo{Name: name, Status: "online",
		Git: &common.GitInfo{Revision: rev, Branch: "main", Subject: "subject " + rev, Author: "Ada"}}
}

func deployRows(t *testing.T, s *Store) []Deployment {
	t.Helper()
	rows, err := s.db.Query(`SELECT server,name,revision,branch,subject,author,dirty,prev_revision FROM deployments ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		var d Deployment
		var dirty int
		if err := rows.Scan(&d.Server, &d.Name, &d.Revision, &d.Branch, &d.Subject, &d.Author, &dirty, &d.PrevRevision); err != nil {
			t.Fatal(err)
		}
		d.Dirty = dirty == 1
		out = append(out, d)
	}
	return out
}

func snap(procs ...common.ProcessInfo) common.Snapshot {
	return common.Snapshot{TS: time.Now().UnixMilli(), System: common.SystemSample{CPUCount: 2}, Processes: procs}
}

func TestMigrationCreatesDeploymentTables(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tbl := range []string{"deployments", "deploy_baseline"} {
		if _, err := s.db.Exec(`SELECT * FROM ` + tbl + ` LIMIT 1`); err != nil {
			t.Fatalf("table %s: %v", tbl, err)
		}
	}
	if got := versions(t, s.db); got[len(got)-1] != migrations[len(migrations)-1].version {
		t.Fatalf("versions = %v", got)
	}
}

func TestRevisionChangeRecordsOneDeploymentEach(t *testing.T) {
	e := setup(t)
	e.setSnapshot("s1", 1)
	// first sight: baseline only
	e.reg.OnSnapshot("s1", snap(gitProc("api", "aaa1111"), gitProc("web", "w000001")))
	if rows := deployRows(t, e.store); len(rows) != 0 {
		t.Fatalf("first sight recorded %+v", rows)
	}
	// same revision, many snapshots, a second instance of the same app: still nothing
	for i := 0; i < 5; i++ {
		e.reg.OnSnapshot("s1", snap(gitProc("api", "aaa1111"), gitProc("api", "aaa1111"), gitProc("web", "w000001")))
	}
	// dirty flag flips and revision disappears (git gone): not deployments
	dirty := gitProc("api", "aaa1111")
	dirty.Git.Dirty = true
	e.reg.OnSnapshot("s1", snap(dirty, common.ProcessInfo{Name: "web", Status: "online"}))
	if rows := deployRows(t, e.store); len(rows) != 0 {
		t.Fatalf("unchanged revisions recorded %+v", rows)
	}
	// web comes back with its old revision after git was unavailable: still no deployment
	e.reg.OnSnapshot("s1", snap(gitProc("api", "aaa1111"), gitProc("web", "w000001")))
	if rows := deployRows(t, e.store); len(rows) != 0 {
		t.Fatalf("revision returning after a gap recorded %+v", rows)
	}
	e.reg.OnSnapshot("s1", snap(gitProc("api", "bbb2222"), gitProc("web", "w000001")))
	e.reg.OnSnapshot("s1", snap(gitProc("api", "bbb2222"), gitProc("web", "w000001")))
	e.reg.OnSnapshot("s1", snap(gitProc("api", "ccc3333"), gitProc("web", "w000001")))
	rows := deployRows(t, e.store)
	if len(rows) != 2 {
		t.Fatalf("want 2 deployments, got %+v", rows)
	}
	if rows[0].Server != "s1" || rows[0].Name != "api" || rows[0].Revision != "bbb2222" || rows[0].PrevRevision != "aaa1111" ||
		rows[0].Branch != "main" || rows[0].Subject != "subject bbb2222" || rows[0].Author != "Ada" {
		t.Fatalf("first deployment: %+v", rows[0])
	}
	if rows[1].Revision != "ccc3333" || rows[1].PrevRevision != "bbb2222" {
		t.Fatalf("second deployment: %+v", rows[1])
	}
	// the same story is in the events list
	var n int
	if err := e.store.db.QueryRow(`SELECT COUNT(*) FROM events WHERE type='deploy' AND server='s1' AND name='api' AND reason LIKE 'ccc3333 %'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("deploy events: n=%d err=%v", n, err)
	}
}

func TestDeploymentBaselineSurvivesHubRestart(t *testing.T) {
	e := setup(t)
	e.setSnapshot("s1", 1)
	e.reg.OnSnapshot("s1", snap(gitProc("api", "aaa1111")))
	// new registry on the same database = hub restart; the app was deployed while the hub was down
	reg2 := NewRegistry(e.store, NewIssues(e.store))
	reg2.servers["s1"] = &ServerState{Name: "s1"}
	reg2.OnSnapshot("s1", snap(gitProc("api", "bbb2222")))
	rows := deployRows(t, e.store)
	if len(rows) != 1 || rows[0].PrevRevision != "aaa1111" || rows[0].Revision != "bbb2222" {
		t.Fatalf("restart: %+v", rows)
	}
	// and an unchanged revision after another restart records nothing
	reg3 := NewRegistry(e.store, NewIssues(e.store))
	reg3.servers["s1"] = &ServerState{Name: "s1"}
	reg3.OnSnapshot("s1", snap(gitProc("api", "bbb2222")))
	if rows := deployRows(t, e.store); len(rows) != 1 {
		t.Fatalf("unchanged after restart: %+v", rows)
	}
}

func TestSnapshotRemoteCredentialsNeverReachTheAPI(t *testing.T) {
	srv, api, _ := newAPI(t)
	api.reg.mu.Lock()
	api.reg.servers["s1"] = &ServerState{Name: "s1"}
	api.reg.mu.Unlock()
	p := gitProc("api", "aaa1111")
	p.Git.Remote = "https://deploy:ghp_SECRETTOKEN@github.com/org/app.git"
	p.Git.Subject = strings.Repeat("x", 5000)
	api.reg.OnSnapshot("s1", snap(p))
	if p.Git.Remote == "https://github.com/org/app.git" {
		t.Fatal("OnSnapshot modified the caller's data")
	}
	u := mkUser(t, api, "v", roleViewer)
	z := authz{cookie: mkSession(t, api, u)}
	for _, path := range []string{"/api/servers/s1", "/api/servers"} {
		r := do(t, srv, "GET", path, "", z)
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if strings.Contains(string(b), "SECRETTOKEN") || strings.Contains(string(b), "deploy:") {
			t.Fatalf("%s leaks credentials: %s", path, b)
		}
		if path == "/api/servers/s1" && !strings.Contains(string(b), `"remote":"https://github.com/org/app.git"`) {
			t.Fatalf("sanitized remote missing: %s", b)
		}
	}
	if st, _ := api.reg.State("s1"); len(st.Snapshot.Processes[0].Git.Subject) > 300 {
		t.Fatal("subject not limited")
	}
}

func TestDeploymentsAPIFilters(t *testing.T) {
	srv, api, _ := newAPI(t)
	for _, s := range []string{"s1", "s2"} {
		api.reg.mu.Lock()
		api.reg.servers[s] = &ServerState{Name: s}
		api.reg.mu.Unlock()
	}
	// seed rows directly so the timestamps are controlled
	seed := func(ts int64, server, name, rev string) {
		if _, err := api.store.db.Exec(`INSERT INTO deployments(ts,server,name,revision,branch,subject,author,dirty,prev_revision) VALUES(?,?,?,?,?,?,?,?,?)`,
			ts, server, name, rev, "main", "msg "+rev, "Ada", 1, "old"); err != nil {
			t.Fatal(err)
		}
	}
	seed(1000, "s1", "api", "r1")
	seed(2000, "s1", "web", "r2")
	seed(3000, "s2", "api", "r3")
	seed(4000, "s1", "api", "r4")
	z := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	get := func(q url.Values) []Deployment {
		t.Helper()
		r := do(t, srv, "GET", "/api/deployments?"+q.Encode(), "", z)
		defer r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("status %d", r.StatusCode)
		}
		var out []Deployment
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	revs := func(l []Deployment) string {
		var s []string
		for _, d := range l {
			s = append(s, d.Revision)
		}
		return strings.Join(s, ",")
	}
	if got := revs(get(url.Values{})); got != "r4,r3,r2,r1" {
		t.Fatalf("all: %s", got)
	}
	if got := revs(get(url.Values{"server": {"s1"}})); got != "r4,r2,r1" {
		t.Fatalf("server: %s", got)
	}
	if got := revs(get(url.Values{"server": {"s1"}, "name": {"api"}})); got != "r4,r1" {
		t.Fatalf("name: %s", got)
	}
	if got := revs(get(url.Values{"since": {"2000"}})); got != "r4,r3,r2" {
		t.Fatalf("since: %s", got)
	}
	l := get(url.Values{"limit": {"2"}})
	if revs(l) != "r4,r3" || !l[0].Dirty || l[0].PrevRevision != "old" || l[0].Subject != "msg r4" {
		t.Fatalf("limit: %+v", l)
	}
	if got := get(url.Values{"server": {"nobody"}}); got == nil || len(got) != 0 {
		t.Fatalf("empty result must be [] not null: %v", got)
	}
}

func TestDeploymentAlertRule(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "deployed", Enabled: true, Level: "info", Type: TypeDeployment, NotifyResolved: false}); err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 1)
	e.reg.OnSnapshot("s1", snap(gitProc("api", "aaa1111")))
	e.eng.Evaluate()
	if len(e.eng.Active()) != 0 {
		t.Fatalf("baseline raised an alert: %+v", e.eng.Active())
	}
	e.reg.OnSnapshot("s1", snap(gitProc("api", "bbb2222")))
	e.eng.Evaluate() // DurationS 0: pending and firing in one pass
	e.eng.Evaluate()
	act := e.eng.Active()
	if len(act) != 1 || act[0].Level != "info" || act[0].Process != "api" || act[0].Server != "s1" {
		t.Fatalf("active: %+v", act)
	}
	if !strings.Contains(act[0].Detail, "deployed bbb2222 on main: subject bbb2222 (Ada)") {
		t.Fatalf("detail: %q", act[0].Detail)
	}
	msgs := e.tg.wait(t, 1)
	if txt := msgs[0]["text"].(string); !strings.Contains(txt, "deployed bbb2222") || !strings.Contains(txt, "INFO") {
		t.Fatalf("message: %q", txt)
	}
	e.advance(2 * time.Minute) // past the 60 s window
	e.advance(11 * time.Second)
	if len(e.eng.Active()) != 0 {
		t.Fatalf("alert should clear after the window: %+v", e.eng.Active())
	}
	// a rule limited to another process stays quiet
	rules := e.eng.Rules()
	_ = e.eng.DeleteRule(rules[0].ID)
	if _, err := e.eng.AddRule(Rule{Name: "web only", Enabled: true, Level: "info", Type: TypeDeployment, Process: "web"}); err != nil {
		t.Fatal(err)
	}
	e.reg.OnSnapshot("s1", snap(gitProc("api", "ccc3333")))
	e.eng.Evaluate()
	if len(e.eng.Active()) != 0 {
		t.Fatalf("rule for web fired for api: %+v", e.eng.Active())
	}
}

func TestDeploymentRuleValidation(t *testing.T) {
	ok := Rule{Name: "d", Level: "info", Type: TypeDeployment}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.WindowS = -1
	if bad.Validate() == nil {
		t.Fatal("negative window accepted")
	}
}
