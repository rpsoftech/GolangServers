package cli

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestEcosystemSamplesLoad(t *testing.T) {
	for _, tc := range []struct {
		args []string
		file string
	}{{nil, "ecosystem.json"}, {[]string{"--yaml"}, "ecosystem.yaml"}} {
		t.Run(tc.file, func(t *testing.T) {
			t.Chdir(t.TempDir())
			var code int
			o, e := capture(t, func() { code = Main(append([]string{"ecosystem"}, tc.args...)) })
			if code != 0 {
				t.Fatalf("exit %d %q", code, e)
			}
			contains(t, o, "wrote "+tc.file, "pm2go start "+tc.file)
			for _, profile := range []string{"", "production"} {
				apps, warns, err := common.LoadEcosystemWarn(tc.file, profile)
				if err != nil || len(warns) != 0 || len(apps) != 1 {
					t.Fatalf("profile %q: apps=%d warns=%v err=%v", profile, len(apps), warns, err)
				}
				a := apps[0]
				if a.Name != "my-app" || a.Instances != 2 || !a.WaitReady || a.Listen != ":8080" || a.CronRestart == "" || a.MaxRestarts != 10 {
					t.Fatalf("fields: %+v", a)
				}
				want := "development"
				if profile == "production" {
					want = "production"
				}
				if a.Env["NODE_ENV"] != want {
					t.Fatalf("profile %q env: %v", profile, a.Env)
				}
			}
		})
	}
}

func TestEcosystemYAMLIsCommented(t *testing.T) {
	if !strings.Contains(sampleEcosystemYAML, "# restart on a cron schedule") || strings.Contains(sampleEcosystemJSON, "#") {
		t.Fatal("yaml sample must carry comments")
	}
}

func TestEcosystemRefusesOverwriteUnlessForce(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("ecosystem.json", []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	_, e := capture(t, func() { code = Main([]string{"init"}) })
	if code != 1 || !strings.Contains(e, "already exists") || !strings.Contains(e, "--force") {
		t.Fatalf("exit %d %q", code, e)
	}
	if b, _ := os.ReadFile("ecosystem.json"); string(b) != "keep me" {
		t.Fatalf("file was overwritten: %q", b)
	}
	// the yaml name is a different file
	if c, _, e := run(t, "ecosystem", "--yaml"); c != 0 {
		t.Fatalf("yaml next to json: %q", e)
	}
	if c, _, e := run(t, "ecosystem", "--yaml"); c != 1 || !strings.Contains(e, "ecosystem.yaml already exists") {
		t.Fatalf("yaml twice: %d %q", c, e)
	}
	if c, _, e := run(t, "init", "--force"); c != 0 {
		t.Fatalf("force: %q", e)
	}
	if b, _ := os.ReadFile("ecosystem.json"); string(b) != sampleEcosystemJSON {
		t.Fatalf("force did not rewrite the file: %q", b)
	}
	if c, _, _ := run(t, "ecosystem", "extra"); c != 1 {
		t.Fatalf("extra argument: %d", c)
	}
}

// run runs Main and returns the exit code and what it printed.
func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var code int
	o, e := capture(t, func() { code = Main(args) })
	return code, o, e
}

func TestSendSignalSendsParamsAndPrints(t *testing.T) {
	f := useFake(t, func(r common.Request) common.Response {
		return okData([]common.SignalResult{
			{ID: 0, Name: "web", PID: 42, Sent: true, Signal: "SIGUSR1"},
			{ID: 1, Name: "web", Skipped: "not running"},
		})
	})
	c, o, e := run(t, "sendSignal", "SIGUSR1", "web")
	if c != 0 {
		t.Fatalf("%d %q", c, e)
	}
	contains(t, o, "sent SIGUSR1 to web (id 0, pid 42)", "skipped web (id 1): not running")
	var p common.SignalParams
	if f.last().Method != common.MethodSignal || json.Unmarshal(f.last().Params, &p) != nil || p.Target != "web" || p.Signal != "SIGUSR1" {
		t.Fatalf("request: %+v %+v", f.last(), p)
	}
	if c, _, e := run(t, "sendSignal", "USR1"); c != 1 || !strings.Contains(e, "usage:") {
		t.Fatalf("missing target: %d %q", c, e)
	}
	useFake(t, func(common.Request) common.Response { return common.Response{Error: "web is not running"} })
	if c, _, e := run(t, "sendSignal", "HUP", "web"); c != 1 || !strings.Contains(e, "error: web is not running") {
		t.Fatalf("daemon error: %d %q", c, e)
	}
}

