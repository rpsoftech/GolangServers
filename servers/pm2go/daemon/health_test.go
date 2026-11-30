//go:build !windows

package daemon

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

const generous = 60 * time.Second // CI machines are slow: wait for conditions, never for fixed times

// info returns the first process of the app.
func info(t *testing.T, m *Manager, name string) common.ProcessInfo {
	t.Helper()
	infos, err := m.Describe(name)
	if err != nil {
		t.Fatal(err)
	}
	return infos[0]
}

func untilInfo(t *testing.T, m *Manager, name, what string, pred func(common.ProcessInfo) bool) common.ProcessInfo {
	t.Helper()
	var last common.ProcessInfo
	eventually(t, generous, what, func() bool { last = info(t, m, name); return pred(last) })
	return last
}

// statusServer answers every request with the current status code.
type statusServer struct {
	*httptest.Server
	code atomic.Int32
	hits atomic.Int32
}

func newStatusServer(t *testing.T, code int) *statusServer {
	s := &statusServer{}
	s.code.Store(int32(code))
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		w.WriteHeader(int(s.code.Load()))
		fmt.Fprint(w, "secret body that must never be reported")
	}))
	t.Cleanup(s.Close)
	return s
}

func httpCheck(url string) common.HealthCheck {
	return common.HealthCheck{Type: common.HealthHTTP, URL: url, IntervalMs: 30, TimeoutMs: 5000, Retries: 2}
}

// --- state machine, driven with made-up times ---

func TestHealthMachineRetriesStartPeriodAndRecovery(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	hm := newHealthMachine(common.HealthCheck{Retries: 3, StartPeriodMs: 10_000}, t0, nil)

	for _, s := range []int{1, 2, 3, 9} { // failures inside the start period never count
		if st := hm.observe(at(s), false); st.state != common.HealthUnknown || st.eventType != "" {
			t.Fatalf("t=%d during start period: %+v", s, st)
		}
	}
	for i, s := range []int{11, 12} { // two failures after it: still below retries
		if st := hm.observe(at(s), false); st.state != common.HealthUnknown {
			t.Fatalf("failure %d: %+v", i+1, st)
		}
	}
	st := hm.observe(at(13), false)
	if st.state != common.HealthUnhealthy || !st.changed || st.eventType != "unhealthy" || st.restart {
		t.Fatalf("third failure: %+v (action alert never restarts)", st)
	}
	if st := hm.observe(at(14), false); st.changed || st.eventType != "" {
		t.Fatalf("staying unhealthy must not repeat the event: %+v", st)
	}
	st = hm.observe(at(15), true)
	if st.state != common.HealthHealthy || st.eventType != "healthy" {
		t.Fatalf("recovery: %+v", st)
	}
	// one success resets the count: two more failures are not enough
	hm.observe(at(16), false)
	if st := hm.observe(at(17), false); st.state != common.HealthHealthy {
		t.Fatalf("count not reset by success: %+v", st)
	}
}

func TestHealthMachineSuccessInStartPeriodIsHealthy(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	hm := newHealthMachine(common.HealthCheck{StartPeriodMs: 60_000}, t0, nil)
	if st := hm.observe(t0.Add(time.Second), true); st.state != common.HealthHealthy || st.eventType != "" {
		t.Fatalf("%+v", st)
	}
}

func TestHealthMachineRestartCapStopsTheStorm(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	cfg := common.HealthCheck{Retries: 1, Action: common.ActionRestart, RestartCap: 3, RestartWinMs: 600_000}
	var restarts []time.Time
	now := t0
	run := func() healthStep { // one run of the app: first failure goes unhealthy and asks for a restart
		hm := newHealthMachine(cfg, now, restarts)
		st := hm.observe(now, false)
		restarts = hm.restarts
		if again := hm.observe(now.Add(time.Second), false); again.restart {
			t.Fatal("a second restart was requested for the same run")
		}
		return st
	}
	for i := 0; i < 3; i++ {
		if st := run(); !st.restart {
			t.Fatalf("restart %d not requested: %+v", i+1, st)
		}
		now = now.Add(time.Minute)
	}
	st := run()
	if st.restart || !st.capped || st.state != common.HealthUnhealthy {
		t.Fatalf("4th restart must be capped and stay unhealthy: %+v", st)
	}
	now = now.Add(11 * time.Minute) // the window passed, the oldest restarts age out
	if st := run(); !st.restart {
		t.Fatalf("restarts resume after the window: %+v", st)
	}
}

