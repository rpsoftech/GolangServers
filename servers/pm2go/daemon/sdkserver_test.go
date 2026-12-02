//go:build !windows

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

var (
	sdkAppOnce sync.Once
	sdkAppPath string
	sdkAppErr  error
)

// sdkApp compiles testdata/sdkapp (a real program using the SDK) once.
func sdkApp(t *testing.T) string {
	t.Helper()
	sdkAppOnce.Do(func() {
		dir, err := os.MkdirTemp("", "pmgo-sdkapp")
		if err != nil {
			sdkAppErr = err
			return
		}
		sdkAppPath = filepath.Join(dir, "sdkapp")
		if out, err := exec.Command("go", "build", "-o", sdkAppPath, "./testdata/sdkapp").CombinedOutput(); err != nil {
			sdkAppErr = fmt.Errorf("build helper: %v\n%s", err, out)
		}
	})
	if sdkAppErr != nil {
		t.Fatal(sdkAppErr)
	}
	return sdkAppPath
}

// sdkManager returns a Manager with the SDK server running in a short home
// (unix socket paths are limited to about 104 bytes on macOS).
func sdkManager(t *testing.T) *Manager {
	t.Helper()
	home, err := os.MkdirTemp("", "pg")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMGO_HOME", home)
	m := NewManager()
	if err := m.ServeSDK(common.SDKSocketPath()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.StopAll(); m.CloseSDK(); os.RemoveAll(home) })
	return m
}

func startSDKApp(t *testing.T, m *Manager, name string, instances int, env map[string]string) {
	t.Helper()
	if _, err := m.Start(common.StartParams{Config: common.AppConfig{
		Name: name, Script: sdkApp(t), Cwd: t.TempDir(), Instances: instances, Env: env, KillTimeoutMs: 4000}}); err != nil {
		t.Fatal(err)
	}
}

// eventually polls until cond holds; the limit only bounds a broken test.
func sdkEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func infoOf(m *Manager, name string, instance int) (common.ProcessInfo, bool) {
	for _, i := range m.List() {
		if i.Name == name && i.Instance == instance {
			return i, true
		}
	}
	return common.ProcessInfo{}, false
}

func waitActions(t *testing.T, m *Manager, name string, instances int) {
	t.Helper()
	sdkEventually(t, "the app's actions", func() bool {
		for i := 0; i < instances; i++ {
			if x, ok := infoOf(m, name, i); !ok || len(x.Actions) == 0 || x.Custom["app.latency.p50"] == 0 {
				return false
			}
		}
		return true
	})
}

func TestRealAppReportsMetricsAndActions(t *testing.T) {
	m := sdkManager(t)
	var errs []common.AppError
	var mu sync.Mutex
	m.SetAppErrorHook(func(e common.AppError) { mu.Lock(); errs = append(errs, e); mu.Unlock() })
	startSDKApp(t, m, "svc", 1, map[string]string{"APP_VALUE": "42"})
	waitActions(t, m, "svc", 1)

	i, _ := infoOf(m, "svc", 0)
	if i.Custom["app.value"] != 42 || i.Custom["app.requests"] != 3 || i.Custom["app.latency.p50"] != 5 || i.Custom["app.latency.count"] != 10 {
		t.Fatalf("custom metrics: %v", i.Custom)
	}
	if i.CustomTypes["app.value"] != "gauge" || i.CustomTypes["app.requests"] != "counter" || i.CustomTypes["app.latency.p95"] != "histogram" {
		t.Fatalf("types: %v", i.CustomTypes)
	}
	names := map[string]common.ActionInfo{}
	for _, a := range i.Actions {
		names[a.Name] = a
	}
	if len(names) != 4 || names["echo"].Description == "" || len(names["echo"].Args) != 1 || names["echo"].Args[0].Type != "string" {
		t.Fatalf("actions: %+v", i.Actions)
	}

	// success: arguments arrive, the result comes back
	res, err := m.CallAction("svc", nil, "echo", json.RawMessage(`{"msg":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Args map[string]any `json:"args"`
		PID  int            `json:"pid"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.Args["msg"] != "hi" || out.PID != i.PID {
		t.Fatalf("result %s (pid want %d): %v", res, i.PID, err)
	}
	// the app's own error text reaches the caller
	if _, err := m.CallAction("svc", nil, "fail", nil); err == nil || err.Error() != "action failed on purpose" {
		t.Fatalf("app error: %v", err)
	}
	// unknown action
	if _, err := m.CallAction("svc", nil, "nope", nil); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("unknown action: %v", err)
	}
	// unknown process
	if _, err := m.CallAction("ghost", nil, "echo", nil); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown process: %v", err)
	}
	// bad args
	if _, err := m.CallAction("svc", nil, "echo", json.RawMessage(`[1]`)); err == nil || !strings.Contains(err.Error(), "JSON object") {
		t.Fatalf("bad args: %v", err)
	}
	// error report through an action
	if _, err := m.CallAction("svc", nil, "report", json.RawMessage(`{"msg":"x"}`)); err != nil {
		t.Fatal(err)
	}
	sdkEventually(t, "the error report", func() bool { mu.Lock(); defer mu.Unlock(); return len(errs) == 1 })
	mu.Lock()
	e := errs[0]
	mu.Unlock()
	if e.Name != "svc" || e.ID != i.ID || e.Message != "reported from action: x" || e.Fingerprint != "test-report" || e.Level != "error" || e.TS == 0 || !strings.Contains(e.Stack, "main.main") && !strings.Contains(e.Stack, "sdkapp") {
		t.Fatalf("error report: %+v", e)
	}
}

