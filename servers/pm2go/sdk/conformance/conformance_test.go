//go:build !windows

// Package conformance runs the example apps of the Node.js and Python SDKs
// (servers/pm2go/sdk-node, servers/pm2go/sdk-python) under a real daemon
// Manager and checks that they speak the SDK protocol: hello, metrics, action
// round trip, error report, request statistics and reconnect after the SDK
// server restarts. A language whose interpreter is missing is skipped.
package conformance

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

type lang struct {
	name   string
	bin    string
	script string // relative to servers/pm2go
	ok     func(version string) bool
}

var langs = []lang{
	{"node", "node", "sdk-node/examples/app.js", func(v string) bool { return major(strings.TrimPrefix(v, "v")) >= 18 }},
	{"python", "python3", "sdk-python/examples/app.py", func(v string) bool {
		f := strings.Fields(v) // "Python 3.12.4"
		if len(f) < 2 {
			return false
		}
		p := strings.Split(f[1], ".")
		if len(p) < 2 {
			return false
		}
		mn, _ := strconv.Atoi(p[1])
		return major(f[1]) > 3 || major(f[1]) == 3 && mn >= 9
	}},
}

func major(v string) int {
	n, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	return n
}

// eventually polls cond; the limit only bounds a broken test, so it is generous
// for slow CI runners.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func info(m *daemon.Manager, name string) (common.ProcessInfo, bool) {
	for _, i := range m.List() {
		if i.Name == name && i.Instance == 0 {
			return i, true
		}
	}
	return common.ProcessInfo{}, false
}

func TestSDKs(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..") // servers/pm2go
	for _, l := range langs {
		l := l
		t.Run(l.name, func(t *testing.T) {
			bin, err := exec.LookPath(l.bin)
			if err != nil {
				t.Skipf("%s not installed", l.bin)
			}
			out, err := exec.Command(bin, "--version").CombinedOutput()
			if err != nil || !l.ok(strings.TrimSpace(string(out))) {
				t.Skipf("%s too old or unusable: %q", l.bin, strings.TrimSpace(string(out)))
			}
			run(t, l.name, bin, filepath.Join(root, l.script))
		})
	}
}

func run(t *testing.T, name, bin, script string) {
	// a short home: unix socket paths are limited to about 104 bytes on macOS
	home, err := os.MkdirTemp("", "pg")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMGO_HOME", home)
	m := daemon.NewManager()
	if err := m.ServeSDK(common.SDKSocketPath()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.StopAll(); m.CloseSDK(); os.RemoveAll(home) })

	var mu sync.Mutex
	var errs []common.AppError
	var stats []common.RouteStatsReport
	var traces []common.TraceReport
	m.SetAppErrorHook(func(e common.AppError) { mu.Lock(); errs = append(errs, e); mu.Unlock() })
	m.SetTraceHooks(
		func(tr common.TraceReport) { mu.Lock(); traces = append(traces, tr); mu.Unlock() },
		func(s common.RouteStatsReport) { mu.Lock(); stats = append(stats, s); mu.Unlock() })

	port := freePort(t)
	svc := "svc-" + name
	if _, err := m.Start(common.StartParams{Config: common.AppConfig{
		Name: svc, Script: bin, Args: []string{script}, Cwd: t.TempDir(), KillTimeoutMs: 5000,
		Env: map[string]string{"APP_VALUE": "42", "APP_PORT": strconv.Itoa(port)}}}); err != nil {
		t.Fatal(err)
	}

	ready := func(i common.ProcessInfo) bool {
		return len(i.Actions) == 3 && i.Custom["app.value"] == 42 && i.Custom["app.latency.p50"] == 5
	}
	eventually(t, "the app's metrics and actions", func() bool { i, ok := info(m, svc); return ok && ready(i) })

	// hello was accepted (the peer is the managed process) and metrics arrived with their types
	i, _ := info(m, svc)
	if i.Custom["app.requests"] != 3 || i.Custom["app.latency.count"] != 10 || i.Custom["app.latency.p95"] != 10 || i.Custom["app.latency.mean"] != 5.5 {
		t.Fatalf("custom metrics: %v", i.Custom)
	}
	if i.CustomTypes["app.value"] != "gauge" || i.CustomTypes["app.requests"] != "counter" || i.CustomTypes["app.jobs"] != "meter" || i.CustomTypes["app.latency.p99"] != "histogram" {
		t.Fatalf("types: %v", i.CustomTypes)
	}
	var echo common.ActionInfo
	for _, a := range i.Actions {
		if a.Name == "echo" {
			echo = a
		}
	}
	if echo.Description == "" || len(echo.Args) != 1 || echo.Args[0].Name != "msg" || echo.Args[0].Type != "string" {
		t.Fatalf("actions: %+v", i.Actions)
	}
	hasRuntime := false
	for k := range i.Custom {
		if strings.HasPrefix(k, name+".") || strings.HasPrefix(k, "python.") || strings.HasPrefix(k, "node.") {
			hasRuntime = true
		}
	}
	if !hasRuntime {
		t.Fatalf("no runtime metrics: %v", i.Custom)
	}

	// action round trip, the app's own error text, unknown action
	res, err := m.CallAction(svc, nil, "echo", json.RawMessage(`{"msg":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args map[string]any `json:"args"`
		PID  int            `json:"pid"`
	}
	if err := json.Unmarshal(res, &got); err != nil || got.Args["msg"] != "hi" || got.PID != i.PID {
		t.Fatalf("echo result %s (pid want %d): %v", res, i.PID, err)
	}
	if _, err := m.CallAction(svc, nil, "fail", nil); err == nil || err.Error() != "action failed on purpose" {
		t.Fatalf("app error: %v", err)
	}
	if _, err := m.CallAction(svc, nil, "nope", nil); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("unknown action: %v", err)
	}

	// error report with fingerprint and a stack
	if _, err := m.CallAction(svc, nil, "report", json.RawMessage(`{"msg":"x"}`)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the error report", func() bool { mu.Lock(); defer mu.Unlock(); return len(errs) == 1 })
	mu.Lock()
	e := errs[0]
	mu.Unlock()
	if e.Name != svc || e.Fingerprint != "test-report" || e.Level != "error" || e.TS == 0 || !strings.Contains(e.Message, "reported from action: x") || e.Stack == "" {
		t.Fatalf("error report: %+v", e)
	}

	// request statistics through the middleware of the example app
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	eventually(t, "the example's HTTP server", func() bool {
		r, err := http.Get(url + "/users/1")
		if err != nil {
			return false
		}
		r.Body.Close()
		return true
	})
	for _, p := range []string{"/users/2", "/users/3"} {
		r, err := http.Get(url + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
	}
	eventually(t, "the route statistics", func() bool {
		mu.Lock()
		defer mu.Unlock()
		var n int64
		for _, s := range stats {
			if s.Name != svc {
				continue
			}
			for _, r := range s.Routes {
				if r.Route == "/users/:id" && r.Method == "GET" {
					n += r.Count
				}
			}
		}
		return n >= 3
	})

	// the SDK server restarts: the app reconnects on its own and everything works again
	m.CloseSDK()
	eventually(t, "the metrics of the closed connection to vanish", func() bool { i, _ := info(m, svc); return len(i.Custom) == 0 })
	if err := m.ServeSDK(common.SDKSocketPath()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the app to reconnect", func() bool { i, ok := info(m, svc); return ok && ready(i) })
	if _, err := m.CallAction(svc, nil, "echo", nil); err != nil {
		t.Fatalf("action after reconnect: %v", err)
	}
	_ = traces // traces are sampled; the SDK tests cover them
}