func TestHealthMachineNoneAndAlertNeverRestart(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	for _, a := range []string{"", common.ActionAlert, common.ActionNone} {
		hm := newHealthMachine(common.HealthCheck{Retries: 1, Action: a}, t0, nil)
		if st := hm.observe(t0, false); st.state != common.HealthUnhealthy || st.restart {
			t.Fatalf("action %q: %+v", a, st)
		}
	}
}

// --- probes against fake servers ---

func TestProbeHTTP(t *testing.T) {
	s := newStatusServer(t, 200)
	m := testManager(t)
	p := newProc(m, 1, 0, shell(t, "x", "true"), nil)
	cfg := httpCheck(s.URL)
	probe := func(c common.HealthCheck) (bool, string) { return m.runProbe(t.Context(), p, c) }

	if ok, d := probe(cfg); !ok {
		t.Fatalf("200 should pass: %s", d)
	}
	s.code.Store(503)
	ok, d := probe(cfg)
	if ok || d != "status 503" {
		t.Fatalf("503: ok=%v detail=%q", ok, d)
	}
	if strings.Contains(d, "secret") {
		t.Fatal("response body leaked into the result")
	}
	cfg.ExpectStatus = "503"
	if ok, d := probe(cfg); !ok {
		t.Fatalf("expect_status 503: %s", d)
	}
	s.code.Store(302) // redirects are not followed: the 302 itself is the answer
	cfg.ExpectStatus = "200"
	if ok, d := probe(cfg); ok || d != "status 302" {
		t.Fatalf("302: ok=%v %q", ok, d)
	}
}

func TestProbeHTTPHostOverride(t *testing.T) {
	var host atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { host.Store(r.Host) }))
	defer srv.Close()
	m := testManager(t)
	p := newProc(m, 1, 0, shell(t, "x", "true"), nil)
	cfg := httpCheck(srv.URL)
	cfg.Host = "app.example.com"
	if ok, d := m.runProbe(t.Context(), p, cfg); !ok {
		t.Fatal(d)
	}
	if host.Load() != "app.example.com" {
		t.Fatalf("host header = %v", host.Load())
	}
}

func TestProbeHTTPBlocksRemoteAddresses(t *testing.T) {
	// "localhost" passes validation but the dial control refuses a non-loopback
	// answer; here the check itself is pointed at a non-loopback literal with
	// allow_remote off, as a stale or hand-edited dump could do.
	m := testManager(t)
	p := newProc(m, 1, 0, shell(t, "x", "true"), nil)
	cfg := common.HealthCheck{Type: common.HealthHTTP, URL: "http://192.0.2.1:9/", TimeoutMs: 5000}
	ok, d := m.runProbe(t.Context(), p, cfg)
	if ok || !strings.Contains(d, "not loopback") {
		t.Fatalf("ok=%v detail=%q", ok, d)
	}
	cfg.Type, cfg.Address = common.HealthTCP, "192.0.2.1:9"
	if ok, d = m.runProbe(t.Context(), p, cfg); ok || !strings.Contains(d, "not loopback") {
		t.Fatalf("tcp: ok=%v detail=%q", ok, d)
	}
}

func TestProbeTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	m := testManager(t)
	p := newProc(m, 1, 0, shell(t, "x", "true"), nil)
	cfg := common.HealthCheck{Type: common.HealthTCP, Address: ln.Addr().String(), TimeoutMs: 5000}
	if ok, d := m.runProbe(t.Context(), p, cfg); !ok {
		t.Fatal(d)
	}
	ln.Close()
	if ok, _ := m.runProbe(t.Context(), p, cfg); ok {
		t.Fatal("closed port should fail")
	}
}