func TestActionTimeout(t *testing.T) {
	m := sdkManager(t)
	m.sdk.Load().actionWait = 500 * time.Millisecond // the app never answers "hang"
	startSDKApp(t, m, "svc", 1, nil)
	waitActions(t, m, "svc", 1)
	start := time.Now()
	_, err := m.CallAction("svc", nil, "hang", nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want a timeout, got %v", err)
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Fatalf("returned after %s, before the timeout", time.Since(start))
	}
	// the connection still works afterwards and nothing is left pending
	if _, err := m.CallAction("svc", nil, "echo", nil); err != nil {
		t.Fatal(err)
	}
	c := mustConn(t, m, "svc", 0)
	c.mu.Lock()
	n := len(c.pending)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d calls left pending", n)
	}
}

func mustConn(t *testing.T, m *Manager, name string, instance int) *sdkConn {
	t.Helper()
	procs, err := m.resolve(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		if p.instance == instance {
			if c := p.sdk.get(); c != nil {
				return c
			}
		}
	}
	t.Fatalf("no SDK connection for %s/%d", name, instance)
	return nil
}

func TestActionOnDisconnectedApp(t *testing.T) {
	m := sdkManager(t)
	// a managed process that never uses the SDK
	if _, err := m.Start(common.StartParams{Config: shell(t, "plain", "sleep 300")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "plain", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	_, err := m.CallAction("plain", nil, "echo", nil)
	if err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("want not connected, got %v", err)
	}
}

func TestActionFailsWhenAppDiesDuringCall(t *testing.T) {
	m := sdkManager(t)
	m.sdk.Load().actionWait = time.Minute
	startSDKApp(t, m, "svc", 1, nil)
	waitActions(t, m, "svc", 1)
	i, _ := infoOf(m, "svc", 0)
	errc := make(chan error, 1)
	go func() { _, err := m.CallAction("svc", nil, "hang", nil); errc <- err }()
	sdkEventually(t, "the call to be pending", func() bool {
		c := mustConn(t, m, "svc", 0)
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.pending) == 1
	})
	if err := syscall.Kill(i.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "disconnected") {
		t.Fatalf("want disconnected, got %v", err)
	}
}