func TestResetPrintsTable(t *testing.T) {
	f := useFake(t, func(r common.Request) common.Response { return okData(sampleInfos()) })
	c, o, _ := run(t, "reset", "web")
	if c != 0 {
		t.Fatalf("exit %d", c)
	}
	contains(t, o, "web", "online")
	if got := f.methods(); len(got) != 2 || got[0] != common.MethodReset || got[1] != common.MethodList {
		t.Fatalf("methods %v", got)
	}
	if c, _, e := run(t, "reset"); c != 1 || !strings.Contains(e, "needs one target") {
		t.Fatalf("no target: %d %q", c, e)
	}
}

func TestEnvOutputAndFlag(t *testing.T) {
	f := useFake(t, func(r common.Request) common.Response {
		return okData([]common.EnvResult{
			{ID: 0, Instance: 0, Name: "web", Env: []string{"A=1", "API_TOKEN=********"}},
			{ID: 1, Instance: 1, Name: "web", Env: []string{"A=1"}},
		})
	})
	c, o, e := run(t, "env", "web", "--show-secrets")
	if c != 0 {
		t.Fatalf("%d %q", c, e)
	}
	want := "# web (id 0, instance 0)\nA=1\nAPI_TOKEN=********\n\n# web (id 1, instance 1)\nA=1\n"
	if o != want {
		t.Fatalf("output:\n%q\nwant\n%q", o, want)
	}
	var p common.EnvParams
	_ = json.Unmarshal(f.last().Params, &p)
	if !p.ShowSecrets || p.Target != "web" {
		t.Fatalf("params %+v", p)
	}
	run(t, "env", "web")
	p = common.EnvParams{}
	_ = json.Unmarshal(f.last().Params, &p)
	if p.ShowSecrets {
		t.Fatal("secrets must stay masked by default")
	}
}

func TestPrintEnvSingleProcessHasNoHeader(t *testing.T) {
	var sb strings.Builder
	printEnv(&sb, []common.EnvResult{{Name: "x", Env: []string{"A=1"}}})
	if sb.String() != "A=1\n" {
		t.Fatalf("%q", sb.String())
	}
}

func TestSecretKeys(t *testing.T) {
	for k, want := range map[string]bool{"API_TOKEN": true, "db_password": true, "SECRET": true, "AWS_SECRET_ACCESS_KEY": true, "apikey": true,
		"PATH": false, "HOME": false, "PMGO_NAME": false, "NODE_ENV": false} {
		if common.IsSecretKey(k) != want {
			t.Errorf("IsSecretKey(%q) != %v", k, want)
		}
	}
	if common.MaskEnvLine("X_TOKEN=abc") != "X_TOKEN=********" || common.MaskEnvLine("X=abc=d") != "X=abc=d" || common.MaskEnvLine("noequals") != "noequals" {
		t.Fatal("MaskEnvLine")
	}
}

func TestTriggerParamsAndOutput(t *testing.T) {
	f := useFake(t, func(r common.Request) common.Response { return okData(map[string]any{"pong": true}) })
	c, o, e := run(t, "trigger", "svc", "echo", `{"msg":"hi"}`, "--instance", "1")
	if c != 0 {
		t.Fatalf("%d %q", c, e)
	}
	if o != "{\n  \"pong\": true\n}\n" {
		t.Fatalf("output %q", o)
	}
	var p common.TriggerParams
	if err := json.Unmarshal(f.last().Params, &p); err != nil || p.Target != "svc" || p.Action != "echo" || string(p.Args) != `{"msg":"hi"}` || p.Instance == nil || *p.Instance != 1 {
		t.Fatalf("params %+v %v", p, err)
	}
	run(t, "trigger", "svc", "echo")
	p = common.TriggerParams{}
	_ = json.Unmarshal(f.last().Params, &p)
	if p.Instance != nil || len(p.Args) != 0 {
		t.Fatalf("no args, no instance expected: %+v", p)
	}
	for _, bad := range [][]string{{"trigger", "svc"}, {"trigger", "svc", "a", "not json"}, {"trigger", "svc", "a", "[1]"}, {"trigger", "svc", "a", "null"}} {
		if c, _, e := run(t, bad...); c != 1 || e == "" {
			t.Errorf("%v: %d %q", bad, c, e)
		}
	}
	useFake(t, func(common.Request) common.Response { return common.Response{Error: "unknown action \"x\""} })
	if c, _, e := run(t, "trigger", "svc", "x"); c != 1 || !strings.Contains(e, `error: unknown action "x"`) {
		t.Fatalf("app error: %d %q", c, e)
	}
	useFake(t, func(common.Request) common.Response { return okData(nil) })
	if c, o, _ := run(t, "trigger", "svc", "x"); c != 0 || o != "ok\n" {
		t.Fatalf("empty result: %d %q", c, o)
	}
}

