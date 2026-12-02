package hub

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/pprof/profile"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// mkProfile builds a small CPU profile: main -> work -> hot (3 units),
// main -> work -> cold (1), main -> idle (1) and a recursive stack (2).
func mkProfile(t *testing.T) []byte {
	t.Helper()
	p := &profile.Profile{
		SampleType: []*profile.ValueType{{Type: "samples", Unit: "count"}, {Type: "cpu", Unit: "nanoseconds"}},
		PeriodType: &profile.ValueType{Type: "cpu", Unit: "nanoseconds"}, Period: 10_000_000, DurationNanos: 3e9,
	}
	fn := map[string]*profile.Function{}
	loc := map[string]*profile.Location{}
	for i, name := range []string{"main.main", "main.work", "main.hot", "main.cold", "main.idle", "main.rec"} {
		f := &profile.Function{ID: uint64(i + 1), Name: name, Filename: "/app/" + name + ".go"}
		fn[name] = f
		p.Function = append(p.Function, f)
		l := &profile.Location{ID: uint64(i + 1), Line: []profile.Line{{Function: f, Line: int64(10 + i)}}}
		loc[name] = l
		p.Location = append(p.Location, l)
	}
	add := func(v int64, leafFirst ...string) {
		s := &profile.Sample{Value: []int64{v, v * 10_000_000}}
		for _, n := range leafFirst {
			s.Location = append(s.Location, loc[n])
		}
		p.Sample = append(p.Sample, s)
	}
	add(3, "main.hot", "main.work", "main.main")
	add(1, "main.cold", "main.work", "main.main")
	add(1, "main.idle", "main.main")
	add(2, "main.rec", "main.rec", "main.rec", "main.main")
	var buf bytes.Buffer
	if err := p.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// ---- schema ----

func TestMigrationEightAddsProfiles(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+dir+"/hub.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, migrations[:4]); err != nil { // versions 1 to 4, as an older release left it
		t.Fatal(err)
	}
	db.Close()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.Exec(`INSERT INTO profiles(id,ts,server,proc,kind) VALUES('a',1,'s','p','cpu')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=8`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("version 8 recorded %d times: %v", n, err)
	}
}

// ---- conversion ----