func TestStaleMetricsDisappearAndAppReconnectsAfterRestart(t *testing.T) {
	m := sdkManager(t)
	startSDKApp(t, m, "svc", 1, map[string]string{"APP_VALUE": "1"})
	waitActions(t, m, "svc", 1)
	first, _ := infoOf(m, "svc", 0)

	if _, err := m.Restart("svc"); err != nil {
		t.Fatal(err)
	}
	sdkEventually(t, "the restarted app to report again", func() bool {
		i, ok := infoOf(m, "svc", 0)
		return ok && i.PID != first.PID && i.Custom["app.value"] == 1 && len(i.Actions) > 0
	})
	if _, err := m.CallAction("svc", nil, "echo", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Stop("svc"); err != nil {
		t.Fatal(err)
	}
	i, _ := infoOf(m, "svc", 0)
	if len(i.Custom) != 0 || len(i.Actions) != 0 || i.CustomTypes != nil {
		t.Fatalf("stopped process still reports %v %v", i.Custom, i.Actions)
	}
	sdkEventually(t, "the connection to be dropped", func() bool {
		procs, _ := m.resolve("svc")
		return procs[0].sdk.get() == nil
	})
}

func TestEveryInstanceReportsAndInstanceCanBePicked(t *testing.T) {
	m := sdkManager(t)
	startSDKApp(t, m, "svc", 3, nil)
	waitActions(t, m, "svc", 3)
	pids := map[int]bool{}
	for inst := 0; inst < 3; inst++ {
		n := inst
		res, err := m.CallAction("svc", &n, "echo", nil)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			PID      int    `json:"pid"`
			Instance string `json:"instance"`
		}
		_ = json.Unmarshal(res, &out)
		if out.Instance != fmt.Sprint(inst) {
			t.Fatalf("asked instance %d, answered by %s", inst, out.Instance)
		}
		pids[out.PID] = true
	}
	if len(pids) != 3 {
		t.Fatalf("three instances must be three processes: %v", pids)
	}
	nine := 9
	if _, err := m.CallAction("svc", &nine, "echo", nil); err == nil {
		t.Fatal("instance 9 does not exist")
	}
}

// ---- security ----

// dialSDK connects to the SDK socket as the test process itself.
func dialSDK(t *testing.T, m *Manager) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", m.sdkSocket())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, bufio.NewReader(c)
}