func TestProbeCommand(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "x", "true")
	cfg.Env = map[string]string{"WANT": "yes"}
	p := newProc(m, 1, 0, cfg, nil)
	run := func(c common.HealthCheck) (bool, string) {
		c.Type, c.TimeoutMs = common.HealthCommand, 30_000
		return m.runProbe(t.Context(), p, c)
	}
	if ok, d := run(common.HealthCheck{Command: "true"}); !ok {
		t.Fatal(d)
	}
	if ok, d := run(common.HealthCheck{Command: "false"}); ok || d != "exit status 1" {
		t.Fatalf("false: ok=%v %q", ok, d)
	}
	if ok, d := run(common.HealthCheck{Command: "sh", Args: []string{"-c", "exit 7"}}); ok || d != "exit status 7" {
		t.Fatalf("args: ok=%v %q", ok, d)
	}
	if ok, d := run(common.HealthCheck{Command: `test "$WANT" = yes && test "$PMGO_NAME" = x`, Shell: true}); !ok {
		t.Fatalf("shell with the app's environment: %s", d)
	}
	if ok, d := run(common.HealthCheck{Command: "no-such-program-xyz"}); ok || d == "" {
		t.Fatalf("missing program: ok=%v %q", ok, d)
	}
	// no shell: a shell metacharacter must not run a second command
	marker := t.TempDir() + "/ran"
	run(common.HealthCheck{Command: "true ; touch " + marker})
	if _, err := lstat(marker); err == nil {
		t.Fatal("the command ran through a shell")
	}
}

func TestProbeCommandTimeoutKillsTheProcessGroup(t *testing.T) {
	m := testManager(t)
	p := newProc(m, 1, 0, shell(t, "x", "true"), nil)
	cfg := common.HealthCheck{Type: common.HealthCommand, Command: "sleep 600", TimeoutMs: 100}
	start := time.Now()
	ok, d := m.runProbe(t.Context(), p, cfg)
	if ok || d != "timeout" {
		t.Fatalf("ok=%v %q", ok, d)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("the probe outlived its timeout")
	}
}

// --- supervised, end to end ---