func TestBuildProfileView(t *testing.T) {
	v, err := BuildProfileView(mkProfile(t), ProfileMeta{Kind: "cpu"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Sample != "cpu" || v.Unit != "nanoseconds" || v.Total != 70_000_000 || len(v.Samples) != 2 {
		t.Fatalf("view: sample=%s unit=%s total=%d samples=%v", v.Sample, v.Unit, v.Total, v.Samples)
	}
	if v.Flame.Value != v.Total || len(v.Flame.Children) != 1 || v.Flame.Children[0].Name != "main.main" {
		t.Fatalf("flame root: %+v", v.Flame)
	}
	main := v.Flame.Children[0]
	if main.Value != v.Total || main.Children[0].Name != "main.work" || main.Children[0].Value != 40_000_000 {
		t.Fatalf("flame children not sorted by value: %+v", main.Children)
	}
	top := map[string]TopRow{}
	for _, r := range v.Top {
		top[r.Name] = r
	}
	// recursion counts once per sample in cum, and the leaf is flat
	if r := top["main.rec"]; r.Flat != 20_000_000 || r.Cum != 20_000_000 {
		t.Fatalf("recursive function: %+v", r)
	}
	if r := top["main.main"]; r.Flat != 0 || r.Cum != v.Total {
		t.Fatalf("main: %+v", r)
	}
	if v.Top[0].Name != "main.hot" || v.Top[0].Flat != 30_000_000 || v.Top[0].File != "/app/main.hot.go" || v.Top[0].Line == 0 {
		t.Fatalf("first row: %+v", v.Top[0])
	}
	// choosing the other sample type
	v2, err := BuildProfileView(mkProfile(t), ProfileMeta{Kind: "cpu"}, "samples")
	if err != nil || v2.Total != 7 || v2.Unit != "count" {
		t.Fatalf("samples view: %+v %v", v2, err)
	}
	if _, err := BuildProfileView(mkProfile(t), ProfileMeta{Kind: "cpu"}, "nope"); err == nil {
		t.Fatal("unknown sample type accepted")
	}
	if _, err := BuildProfileView([]byte("not a profile"), ProfileMeta{}, ""); err == nil {
		t.Fatal("garbage parsed")
	}
}

func TestBuildProfileViewCutsDeepStacksAndTinyFrames(t *testing.T) {
	p := &profile.Profile{SampleType: []*profile.ValueType{{Type: "cpu", Unit: "nanoseconds"}}}
	f := &profile.Function{ID: 1, Name: "f"}
	p.Function = []*profile.Function{f}
	var locs []*profile.Location
	for i := 0; i < 5000; i++ { // a runaway recursion
		l := &profile.Location{ID: uint64(i + 1), Line: []profile.Line{{Function: f}}}
		locs = append(locs, l)
	}
	p.Location = locs
	p.Sample = []*profile.Sample{{Location: locs, Value: []int64{1_000_000}}}
	var buf bytes.Buffer
	if err := p.Write(&buf); err != nil {
		t.Fatal(err)
	}
	v, err := BuildProfileView(buf.Bytes(), ProfileMeta{Kind: "cpu"}, "")
	if err != nil {
		t.Fatal(err)
	}
	depth := 0
	for n := v.Flame; len(n.Children) > 0; n = n.Children[0] {
		depth++
	}
	if depth != maxTreeDepth {
		t.Fatalf("depth = %d, want %d", depth, maxTreeDepth)
	}
	if v.Top[0].Flat != 1_000_000 {
		t.Fatalf("flat of the real leaf: %+v", v.Top[0])
	}
}

// go tool pprof and the converter must agree on the hottest functions of a
// real CPU profile of the busy test app.
func TestTopAgreesWithGoToolPprof(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "profapp")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, "../daemon/testdata/profapp").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	file := filepath.Join(dir, "cpu.pprof")
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "PROFAPP_DUMP="+file, "PROFAPP_SECONDS=2")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("profapp: %v\n%s", err, out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	v, err := BuildProfileView(data, ProfileMeta{Kind: "cpu"}, "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", "tool", "pprof", "-top", "-nodecount=5", file).CombinedOutput()
	if err != nil {
		t.Fatalf("go tool pprof: %v\n%s", err, out)
	}
	var want []string
	seenHeader := false
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 5 && f[0] == "flat" {
			seenHeader = true
			continue
		}
		if seenHeader && len(f) >= 6 {
			want = append(want, f[5])
		}
	}
	if len(want) == 0 || want[0] != "main.burn" {
		t.Fatalf("go tool pprof top = %v\n%s", want, out)
	}
	if v.Top[0].Name != want[0] {
		t.Fatalf("our top frame %q, go tool pprof says %q\n%s", v.Top[0].Name, want[0], out)
	}
	// the flamegraph reaches main.burn with the same total as the top row
	var find func(n *FlameNode) *FlameNode
	find = func(n *FlameNode) *FlameNode {
		if n.Name == "main.burn" {
			return n
		}
		for _, c := range n.Children {
			if r := find(c); r != nil {
				return r
			}
		}
		return nil
	}
	if n := find(v.Flame); n == nil || n.Value == 0 || n.Value > v.Total {
		t.Fatalf("flamegraph has no main.burn: %+v", n)
	}
}

// ---- storage and retention ----

