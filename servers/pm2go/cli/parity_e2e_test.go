//go:build !windows

package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

// startParityDaemon runs a real daemon in-process under a short PMGO_HOME.
func startParityDaemon(t *testing.T) {
	t.Helper()
	shortHome(t)
	oldSpawn := spawn
	spawn = func() error { t.Error("daemon must already run"); return nil }
	t.Cleanup(func() { spawn = oldSpawn })
	exited := make(chan struct{})
	go func() { _ = daemon.Run(daemon.Options{}); close(exited) }()
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if c, err := defaultDial(); err == nil {
			c.Close()
			break
		}
		if time.Now().After(end) {
			t.Fatal("daemon did not start")
		}
	}
	t.Cleanup(func() {
		Main([]string{"kill"})
		select {
		case <-exited:
		case <-time.After(60 * time.Second):
		}
	})
}

func parityInfos(t *testing.T) map[string]common.ProcessInfo {
	t.Helper()
	var infos []common.ProcessInfo
	if err := call(common.MethodList, nil, &infos); err != nil {
		t.Fatal(err)
	}
	m := map[string]common.ProcessInfo{}
	for _, i := range infos {
		m[fmt.Sprintf("%s/%d", i.Name, i.Instance)] = i
	}
	return m
}

// waitTrue polls cond; the limit only bounds a broken test (CI is slow).
func waitTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestParityResetSignalEnv(t *testing.T) {
	startParityDaemon(t)
	dir := t.TempDir()
	hit := filepath.Join(dir, "hit")

	// a crash loop that ends errored, then reset
	if c, _, e := run(t, "start", "sh", "--name", "crash", "--max-restarts", "2", "--", "-c", "exit 3"); c != 0 {
		t.Fatalf("start crash: %q", e)
	}
	waitTrue(t, "crash errored", func() bool {
		i := parityInfos(t)["crash/0"]
		return i.Status == common.StatusErrored && i.Unstable == 2
	})
	c, o, e := run(t, "reset", "crash")
	if c != 0 {
		t.Fatalf("reset: %q", e)
	}
	contains(t, o, "crash")
	if i := parityInfos(t)["crash/0"]; i.Restarts != 0 || i.Unstable != 0 {
		t.Fatalf("counters after reset: %+v", i)
	}
	if c, _, e := run(t, "reset", "nope"); c != 1 || !strings.Contains(e, "not found") {
		t.Fatalf("reset unknown: %d %q", c, e)
	}
	if c, _, _ := run(t, "reset", "all"); c != 0 {
		t.Fatalf("reset all: %d", c)
	}

	// a shell that traps USR1, with a secret in its environment
	script := `trap 'echo usr1 >> ` + hit + `' USR1; echo ready; while :; do sleep 0.05; done`
	if c, _, e := run(t, "start", "sh", "--name", "sig", "--namespace", "grp", "--env", "API_TOKEN=tok-123", "--env", "PLAIN=visible", "--", "-c", script); c != 0 {
		t.Fatalf("start sig: %q", e)
	}
	waitTrue(t, "trap installed", func() bool {
		i := parityInfos(t)["sig/0"]
		b, _ := os.ReadFile(i.OutLog)
		return i.Status == common.StatusOnline && strings.Contains(string(b), "ready")
	})
	pid := parityInfos(t)["sig/0"].PID

	// by name, by id, by namespace
	for n, target := range []string{"sig", "grp", fmt.Sprint(parityInfos(t)["sig/0"].ID)} {
		c, o, e := run(t, "sendSignal", "SIGUSR1", target)
		if c != 0 {
			t.Fatalf("sendSignal %s: %q", target, e)
		}
		contains(t, o, fmt.Sprintf("sent SIGUSR1 to sig (id %d, pid %d)", parityInfos(t)["sig/0"].ID, pid))
		waitTrue(t, "signal delivered", func() bool {
			b, _ := os.ReadFile(hit)
			return strings.Count(string(b), "usr1") >= n+1
		})
	}
	if c, o, _ := run(t, "sendSignal", "12", "sig"); c != 0 || !strings.Contains(o, "SIGUSR2") && !strings.Contains(o, "signal 12") {
		t.Fatalf("number: %d %q", c, o)
	}
	if c, _, e := run(t, "sendSignal", "SEGV", "sig"); c != 1 || !strings.Contains(e, "not allowed") {
		t.Fatalf("bad signal: %d %q", c, e)
	}
	if c, _, e := run(t, "sendSignal", "0", "sig"); c != 1 || !strings.Contains(e, "not allowed") {
		t.Fatalf("signal 0: %d %q", c, e)
	}
	if c, _, e := run(t, "sendSignal", "HUP", "ghost"); c != 1 || !strings.Contains(e, "not found") {
		t.Fatalf("unknown target: %d %q", c, e)
	}

	// env: masked by default
	c, o, e = run(t, "env", "sig")
	if c != 0 {
		t.Fatalf("env: %q", e)
	}
	contains(t, o, "API_TOKEN=********", "PLAIN=visible", "PMGO_NAME=sig", "PMGO_NAMESPACE=grp")
	if strings.Contains(o, "tok-123") {
		t.Fatalf("secret leaked:\n%s", o)
	}
	if _, o, _ = run(t, "env", "grp", "--show-secrets"); !strings.Contains(o, "API_TOKEN=tok-123") {
		t.Fatalf("show secrets:\n%s", o)
	}
	if c, _, e := run(t, "env", "ghost"); c != 1 || !strings.Contains(e, "not found") {
		t.Fatalf("env unknown: %d %q", c, e)
	}
	// "all" prints a header per process
	if _, o, _ = run(t, "env", "all"); !strings.Contains(o, "# crash (id") || !strings.Contains(o, "# sig (id") {
		t.Fatalf("env all:\n%s", o)
	}

	// stopped: clear error, and "all" skips it
	run(t, "stop", "sig")
	if c, _, e := run(t, "sendSignal", "USR1", "sig"); c != 1 || !strings.Contains(e, "sig is not running") {
		t.Fatalf("stopped: %d %q", c, e)
	}
	if c, _, e := run(t, "sendSignal", "USR1", "all"); c != 1 || !strings.Contains(e, "no process matching") {
		t.Fatalf("all stopped: %d %q", c, e)
	}
}