func TestWriteReportHasNoSecrets(t *testing.T) {
	d := reportData{
		Version: versionInfo{Version: "1.2.3", Channel: "stable", Commit: "9f8e7d6", OS: "linux", Arch: "amd64"},
		Kernel:  "6.1.0", GoVer: "go1.26", Home: "/home/u/.pm2go",
		Daemon:   &common.ReportInfo{PID: 99, UptimeMs: 3 * 3600 * 1000},
		Link:     &common.LinkConfig{HubURL: "https://user:pw@hub.example.com:8080/x?token=abc", Key: "SUPERSECRETKEY", Machine: "box"},
		Procs:    []common.ProcessInfo{{ID: 0, Name: "web", Status: "online", Restarts: 2}, {ID: 1, Name: "job", Status: "errored", Unstable: 3}},
		LogLines: []string{"started", `connecting with token=abc123 and "api_key": "xyz"`, "Authorization: Bearer abcdef.ghi", "password: hunter2 done"},
	}
	var sb strings.Builder
	writeReport(&sb, d)
	out := sb.String()
	contains(t, out, "pm2go report", "version:   1.2.3", "channel:   stable", "commit:    9f8e7d6", "os/arch:   linux/amd64", "kernel:    6.1.0",
		"go:        go1.26", "home:      /home/u/.pm2go", "daemon:    pid 99, up 3h", "hub:       https://hub.example.com:8080/x, machine box",
		"processes: 2 (1 online, 1 errored)", "web", "job", "last 4 line(s) of pm2go.log:", "  started")
	for _, leak := range []string{"SUPERSECRETKEY", "user:pw", "token=abc", "abc123", "xyz", "abcdef.ghi", "hunter2"} {
		if strings.Contains(out, leak) {
			t.Errorf("report leaks %q:\n%s", leak, out)
		}
	}
	// no daemon, no link
	sb.Reset()
	writeReport(&sb, reportData{Version: versionInfo{Version: "dev"}, GoVer: "go", Home: "/h"})
	contains(t, sb.String(), "daemon:    not running", "hub:       not linked", "processes: 0", "channel:   none")
}