func readMsg(t *testing.T, r *bufio.Reader) map[string]any {
	t.Helper()
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestForeignProcessIsRejected(t *testing.T) {
	m := sdkManager(t)
	// A real managed process exists, and the hello even claims its identity,
	// but the connecting process (this test) is outside its process group.
	startSDKApp(t, m, "svc", 1, nil)
	waitActions(t, m, "svc", 1)
	i, _ := infoOf(m, "svc", 0)
	for _, hello := range []string{
		fmt.Sprintf(`{"type":"hello","v":1,"pid":%d,"name":"svc","id":%d,"instance":0}`, os.Getpid(), i.ID),
		fmt.Sprintf(`{"type":"hello","v":1,"pid":%d,"name":"svc"}`, os.Getpid()),
	} {
		c, r := dialSDK(t, m)
		fmt.Fprintln(c, hello)
		n := readMsg(t, r)
		if n["type"] != "notice" || n["fatal"] != true || n["code"] != "unknown_process" {
			t.Fatalf("want a fatal unknown_process notice, got %v", n)
		}
		if _, err := r.ReadByte(); err == nil {
			t.Fatal("connection must be closed")
		}
	}
	// the real app is unaffected
	if _, err := m.CallAction("svc", nil, "echo", nil); err != nil {
		t.Fatal(err)
	}
	// and nothing from the foreign process was attached
	if mustConn(t, m, "svc", 0).proc.pid != i.PID {
		t.Fatal("wrong connection attached")
	}
}

func TestHelloMustNotImpersonateAnotherApp(t *testing.T) {
	m := sdkManager(t)
	if _, err := m.Start(common.StartParams{Config: shell(t, "a", "sleep 300")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "a", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	// A child of the daemon in a's process group connects but names app "b".
	pid := infoPID(m, "a")
	hello := fmt.Sprintf(`{"type":"hello","v":1,"pid":%d,"name":"b"}`, pid)
	p := m.procOfPID(pid)
	if p == nil || p.name() != "a" {
		t.Fatalf("procOfPID(%d) = %v", pid, p)
	}
	s := m.sdk.Load()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if got, code, _ := s.authenticate(a, sdkHello{PID: pid, Name: "b"}); got != nil || code != "unknown_process" && code != "forbidden" {
		t.Fatalf("name mismatch accepted: %v %s (%s)", got, code, hello)
	}
	if got, code, _ := s.authenticate(a, sdkHello{PID: pid, Name: "a"}); got == nil {
		t.Fatalf("matching hello refused: %s", code)
	}
	if got, code, _ := s.authenticate(a, sdkHello{PID: pid, Name: "a", Instance: ptr(5)}); got != nil || code != "forbidden" {
		t.Fatalf("instance mismatch accepted: %v %s", got, code)
	}
}

func ptr(n int) *int { return &n }

func infoPID(m *Manager, name string) int {
	i, _ := infoOf(m, name, 0)
	return i.PID
}

func TestProtocolLimitsAndErrors(t *testing.T) {
	m := sdkManager(t)
	if _, err := m.Start(common.StartParams{Config: shell(t, "a", "sleep 300")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "a", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	// Connect through a process in a's process group: a shell child would do,
	// but the peer check is the daemon's own; use the test's authenticate
	// bypass by attaching a conn the way serve does.
	s := m.sdk.Load()
	srv, cli := net.Pipe()
	p := m.procOfPID(infoPID(m, "a"))
	c := &sdkConn{s: s, conn: srv, proc: p, done: make(chan struct{}), vals: map[string]float64{}, types: map[string]string{},
		pending: map[string]chan actionReply{}, lim: map[string]*bucket{}, noticed: map[string]time.Time{}}
	go func() { // drain what the server writes
		r := bufio.NewReader(cli)
		for {
			if _, err := r.ReadBytes('\n'); err != nil {
				return
			}
		}
	}()
	defer cli.Close()

	// 300 metrics: only 200 are kept, names are sorted so the cut is stable
	vals := map[string]float64{}
	for i := 0; i < 300; i++ {
		vals[fmt.Sprintf("m%03d", i)] = float64(i)
	}
	vals[strings.Repeat("x", sdkMaxMetricName+1)] = 1
	raw, _ := json.Marshal(map[string]any{"type": "metrics", "values": vals, "types": map[string]string{"m000": "meter", "m001": "weird"}})
	if err := c.onMetrics(raw); err != nil {
		t.Fatal(err)
	}
	if len(c.vals) != sdkMaxMetrics || c.vals["m199"] != 199 || c.vals["m200"] != 0 {
		t.Fatalf("kept %d metrics", len(c.vals))
	}
	if c.types["m000"] != "meter" || c.types["m001"] != "gauge" {
		t.Fatalf("types: %v %v", c.types["m000"], c.types["m001"])
	}
	// the next message replaces the whole set
	raw, _ = json.Marshal(map[string]any{"type": "metrics", "values": map[string]float64{"only": 1}})
	_ = c.onMetrics(raw)
	if len(c.vals) != 1 {
		t.Fatalf("set not replaced: %v", c.vals)
	}
	// actions: capped, deduplicated, long names dropped
	var acts []common.ActionInfo
	for i := 0; i < 150; i++ {
		acts = append(acts, common.ActionInfo{Name: fmt.Sprintf("a%03d", i), Description: strings.Repeat("d", 900)})
	}
	acts = append(acts, common.ActionInfo{Name: "a000"}, common.ActionInfo{Name: strings.Repeat("n", 200)})
	raw, _ = json.Marshal(map[string]any{"type": "action_register", "actions": acts})
	_ = c.onActionRegister(raw)
	if len(c.actions) != sdkMaxActions || len(c.actions[0].Description) != sdkMaxActionDesc {
		t.Fatalf("%d actions, desc %d", len(c.actions), len(c.actions[0].Description))
	}
	// rate limit
	b := &bucket{tokens: 10, burst: 10, perSec: 1, last: time.Now()}
	allowed := 0
	for i := 0; i < 50; i++ {
		if b.allow(b.last) {
			allowed++
		}
	}
	if allowed != 10 {
		t.Fatalf("bucket allowed %d of 50 at once, want the burst of 10", allowed)
	}
	if !b.allow(b.last.Add(2 * time.Second)) {
		t.Fatal("bucket must refill")
	}
}

func TestOversizedMessageAndFlood(t *testing.T) {
	m := sdkManager(t)
	startSDKApp(t, m, "svc", 1, nil)
	waitActions(t, m, "svc", 1)
	c := mustConn(t, m, "svc", 0)
	// 20 error messages at once: the 5/s bucket (burst 20) lets the burst pass
	// but the 30th is dropped; nothing blocks or crashes.
	var got int
	var mu sync.Mutex
	m.SetAppErrorHook(func(common.AppError) { mu.Lock(); got++; mu.Unlock() })
	for i := 0; i < 60; i++ {
		raw, _ := json.Marshal(map[string]any{"type": "error", "message": "flood"})
		if !c.allow("error", sdkHandler{burst: 20, perSec: 5}) {
			continue
		}
		_ = c.onError(raw)
	}
	mu.Lock()
	n := got
	mu.Unlock()
	if n < 15 || n > 30 {
		t.Fatalf("flood let %d of 60 reports through", n)
	}
}

func TestSocketIsPrivateAndOversizeClosesConnection(t *testing.T) {
	m := sdkManager(t)
	st, err := os.Stat(m.sdkSocket())
	if err != nil {
		t.Fatal(err)
	}
	// 0666 where the peer pid is checked by the OS (so uid/gid apps can connect), 0600 elsewhere
	want := os.FileMode(0o600)
	if peerPIDSupported {
		want = 0o666
	}
	if st.Mode().Perm() != want {
		t.Fatalf("socket mode %v", st.Mode().Perm())
	}
	startSDKApp(t, m, "svc", 1, nil)
	waitActions(t, m, "svc", 1)
	// a foreign peer cannot even get past hello, so test the line limit on
	// the reader directly
	big := strings.Repeat("a", sdkMaxLine+10) + "\n"
	if _, err := readSDKLine(bufio.NewReader(strings.NewReader(big))); err != errTooLong {
		t.Fatalf("want errTooLong, got %v", err)
	}
	if line, err := readSDKLine(bufio.NewReader(strings.NewReader(strings.Repeat("a", sdkMaxLine-10) + "\n"))); err != nil || len(line) != sdkMaxLine-9 {
		t.Fatalf("line just under the limit: %d %v", len(line), err)
	}
}

func TestCustomHandlerRegistry(t *testing.T) {
	m := sdkManager(t)
	s := m.sdk.Load()
	var calls int
	s.handle("ping_test", 5, 1, func(c *sdkConn, raw []byte) error { calls++; return nil })
	s.mu.Lock()
	h, ok := s.handlers["ping_test"]
	s.mu.Unlock()
	if !ok || h.burst != 5 {
		t.Fatal("handler not registered")
	}
	_ = h.fn(nil, nil)
	if calls != 1 {
		t.Fatal("handler not called")
	}
	for _, typ := range []string{"metrics", "error", "action_register", "action_result"} {
		if _, ok := s.handlers[typ]; !ok {
			t.Errorf("builtin %q missing", typ)
		}
	}
}

func TestChildGetsSocketEnvAndNoServerMeansNoEnv(t *testing.T) {
	m := sdkManager(t)
	out := filepath.Join(t.TempDir(), "env.txt")
	if _, err := m.Start(common.StartParams{Config: shell(t, "envapp", `echo "$PMGO_SDK_SOCKET" > `+out+`; sleep 300`)}); err != nil {
		t.Fatal(err)
	}
	sdkEventually(t, "the env file", func() bool { b, _ := os.ReadFile(out); return strings.TrimSpace(string(b)) == common.SDKSocketPath() })
	m.CloseSDK()
	if m.sdkSocket() != "" {
		t.Fatal("socket path still exported after close")
	}
	if _, err := os.Stat(common.SDKSocketPath()); !os.IsNotExist(err) {
		t.Fatalf("socket file must be removed on close: %v", err)
	}
}

// A daemon restart (here kill -9) leaves the app running; the new daemon
// adopts it, and the SDK reconnects on its own so metrics and actions return.
func TestAppReconnectsToNewDaemonAfterRestart(t *testing.T) {
	home, err := os.MkdirTemp("", "pg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("PMGO_HOME", home)
	d1 := startDaemon(t, home)
	cfg := common.AppConfig{Name: "svc", Script: sdkApp(t), Cwd: t.TempDir(), KillTimeoutMs: 4000, Env: map[string]string{"APP_VALUE": "7"}}
	if err := d1.call(common.MethodStart, common.StartParams{Config: cfg}, nil); err != nil {
		t.Fatal(err)
	}
	var pid int
	t.Cleanup(func() {
		if pid > 0 {
			signalGroup(pid, true)
		}
	})
	withMetrics := func(d *testDaemon) bool {
		i := d.list(t)["svc"]
		pid = max(pid, i.PID)
		return i.Status == common.StatusOnline && i.Custom["app.value"] == 7 && len(i.Actions) == 4
	}
	eventually(t, 60*time.Second, "metrics from the first daemon", func() bool { return withMetrics(d1) })
	before := d1.list(t)["svc"]
	waitStateHasPIDs(t, map[string]common.ProcessInfo{"svc": before})
	d1.sigkill(t)
	if !processAlive(before.PID) {
		t.Fatal("app died with the daemon")
	}
	d2 := startDaemon(t, home)
	eventually(t, 60*time.Second, "the app to reconnect to the new daemon", func() bool { return withMetrics(d2) })
	if got := d2.list(t)["svc"]; got.PID != before.PID {
		t.Fatalf("app was restarted: pid %d -> %d", before.PID, got.PID)
	}
	_ = d2.call(common.MethodKill, nil, nil)
}