func newProfiles(t *testing.T) (*Profiles, *Store) {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, err := NewProfiles(st, t.TempDir(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return p, st
}

func saveOne(t *testing.T, p *Profiles, server, proc, kind string) ProfileMeta {
	t.Helper()
	j, err := p.StartJob(ProfileJob{Server: server, Proc: proc, Kind: kind, Seconds: 1, CreatedBy: "me"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := p.Save(j.ID, bytes.NewReader(mkProfile(t)), 99)
	if err != nil {
		t.Fatal(err)
	}
	p.setState(j.ID, "done", "")
	return m
}

func filesIn(p *Profiles) []string {
	es, _ := os.ReadDir(p.dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestSaveStoresGzipAndRejectsGarbage(t *testing.T) {
	p, _ := newProfiles(t)
	m := saveOne(t, p, "box1", "api", "cpu")
	if m.Size == 0 || m.PID != 99 || m.CreatedBy != "me" || m.Kind != "cpu" {
		t.Fatalf("meta: %+v", m)
	}
	raw, err := os.ReadFile(p.path(m.ID))
	if err != nil || len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		t.Fatalf("stored file is not gzip: %v", err)
	}
	if st, _ := os.Stat(p.path(m.ID)); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows has no unix permission bits
		t.Fatalf("file mode %v", st.Mode())
	}
	// an uncompressed pprof is stored as gzip too
	zr, _ := gzip.NewReader(bytes.NewReader(mkProfile(t)))
	plain, _ := io.ReadAll(zr)
	j, _ := p.StartJob(ProfileJob{Server: "box1", Proc: "web", Kind: "heap"})
	m2, err := p.Save(j.ID, bytes.NewReader(plain), 0)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p.path(m2.ID)); len(b) < 2 || b[0] != 0x1f {
		t.Fatal("plain pprof was not gzipped")
	}
	// garbage leaves nothing behind; unknown and finished jobs are refused
	j3, _ := p.StartJob(ProfileJob{Server: "box1", Proc: "other", Kind: "heap"})
	if _, err := p.Save(j3.ID, strings.NewReader("garbage"), 0); err == nil || !strings.Contains(err.Error(), "not a valid pprof") {
		t.Fatalf("garbage: %v", err)
	}
	if _, err := p.Save("0000000000000000", bytes.NewReader(plain), 0); err == nil {
		t.Fatal("unknown job accepted")
	}
	if _, err := p.Save(m.ID, bytes.NewReader(plain), 0); err == nil {
		t.Fatal("finished job accepted a second upload")
	}
	if len(filesIn(p)) != 2 {
		t.Fatalf("files: %v", filesIn(p))
	}
}

func TestSizeCapOnSave(t *testing.T) {
	p, _ := newProfiles(t)
	j, _ := p.StartJob(ProfileJob{Server: "s", Proc: "p", Kind: "heap"})
	big := io.LimitReader(zeroReader{}, MaxProfileUpload+10)
	if _, err := p.Save(j.ID, big, 0); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("over the cap: %v", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestOneJobPerProcess(t *testing.T) {
	p, _ := newProfiles(t)
	j, err := p.StartJob(ProfileJob{Server: "s", Proc: "a", Kind: "cpu"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.StartJob(ProfileJob{Server: "s", Proc: "a", Kind: "heap"}); err != errProfileBusy {
		t.Fatalf("second job: %v", err)
	}
	if _, err := p.StartJob(ProfileJob{Server: "s", Proc: "b", Kind: "heap"}); err != nil {
		t.Fatalf("another process: %v", err)
	}
	if _, err := p.StartJob(ProfileJob{Server: "t", Proc: "a", Kind: "heap"}); err != nil {
		t.Fatalf("another server: %v", err)
	}
	p.setState(j.ID, "failed", "x")
	if _, err := p.StartJob(ProfileJob{Server: "s", Proc: "a", Kind: "heap"}); err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
}

func TestRetentionByCountAndAgeDeletesFiles(t *testing.T) {
	p, st := newProfiles(t)
	p.MaxCount, p.MaxAge = 3, 24*time.Hour
	var ids []string
	for i := 0; i < 5; i++ {
		ids = append(ids, saveOne(t, p, "box1", "api", "heap").ID)
		// spread the timestamps so the order is defined
		st.db.Exec(`UPDATE profiles SET ts=? WHERE id=?`, time.Now().Add(-time.Duration(5-i)*time.Hour).UnixMilli(), ids[i])
	}
	if err := p.Prune(time.Now()); err != nil {
		t.Fatal(err)
	}
	rows, _ := p.List("", "")
	if len(rows) != 3 || len(filesIn(p)) != 3 {
		t.Fatalf("after the count limit: %d rows, files %v", len(rows), filesIn(p))
	}
	for _, old := range ids[:2] { // the two oldest are gone with their files
		if _, err := os.Stat(p.path(old)); !os.IsNotExist(err) {
			t.Fatalf("file of %s still there", old)
		}
		if _, err := p.Get(old); err != sql.ErrNoRows {
			t.Fatalf("row of %s still there: %v", old, err)
		}
	}
	// age: everything older than a day goes, whatever the count
	st.db.Exec(`UPDATE profiles SET ts=? WHERE id=?`, time.Now().Add(-48*time.Hour).UnixMilli(), ids[2])
	if err := p.Prune(time.Now()); err != nil {
		t.Fatal(err)
	}
	if rows, _ := p.List("", ""); len(rows) != 2 || len(filesIn(p)) != 2 {
		t.Fatalf("after the age limit: %d rows, files %v", len(rows), filesIn(p))
	}
	// a file without a row is removed once it is old, a fresh one stays
	orphan, fresh := filepath.Join(p.dir, "deadbeefdeadbeef.pprof.gz"), filepath.Join(p.dir, "cafebabecafebabe.pprof.gz")
	os.WriteFile(orphan, []byte("x"), 0o600)
	os.WriteFile(fresh, []byte("x"), 0o600)
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(orphan, old, old)
	if err := p.Prune(time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("orphan file kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a file that may still be written was removed")
	}
}

func TestSaveAppliesRetention(t *testing.T) {
	p, _ := newProfiles(t)
	p.MaxCount = 2
	for i := 0; i < 4; i++ {
		saveOne(t, p, "box1", fmt.Sprintf("p%d", i), "heap")
	}
	if rows, _ := p.List("", ""); len(rows) != 2 || len(filesIn(p)) != 2 {
		t.Fatalf("%d rows, files %v", len(rows), filesIn(p))
	}
}

func TestDeleteRemovesFileAndRow(t *testing.T) {
	p, _ := newProfiles(t)
	m := saveOne(t, p, "box1", "api", "cpu")
	if err := p.Delete(m.ID); err != nil {
		t.Fatal(err)
	}
	if len(filesIn(p)) != 0 {
		t.Fatalf("files: %v", filesIn(p))
	}
	if err := p.Delete(m.ID); err != sql.ErrNoRows {
		t.Fatalf("second delete: %v", err)
	}
}

// ---- API ----

func newProfileAPI(t *testing.T) (*httptest.Server, *API) {
	t.Helper()
	srv, api, _ := newAPI(t)
	p, err := NewProfiles(api.store, t.TempDir(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	api.profiles = p
	return srv, api
}

// upload sends a profile the way the agent does.
func upload(t *testing.T, srv *httptest.Server, key string, q string, body []byte) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("PUT", srv.URL+"/agent/profiles?"+q, bytes.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Body.Close() })
	return r
}

func TestUploadNeedsTheAgentKey(t *testing.T) {
	srv, api := newProfileAPI(t)
	j, _ := api.profiles.StartJob(ProfileJob{Server: "box1", Proc: "api", Kind: "heap"})
	q := "job=" + j.ID + "&machine=box1&proc=api&kind=heap&pid=5"
	body := mkProfile(t)
	clk := useFakeClock(api.auth) // failed agent keys back off per IP (agentkeys.go): let the clock pass between tries
	for _, key := range []string{"", "wrong", "pm2go_nonsense"} {
		clk.Advance(time.Minute)
		if r := upload(t, srv, key, q, body); r.StatusCode != 401 {
			t.Fatalf("key %q = %d", key, r.StatusCode)
		}
	}
	clk.Advance(time.Minute)
	// a user session is not an agent
	ad := mkSession(t, api, mkUser(t, api, "ad", roleAdmin))
	req, _ := http.NewRequest("PUT", srv.URL+"/agent/profiles?"+q, bytes.NewReader(body))
	req.AddCookie(&http.Cookie{Name: cookieName, Value: ad})
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 401 {
		t.Fatalf("session = %d", r.StatusCode)
	}
	if rows, _ := api.profiles.List("", ""); len(rows) != 0 {
		t.Fatal("a refused upload was stored")
	}
	// with the key: wrong job, wrong machine, wrong process, garbage, then the real one
	for name, qq := range map[string]string{
		"unknown job":   "job=0000000000000000&machine=box1&proc=api&kind=heap",
		"other machine": "job=" + j.ID + "&machine=box2&proc=api&kind=heap",
		"other process": "job=" + j.ID + "&machine=box1&proc=web&kind=heap",
		"other kind":    "job=" + j.ID + "&machine=box1&proc=api&kind=cpu",
	} {
		if r := upload(t, srv, "key", qq, body); r.StatusCode != 404 {
			t.Errorf("%s = %d", name, r.StatusCode)
		}
	}
	if r := upload(t, srv, "key", q, []byte("garbage")); r.StatusCode != 400 {
		t.Fatalf("garbage = %d", r.StatusCode)
	}
	if got, _ := api.profiles.Job(j.ID); got.State != "failed" || !strings.Contains(got.Error, "not a valid pprof") {
		t.Fatalf("job after garbage: %+v", got)
	}
	j2, _ := api.profiles.StartJob(ProfileJob{Server: "box1", Proc: "api", Kind: "heap"})
	if r := upload(t, srv, "key", "job="+j2.ID+"&machine=box1&proc=api&kind=heap&pid=5", body); r.StatusCode != 200 {
		t.Fatalf("good upload = %d %s", r.StatusCode, bodyOf(r))
	}
	if rows, _ := api.profiles.List("", ""); len(rows) != 1 || rows[0].PID != 5 {
		t.Fatalf("rows: %+v", rows)
	}
	if r := upload(t, srv, "key", "job="+j2.ID+"&machine=box1&proc=api&kind=heap", body); r.StatusCode != 409 {
		t.Fatalf("second upload for the same job = %d", r.StatusCode)
	}
}

// profileAgent connects a fake agent that answers "profile" commands by
// uploading a profile over HTTP, as the real agent does.
func profileAgent(t *testing.T, srv *httptest.Server, fail string) *fakeAgent {
	return connectAgent(t, srv, func(c common.Command) (common.CommandResult, bool) {
		if c.Action != "profile" {
			return common.CommandResult{OK: true}, true
		}
		if fail != "" {
			return common.CommandResult{Error: fail}, true
		}
		inst := 0
		if c.Instance != nil {
			inst = *c.Instance
		}
		r := upload(t, srv, "key", fmt.Sprintf("job=%s&machine=box1&proc=%s&kind=%s&seconds=%d&instance=%d&pid=77", c.Job, c.Target, c.Name, c.Count, inst), mkProfile(t))
		if r.StatusCode != 200 {
			return common.CommandResult{Error: "upload: " + bodyOf(r)}, true
		}
		return common.CommandResult{OK: true, Result: json.RawMessage(`{"id":"` + c.Job + `"}`)}, true
	})
}

func snapshotWith(t *testing.T, a *fakeAgent, cpu float64, procs ...string) {
	t.Helper()
	var ps []common.ProcessInfo
	for i, n := range procs {
		for inst := 0; inst < 2; inst++ { // two instances of every app
			ps = append(ps, common.ProcessInfo{ID: i, Name: n, Instance: inst, Status: "online"})
		}
	}
	a.send(t, common.MsgSnapshot, common.Snapshot{TS: time.Now().UnixMilli(), System: common.SystemSample{CPU: cpu}, Processes: ps})
}

func waitJob(t *testing.T, api *API, id string) ProfileJob {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := api.profiles.Job(id); ok && (j.State == "done" || j.State == "failed") {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return ProfileJob{}
}

func startCapture(t *testing.T, srv *httptest.Server, z authz, body string) (ProfileJob, *http.Response) {
	t.Helper()
	r := do(t, srv, "POST", "/api/servers/box1/profile", body, z)
	var j ProfileJob
	if r.StatusCode == 202 {
		if err := json.NewDecoder(r.Body).Decode(&j); err != nil {
			t.Fatal(err)
		}
	}
	return j, r
}

func TestCaptureViewDownloadAndDeleteThroughTheHub(t *testing.T) {
	srv, api := newProfileAPI(t)
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
	agent := profileAgent(t, srv, "")
	waitServer(t, api, "box1")
	snapshotWith(t, agent, 10, "api")
	waitSnapshot(t, api)

	if r := do(t, srv, "POST", "/api/servers/box1/profile", `{"target":"api","kind":"cpu","seconds":2}`, viewer); r.StatusCode != 403 {
		t.Fatalf("viewer captured: %d", r.StatusCode)
	}
	j, r := startCapture(t, srv, op, `{"target":"api","kind":"cpu","seconds":2,"instance":1}`)
	if r.StatusCode != 202 || j.ID == "" || j.State != "running" || j.CreatedBy != "op" {
		t.Fatalf("capture = %d %+v", r.StatusCode, j)
	}
	if done := waitJob(t, api, j.ID); done.State != "done" {
		t.Fatalf("job: %+v", done)
	}
	agent.mu.Lock()
	cmd := agent.cmds[0]
	agent.mu.Unlock()
	if cmd.Action != "profile" || cmd.Target != "api" || cmd.Name != "cpu" || cmd.Count != 2 || cmd.Job != j.ID || cmd.Instance == nil || *cmd.Instance != 1 {
		t.Fatalf("command: %+v", cmd)
	}

	// the job list and the stored list
	var jobs []ProfileJob
	json.NewDecoder(do(t, srv, "GET", "/api/profiles/jobs?server=box1&proc=api", "", viewer).Body).Decode(&jobs)
	if len(jobs) != 1 || jobs[0].State != "done" {
		t.Fatalf("jobs: %+v", jobs)
	}
	var list []ProfileMeta
	json.NewDecoder(do(t, srv, "GET", "/api/profiles?server=box1&proc=api", "", viewer).Body).Decode(&list)
	if len(list) != 1 || list[0].ID != j.ID || list[0].Instance != 1 || list[0].PID != 77 || list[0].Seconds != 2 {
		t.Fatalf("list: %+v", list)
	}
	var none []ProfileMeta
	json.NewDecoder(do(t, srv, "GET", "/api/profiles?server=other", "", viewer).Body).Decode(&none)
	if none == nil || len(none) != 0 {
		t.Fatalf("filter: %#v", none)
	}

	// view
	var view ProfileView
	r = do(t, srv, "GET", "/api/profiles/"+j.ID, "", viewer)
	if err := json.NewDecoder(r.Body).Decode(&view); err != nil || r.StatusCode != 200 || view.Total != 70_000_000 || view.Top[0].Name != "main.hot" || view.Flame == nil {
		t.Fatalf("view = %d %+v %v", r.StatusCode, view.Top, err)
	}
	if r := do(t, srv, "GET", "/api/profiles/"+j.ID+"?sample=nope", "", viewer); r.StatusCode != 400 {
		t.Fatalf("bad sample = %d", r.StatusCode)
	}
	for _, id := range []string{"0000000000000000", "../../etc/passwd", "zz"} {
		if r := do(t, srv, "GET", "/api/profiles/"+id, "", viewer); r.StatusCode != 404 {
			t.Fatalf("id %q = %d", id, r.StatusCode)
		}
	}

	// download: the stored gzip bytes, readable by pprof
	r = do(t, srv, "GET", "/api/profiles/"+j.ID+"/download", "", viewer)
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Disposition"), `attachment; filename="box1-api-cpu-`) || !strings.HasSuffix(r.Header.Get("Content-Disposition"), `.pprof"`) {
		t.Fatalf("download = %d %q", r.StatusCode, r.Header.Get("Content-Disposition"))
	}
	if _, err := profile.Parse(bytes.NewReader(b)); err != nil {
		t.Fatalf("downloaded file does not parse: %v", err)
	}

	// delete is admin only and removes the file
	if r := do(t, srv, "DELETE", "/api/profiles/"+j.ID, "", op); r.StatusCode != 403 {
		t.Fatalf("operator delete = %d", r.StatusCode)
	}
	if r := do(t, srv, "DELETE", "/api/profiles/"+j.ID, "", ad); r.StatusCode != 204 {
		t.Fatalf("admin delete = %d", r.StatusCode)
	}
	if len(filesIn(api.profiles)) != 0 {
		t.Fatalf("file left behind: %v", filesIn(api.profiles))
	}
	if r := do(t, srv, "DELETE", "/api/profiles/"+j.ID, "", ad); r.StatusCode != 404 {
		t.Fatalf("second delete = %d", r.StatusCode)
	}

	// audit: capture, download and delete are recorded, with names and no profile data
	rows, _ := api.store.ListAudit(AuditFilter{Limit: 50})
	got := map[string]AuditEntry{}
	for _, e := range rows {
		got[e.Action] = e
	}
	if e := got["profile.capture"]; e.User != "op" || e.Target != "box1/api" || !strings.Contains(e.Detail, "cpu 2s instance 1") {
		t.Fatalf("capture audit: %+v", e)
	}
	if e := got["profile.download"]; e.User != "v" {
		t.Fatalf("download audit: %+v", e)
	}
	if e := got["profile.delete"]; e.User != "ad" || e.Target != "box1/api" {
		t.Fatalf("delete audit: %+v", e)
	}
}

func waitSnapshot(t *testing.T, api *API) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := api.reg.State("box1"); ok && st.Snapshot != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no snapshot arrived")
}

func TestCaptureRefusals(t *testing.T) {
	srv, api := newProfileAPI(t)
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}

	// offline server
	if _, r := startCapture(t, srv, op, `{"target":"api","kind":"heap"}`); r.StatusCode != 409 || !strings.Contains(bodyOf(r), "offline") {
		t.Fatalf("offline = %d", r.StatusCode)
	}
	hold := make(chan struct{})
	agent := connectAgent(t, srv, func(c common.Command) (common.CommandResult, bool) {
		if c.Action == "profile" {
			<-hold // the capture stays running
		}
		return common.CommandResult{Error: "released"}, true
	})
	defer close(hold)
	waitServer(t, api, "box1")
	snapshotWith(t, agent, 10, "api", "web")
	waitSnapshot(t, api)

	for body, want := range map[string]int{
		`{"kind":"heap"}`:                             400,
		`{"target":"api","kind":"bogus"}`:             400,
		`{"target":"api"}`:                            400,
		`{"target":"api","kind":"cpu","seconds":61}`:  400,
		`{"target":"api","kind":"cpu","seconds":-3}`:  400,
		`{"target":"missing","kind":"heap"}`:          404,
		`{"target":"api","kind":"heap","instance":9}`: 404,
		`nonsense`: 400,
	} {
		if _, r := startCapture(t, srv, op, body); r.StatusCode != want {
			t.Errorf("%s = %d, want %d", body, r.StatusCode, want)
		}
	}

	// one capture at a time per process
	first, r := startCapture(t, srv, op, `{"target":"api","kind":"cpu","seconds":5}`)
	if r.StatusCode != 202 {
		t.Fatalf("first = %d %s", r.StatusCode, bodyOf(r))
	}
	if _, r := startCapture(t, srv, op, `{"target":"api","kind":"heap"}`); r.StatusCode != 409 || !strings.Contains(bodyOf(r), "already running") {
		t.Fatalf("second on the same process = %d", r.StatusCode)
	}
	if _, r := startCapture(t, srv, op, `{"target":"web","kind":"heap"}`); r.StatusCode != 202 {
		t.Fatalf("other process = %d", r.StatusCode)
	}
	_ = first
}

func TestCaptureRefusesWhenTheHostIsBusyUnlessForced(t *testing.T) {
	srv, api := newProfileAPI(t)
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	agent := profileAgent(t, srv, "")
	waitServer(t, api, "box1")
	snapshotWith(t, agent, 97, "api")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if st, _ := api.reg.State("box1"); st.Snapshot != nil && st.Snapshot.System.CPU > 90 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, r := startCapture(t, srv, op, `{"target":"api","kind":"heap"}`); r.StatusCode != 409 || !strings.Contains(bodyOf(r), "force") {
		t.Fatalf("busy host = %d", r.StatusCode)
	}
	j, r := startCapture(t, srv, op, `{"target":"api","kind":"heap","force":true}`)
	if r.StatusCode != 202 {
		t.Fatalf("forced = %d", r.StatusCode)
	}
	if waitJob(t, api, j.ID).State != "done" {
		t.Fatal("forced capture failed")
	}
}

func TestCaptureFailureIsReported(t *testing.T) {
	srv, api := newProfileAPI(t)
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	agent := profileAgent(t, srv, "the app is not connected to pm2go (does it call sdk.Init, and is it running?)")
	waitServer(t, api, "box1")
	snapshotWith(t, agent, 5, "api")
	waitSnapshot(t, api)
	j, _ := startCapture(t, srv, op, `{"target":"api","kind":"heap"}`)
	got := waitJob(t, api, j.ID)
	if got.State != "failed" || !strings.Contains(got.Error, "not connected") || got.Finished == 0 {
		t.Fatalf("job: %+v", got)
	}
	if rows, _ := api.profiles.List("", ""); len(rows) != 0 {
		t.Fatal("a failed capture left a row")
	}
	// a failed process can be captured again at once
	if _, r := startCapture(t, srv, op, `{"target":"api","kind":"heap"}`); r.StatusCode != 202 {
		t.Fatalf("retry = %d", r.StatusCode)
	}
	// the failure is audited
	rows, _ := api.store.ListAudit(AuditFilter{Limit: 50})
	found := false
	for _, e := range rows {
		found = found || e.Action == "profile.failed" && strings.Contains(e.Detail, "not connected")
	}
	if !found {
		t.Fatalf("no profile.failed audit row: %+v", rows)
	}
}

func TestCaptureTimesOutWhenTheAgentNeverAnswers(t *testing.T) {
	old := profileCallSlack
	profileCallSlack = 50 * time.Millisecond
	defer func() { profileCallSlack = old }()
	srv, api := newProfileAPI(t)
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	agent := connectAgent(t, srv, func(common.Command) (common.CommandResult, bool) { return common.CommandResult{}, false })
	waitServer(t, api, "box1")
	snapshotWith(t, agent, 5, "api")
	waitSnapshot(t, api)
	j, _ := startCapture(t, srv, op, `{"target":"api","kind":"heap"}`)
	if got := waitJob(t, api, j.ID); got.State != "failed" || !strings.Contains(got.Error, "timed out") {
		t.Fatalf("job: %+v", got)
	}
}

// Every route of api_profiles.go with the role it needs.
func TestProfileRoleMatrix(t *testing.T) {
	srv, api := newProfileAPI(t)
	sess := map[string]authz{}
	tok := map[string]authz{}
	for _, role := range []string{roleViewer, roleOperator, roleAdmin} {
		u := mkUser(t, api, "u-"+role, role)
		sess[role] = authz{cookie: mkSession(t, api, u)}
		tok[role] = authz{bearer: mkToken(t, api, u.Username, role)}
	}
	matrix := []route{
		{"GET", "/api/profiles", "", roleViewer, false},
		{"GET", "/api/profiles/jobs", "", roleViewer, false},
		{"GET", "/api/profiles/0000000000000000", "", roleViewer, false},
		{"GET", "/api/profiles/0000000000000000/download", "", roleViewer, false},
		{"POST", "/api/servers/box1/profile", `{"target":"x","kind":"heap"}`, roleOperator, false},
		{"DELETE", "/api/profiles/0000000000000000", "", roleAdmin, false},
	}
	for _, rt := range matrix {
		name := rt.method + " " + rt.pattern
		if r := do(t, srv, rt.method, rt.pattern, rt.body, authz{}); r.StatusCode != 401 {
			t.Errorf("%s without credentials = %d", name, r.StatusCode)
		}
		for _, role := range []string{roleViewer, roleOperator, roleAdmin} {
			allowed := roleRank[role] >= roleRank[rt.min]
			for via, z := range map[string]authz{"session": sess[role], "token": tok[role]} {
				code := do(t, srv, rt.method, rt.pattern, rt.body, z).StatusCode
				if allowed && (code == 401 || code == 403) || !allowed && code != 403 {
					t.Errorf("%s as %s via %s = %d (allowed=%v)", name, role, via, code, allowed)
				}
			}
		}
	}
}

// Every route registered in api_profiles.go is covered by the matrix above or is the agent upload.
func TestProfileRoutesAreAllInTheMatrix(t *testing.T) {
	b, err := os.ReadFile("api_profiles.go")
	if err != nil {
		t.Fatal(err)
	}
	n := strings.Count(string(b), "mux.HandleFunc(")
	if n != 7 { // 6 in the matrix and PUT /agent/profiles
		t.Fatalf("api_profiles.go registers %d routes; update TestProfileRoleMatrix", n)
	}
}

func TestProfileRoutesWithoutStorageAnswer503(t *testing.T) {
	srv, api, _ := newAPI(t) // no profile storage
	v := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	if r := do(t, srv, "GET", "/api/profiles", "", v); r.StatusCode != 503 {
		t.Fatalf("= %d", r.StatusCode)
	}
}