func TestReportWorksWithoutDaemon(t *testing.T) {
	home := shortHome(t)
	oldDial := dial
	dial = func() (net.Conn, error) { return nil, os.ErrNotExist }
	defer func() { dial = oldDial }()
	if err := os.WriteFile(filepath.Join(home, "pm2go.log"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, o, e := run(t, "report", "--lines", "2")
	if c != 0 {
		t.Fatalf("%d %q", c, e)
	}
	contains(t, o, "daemon:    not running", "last 2 line(s)", "  two", "  three")
	if strings.Contains(o, "  one") {
		t.Fatalf("too many lines:\n%s", o)
	}
}

func TestTailLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	if tailLines(p, 5) != nil {
		t.Fatal("missing file")
	}
	os.WriteFile(p, nil, 0o644)
	if tailLines(p, 5) != nil {
		t.Fatal("empty file")
	}
	var sb strings.Builder
	for i := 0; i < 20000; i++ {
		sb.WriteString("line of text number\n")
	}
	os.WriteFile(p, []byte(sb.String()), 0o644)
	got := tailLines(p, 3)
	if len(got) != 3 || got[2] != "line of text number" {
		t.Fatalf("%q", got)
	}
}

func TestServeConfigAndStartRequest(t *testing.T) {
	cfg := serveConfig("/bin/pm2go", "/srv/site", "127.0.0.1", 9000, true, "")
	if cfg.Name != "static-server-9000" || cfg.Script != "/bin/pm2go" || cfg.Cwd != "/srv/site" ||
		strings.Join(cfg.Args, " ") != "__serve --dir /srv/site --host 127.0.0.1 --port 9000 --spa" {
		t.Fatalf("%+v", cfg)
	}
	if cfg = serveConfig("x", "/d", "0.0.0.0", 80, false, "site"); cfg.Name != "site" || strings.Contains(strings.Join(cfg.Args, " "), "--spa") {
		t.Fatalf("%+v", cfg)
	}

	dir := t.TempDir()
	oldExe := selfExe
	selfExe = func() (string, error) { return "/opt/pm2go", nil }
	defer func() { selfExe = oldExe }()
	f := useFake(t, func(r common.Request) common.Response {
		if r.Method == common.MethodList {
			return okData(sampleInfos())
		}
		return okData(nil)
	})
	c, o, e := run(t, "serve", dir, "9100", "--spa", "--name", "site", "--host", "0.0.0.0")
	if c != 0 {
		t.Fatalf("%d %q", c, e)
	}
	contains(t, o, "on http://0.0.0.0:9100")
	var sp common.StartParams
	for _, r := range f.reqs {
		if r.Method == common.MethodStart {
			_ = json.Unmarshal(r.Params, &sp)
		}
	}
	abs, _ := filepath.Abs(dir)
	if sp.Config.Name != "site" || sp.Config.Script != "/opt/pm2go" || !strings.Contains(strings.Join(sp.Config.Args, " "), "--dir "+abs+" --host 0.0.0.0 --port 9100 --spa") {
		t.Fatalf("start params %+v", sp.Config)
	}
	for _, bad := range [][]string{{"serve"}, {"serve", dir, "0"}, {"serve", dir, "70000"}, {"serve", dir, "x"}, {"serve", filepath.Join(dir, "nope")}, {"serve", dir, "80", "81"}} {
		if c, _, e := run(t, bad...); c != 1 || e == "" {
			t.Errorf("%v: %d %q", bad, c, e)
		}
	}
	// default port and loopback bind
	run(t, "serve", dir)
	for _, r := range f.reqs {
		if r.Method == common.MethodStart {
			_ = json.Unmarshal(r.Params, &sp)
		}
	}
	if !strings.Contains(strings.Join(sp.Config.Args, " "), "--host 127.0.0.1 --port 8080") {
		t.Fatalf("defaults: %+v", sp.Config.Args)
	}
}

// ---- static handler ----

func testSite() fstest.MapFS {
	return fstest.MapFS{
		"index.html":       {Data: []byte("<h1>home</h1>")},
		"app.js":           {Data: []byte("console.log(1)")},
		"sub/page.html":    {Data: []byte("sub page")},
		"sub/index.html":   {Data: []byte("sub index")},
		"empty/keep.txt":   {Data: []byte("x")},
		".env":             {Data: []byte("SECRET=1")},
		".git/config":      {Data: []byte("[core]")},
		"sub/.hidden":      {Data: []byte("h")},
		".well-known/test": {Data: []byte("wk")},
	}
}

func get(t *testing.T, h http.Handler, method, target string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, "http://x/", nil)
	req.URL.Path = target
	req.RequestURI = target
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, string(b)
}