func TestHealthStateFollowsTheApp(t *testing.T) {
	s := newStatusServer(t, 200)
	m := testManager(t)
	var mu sync.Mutex
	var reasons []string
	m.SetHooks(func(e common.Event) {
		if e.Type == "health" {
			mu.Lock()
			reasons = append(reasons, e.Reason)
			mu.Unlock()
		}
	}, nil)
	cfg := shell(t, "web", "exec sleep 600")
	hc := httpCheck(s.URL)
	cfg.HealthCheck = &hc
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	untilInfo(t, m, "web", "healthy", func(i common.ProcessInfo) bool { return i.Health == common.HealthHealthy })
	s.code.Store(500)
	i := untilInfo(t, m, "web", "unhealthy", func(i common.ProcessInfo) bool { return i.Health == common.HealthUnhealthy })
	if i.HealthDetail != "status 500" || i.Status != common.StatusOnline {
		t.Fatalf("info = %q %q", i.HealthDetail, i.Status)
	}
	if i.Restarts != 0 {
		t.Fatal("action alert must not restart")
	}
	s.code.Store(200)
	i = untilInfo(t, m, "web", "recovered", func(i common.ProcessInfo) bool { return i.Health == common.HealthHealthy })
	if i.HealthDetail != "" {
		t.Fatalf("detail after recovery = %q", i.HealthDetail)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(reasons, ",") != "unhealthy,healthy" {
		t.Fatalf("health events = %v", reasons)
	}
}

func TestNoHealthCheckLeavesHealthEmpty(t *testing.T) {
	m := testManager(t)
	if _, err := m.Start(common.StartParams{Config: shell(t, "plain", "exec sleep 600")}); err != nil {
		t.Fatal(err)
	}
	if i := untilInfo(t, m, "plain", "online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline }); i.Health != "" {
		t.Fatalf("health = %q", i.Health)
	}
}

func TestActionNoneKeepsStateButEmitsNoEvent(t *testing.T) {
	s := newStatusServer(t, 500)
	m := testManager(t)
	var events atomic.Int32
	m.SetHooks(func(e common.Event) {
		if e.Type == "health" {
			events.Add(1)
		}
	}, nil)
	cfg := shell(t, "quiet", "exec sleep 600")
	hc := httpCheck(s.URL)
	hc.Action = common.ActionNone
	cfg.HealthCheck = &hc
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	untilInfo(t, m, "quiet", "unhealthy", func(i common.ProcessInfo) bool { return i.Health == common.HealthUnhealthy })
	if events.Load() != 0 {
		t.Fatalf("%d health events with action none", events.Load())
	}
}

func TestRestartActionRestartsThenStopsAtTheCap(t *testing.T) {
	s := newStatusServer(t, 500)
	m := testManager(t)
	var capped atomic.Int32
	var restartEvents atomic.Int32
	m.SetHooks(func(e common.Event) {
		if e.Type == "health" && e.Reason == "restart_cap" {
			capped.Add(1)
		}
		if e.Type == "restart" || (e.Type == "exit" && e.Reason == "health") {
			restartEvents.Add(1)
		}
	}, nil)
	cfg := shell(t, "flappy", "exec sleep 600")
	hc := httpCheck(s.URL)
	hc.Retries, hc.Action, hc.RestartCap = 1, common.ActionRestart, 2
	cfg.HealthCheck = &hc
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	untilInfo(t, m, "flappy", "two health restarts then the cap", func(i common.ProcessInfo) bool {
		return i.Restarts == 2 && capped.Load() == 1
	})
	// no storm: with the cap used up the app stays up, unhealthy, and is not restarted again
	hits := s.hits.Load()
	eventually(t, generous, "more probes after the cap", func() bool { return s.hits.Load() >= hits+5 })
	i := info(t, m, "flappy")
	if i.Restarts != 2 || i.Status != common.StatusOnline || i.Health != common.HealthUnhealthy {
		t.Fatalf("restarts=%d status=%s health=%s", i.Restarts, i.Status, i.Health)
	}
	if capped.Load() != 1 {
		t.Fatalf("cap event repeated %d times", capped.Load())
	}
}

func TestStartPeriodShieldsASlowStart(t *testing.T) {
	s := newStatusServer(t, 500)
	m := testManager(t)
	cfg := shell(t, "slow", "exec sleep 600")
	hc := httpCheck(s.URL)
	hc.Retries, hc.Action, hc.StartPeriodMs = 1, common.ActionRestart, 3_600_000
	cfg.HealthCheck = &hc
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	eventually(t, generous, "probes ran", func() bool { return s.hits.Load() >= 5 })
	if i := info(t, m, "slow"); i.Restarts != 0 || i.Health == common.HealthUnhealthy {
		t.Fatalf("start period ignored: restarts=%d health=%s", i.Restarts, i.Health)
	}
}

func TestInstancesAreCheckedIndividually(t *testing.T) {
	m := testManager(t)
	dir := t.TempDir()
	cfg := shell(t, "pair", "exec sleep 600")
	cfg.Instances = 2
	cfg.Cwd = dir
	// instance 0 has the marker file, instance 1 does not
	cfg.HealthCheck = &common.HealthCheck{Type: common.HealthCommand, Shell: true, Command: `test "$PMGO_INSTANCE_ID" = 0`, IntervalMs: 30, Retries: 1, TimeoutMs: 30_000}
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	eventually(t, generous, "instance health differs", func() bool {
		infos, _ := m.Describe("pair")
		return len(infos) == 2 && infos[0].Health == common.HealthHealthy && infos[1].Health == common.HealthUnhealthy
	})
}

func TestHealthCheckNeverBlocksStopOrShutdown(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "hang", "exec sleep 600")
	// a check that hangs for ten minutes with a ten minute timeout
	cfg.HealthCheck = &common.HealthCheck{Type: common.HealthCommand, Command: "sleep 600", IntervalMs: 20, TimeoutMs: 600_000}
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	untilInfo(t, m, "hang", "online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	time.Sleep(300 * time.Millisecond) // let a probe start
	done := make(chan struct{})
	go func() {
		_, _ = m.Stop("hang")
		m.StopAll()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(generous):
		t.Fatal("Stop or StopAll blocked behind a hanging check")
	}
	pm := pgrepSleep600(t)
	eventually(t, generous, "the hanging check process was killed", func() bool { return len(pm()) == 0 })
}

func TestInvalidHealthCheckIsRejectedAtStart(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "bad", "exec sleep 600")
	cfg.HealthCheck = &common.HealthCheck{Type: common.HealthHTTP, URL: "http://example.com/"}
	if _, err := m.Start(common.StartParams{Config: cfg}); err == nil || !strings.Contains(err.Error(), "allow_remote") {
		t.Fatalf("err = %v", err)
	}
}

func lstat(p string) (os.FileInfo, error) { return os.Lstat(p) }

// pgrepSleep600 lists live "sleep 600" processes started by checks. Other
// tests never use that exact command line.
func pgrepSleep600(t *testing.T) func() []string {
	return func() []string {
		out, _ := exec.Command("pgrep", "-f", "^sleep 600$").Output()
		return strings.Fields(string(out))
	}
}