var (
	binOnce sync.Once
	binDir  string
	binErr  error
)

// buildTestBinaries compiles pm2go itself and the SDK helper app once.
func buildTestBinaries(t *testing.T) (pm2go, sdkapp string) {
	t.Helper()
	binOnce.Do(func() {
		binDir, binErr = os.MkdirTemp("", "pgbin")
		if binErr != nil {
			return
		}
		for out, pkg := range map[string]string{"pm2go": "..", "sdkapp": "../daemon/testdata/sdkapp"} {
			if b, err := exec.Command("go", "build", "-o", filepath.Join(binDir, out), pkg).CombinedOutput(); err != nil {
				binErr = fmt.Errorf("build %s: %v\n%s", pkg, err, b)
				return
			}
		}
	})
	if binErr != nil {
		t.Fatal(binErr)
	}
	return filepath.Join(binDir, "pm2go"), filepath.Join(binDir, "sdkapp")
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestParityServeManagedApp(t *testing.T) {
	startParityDaemon(t)
	exe, _ := buildTestBinaries(t)
	oldExe := selfExe
	selfExe = func() (string, error) { return exe, nil }
	t.Cleanup(func() { selfExe = oldExe })

	site := t.TempDir()
	os.WriteFile(filepath.Join(site, "index.html"), []byte("<h1>spa root</h1>"), 0o644)
	os.WriteFile(filepath.Join(site, "hello.txt"), []byte("hello"), 0o644)
	os.WriteFile(filepath.Join(site, ".secret"), []byte("hidden"), 0o644)
	port := freePort(t)

	c, o, e := run(t, "serve", site, fmt.Sprint(port), "--spa", "--name", "site")
	if c != 0 {
		t.Fatalf("serve: %d %q %q", c, o, e)
	}
	contains(t, o, fmt.Sprintf("http://127.0.0.1:%d", port), "site")
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	var body string
	waitTrue(t, "static server answers", func() bool {
		resp, err := http.Get(base + "/hello.txt")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		body = string(b)
		return resp.StatusCode == 200
	})
	if body != "hello" {
		t.Fatalf("hello.txt: %q", body)
	}
	get := func(p string) (int, string) {
		resp, err := http.Get(base + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := get("/deep/link"); code != 200 || !strings.Contains(b, "spa root") {
		t.Fatalf("spa fallback: %d %q", code, b)
	}
	if code, b := get("/.secret"); code != 404 || strings.Contains(b, "hidden") {
		t.Fatalf("dotfile: %d %q", code, b)
	}
	if code, _ := rawGet(t, fmt.Sprintf("127.0.0.1:%d", port), "/../../etc/passwd"); code != 400 && code != 404 {
		t.Fatalf("traversal: %d", code)
	}
	// it is a normal managed process
	if _, o, _ = run(t, "ls"); !strings.Contains(o, "site") || !strings.Contains(o, "online") {
		t.Fatalf("ls:\n%s", o)
	}
	if i := parityInfos(t)["site/0"]; i.Config.Script != exe || !strings.Contains(strings.Join(i.Config.Args, " "), "__serve") {
		t.Fatalf("config %+v", i.Config)
	}
	run(t, "restart", "site")
	waitTrue(t, "server back after restart", func() bool {
		resp, err := http.Get(base + "/hello.txt")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
	if c, _, _ := run(t, "delete", "site"); c != 0 {
		t.Fatal("delete")
	}
	waitTrue(t, "port released", func() bool {
		_, err := http.Get(base + "/hello.txt")
		return err != nil
	})
}

func TestParityTriggerSDKAction(t *testing.T) {
	startParityDaemon(t)
	_, sdkapp := buildTestBinaries(t)
	if c, _, e := run(t, "start", sdkapp, "--name", "svc", "--instances", "2"); c != 0 {
		t.Fatalf("start: %q", e)
	}
	var out string
	waitTrue(t, "the app registered its actions", func() bool {
		c, o, _ := run(t, "trigger", "svc", "echo", `{"msg":"hi"}`)
		out = o
		return c == 0
	})
	var res struct {
		Args map[string]any `json:"args"`
		PID  int            `json:"pid"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Args["msg"] != "hi" || res.PID == 0 {
		t.Fatalf("result %q: %v", out, err)
	}
	// the second instance can be picked
	waitTrue(t, "instance 1 connected", func() bool {
		c, o, _ := run(t, "trigger", "svc", "echo", "--instance", "1")
		if c != 0 {
			return false
		}
		var r struct {
			Instance string `json:"instance"`
		}
		return json.Unmarshal([]byte(o), &r) == nil && r.Instance == "1"
	})
	if c, _, e := run(t, "trigger", "svc", "fail"); c != 1 || !strings.Contains(e, "error: action failed on purpose") {
		t.Fatalf("app error: %d %q", c, e)
	}
	if c, _, e := run(t, "trigger", "svc", "nope"); c != 1 || !strings.Contains(e, `unknown action "nope"`) {
		t.Fatalf("unknown action: %d %q", c, e)
	}
	if c, _, e := run(t, "trigger", "ghost", "echo"); c != 1 || !strings.Contains(e, "not found") {
		t.Fatalf("unknown app: %d %q", c, e)
	}
	run(t, "stop", "svc")
	if c, _, e := run(t, "trigger", "svc", "echo"); c != 1 || !strings.Contains(e, "not connected") {
		t.Fatalf("stopped app: %d %q", c, e)
	}
}

func TestParityReportWithDaemon(t *testing.T) {
	startParityDaemon(t)
	if c, _, e := run(t, "start", "sleep", "--name", "rep", "--", "300"); c != 0 {
		t.Fatalf("start: %q", e)
	}
	if err := common.SaveLink(common.LinkConfig{HubURL: "https://user:pw@hub.example.com", Key: "KEY-SHOULD-NOT-SHOW", Machine: "box"}); err != nil {
		t.Fatal(err)
	}
	c, o, e := run(t, "report")
	if c != 0 {
		t.Fatalf("report: %q", e)
	}
	contains(t, o, "pm2go report", "daemon:    pid "+fmt.Sprint(os.Getpid()), "hub:       https://hub.example.com, machine box", "processes: 1", "rep")
	if strings.Contains(o, "KEY-SHOULD-NOT-SHOW") || strings.Contains(o, "user:pw") {
		t.Fatalf("secret in report:\n%s", o)
	}
}