func TestStaticHandler(t *testing.T) {
	h := staticHandler(testSite(), false)
	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/", 200, "<h1>home</h1>"},
		{"/index.html", 200, "<h1>home</h1>"},
		{"/app.js", 200, "console.log(1)"},
		{"/sub/", 200, "sub index"},
		{"/sub/page.html", 200, "sub page"},
		{"/missing", 404, ""},
		{"/empty/", 404, ""}, // no listing
		{"/.env", 404, ""},
		{"/.git/config", 404, ""},
		{"/sub/.hidden", 404, ""},
		{"/.well-known/test", 200, "wk"},
		{"/../app.js", 400, ""},
		{"/sub/../app.js", 400, ""},
		{"/..", 400, ""},
		{"/sub/%2e%2e/app.js", 404, ""}, // a literal "%2e%2e" file name after one decode: not found
		{"/a\\..\\app.js", 400, ""},
		{"/app.js\x00", 400, ""},
	} {
		code, body := get(t, h, "GET", tc.path)
		if code != tc.code || (tc.body != "" && !strings.Contains(body, tc.body)) {
			t.Errorf("%q: %d %q, want %d %q", tc.path, code, body, tc.code, tc.body)
		}
	}
	if code, _ := get(t, h, "POST", "/"); code != 405 {
		t.Errorf("POST: %d", code)
	}
	if code, body := get(t, h, "HEAD", "/app.js"); code != 200 || body != "" {
		t.Errorf("HEAD: %d %q", code, body)
	}
	if code, _ := get(t, h, "GET", "/sub"); code != 301 {
		t.Errorf("directory without slash: %d", code)
	}
}

func TestStaticHandlerSPAFallback(t *testing.T) {
	h := staticHandler(testSite(), true)
	for _, p := range []string{"/", "/deep/route", "/sub/unknown", "/empty/"} {
		if code, body := get(t, h, "GET", p); code != 200 || !strings.Contains(body, "<h1>home</h1>") {
			t.Errorf("%q: %d %q", p, code, body)
		}
	}
	if code, body := get(t, h, "GET", "/app.js"); code != 200 || body != "console.log(1)" {
		t.Errorf("real file: %d %q", code, body)
	}
	for _, p := range []string{"/.env", "/../x"} {
		if code, _ := get(t, h, "GET", p); code != 404 && code != 400 {
			t.Errorf("%q must stay refused with spa: %d", p, code)
		}
	}
	// no index.html at all: the fallback is a 404
	if code, _ := get(t, staticHandler(fstest.MapFS{"a.txt": {Data: []byte("a")}}, true), "GET", "/nope"); code != 404 {
		t.Errorf("spa without index: %d", code)
	}
}

// TestServeDirOverHTTP serves a real directory on a real listener, including a
// symlink that points out of the directory.
func TestServeDirOverHTTP(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o644)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>real</h1>"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("aaa"), 0o644)
	linkErr := os.Symlink(outside, filepath.Join(dir, "escape"))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveDir(ctx, ln, dir, true) }()
	base := "http://" + ln.Addr().String()
	read := func(p string) (int, string) {
		resp, err := http.Get(base + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if c, b := read("/a.txt"); c != 200 || b != "aaa" {
		t.Fatalf("a.txt: %d %q", c, b)
	}
	if c, b := read("/some/route"); c != 200 || !strings.Contains(b, "real") {
		t.Fatalf("spa: %d %q", c, b)
	}
	if linkErr == nil {
		// the symlink points out of the root: it must not leak, the spa fallback answers instead
		if c, b := read("/escape/secret.txt"); strings.Contains(b, "outside") {
			t.Fatalf("symlink escape served: %d %q", c, b)
		}
	}
	// traversal on the wire: raw requests keep ".." and encoded forms intact
	for _, p := range []string{"/../../etc/passwd", "/%2e%2e/%2e%2e/etc/passwd", "/..%2f..%2fetc/passwd", "/%2e%2e%2f", "/..;/x"} {
		c, b := rawGet(t, ln.Addr().String(), p)
		if strings.Contains(b, "root:") || strings.Contains(b, "outside") {
			t.Errorf("%q leaked: %d %q", p, c, b)
		}
		if c == 200 && !strings.Contains(b, "real") {
			t.Errorf("%q answered 200 with %q", p, b)
		}
	}
	for _, p := range []string{"/../../etc/passwd", "/%2e%2e/%2e%2e/etc/passwd"} {
		if c, _ := rawGet(t, ln.Addr().String(), p); c != 400 && c != 404 {
			t.Errorf("%q: status %d, want a refusal", p, c)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// rawGet sends a request line as written (no client side cleaning).
func rawGet(t *testing.T, addr, target string) (int, string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "GET "+target+" HTTP/1.0\r\nHost: x\r\n\r\n")
	b, _ := io.ReadAll(conn)
	resp := string(b)
	code := 0
	if len(resp) >= 12 {
		for _, ch := range resp[9:12] {
			code = code*10 + int(ch-'0')
		}
	}
	return code, resp
}
