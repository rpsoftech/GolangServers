//go:build soak

package e2e

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/agent"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

// The soak and chaos tests are built only with -tags soak and run by the
// scheduled workflow pm2go-soak.yml (or by hand), never on a pull request.
// Everything here uses generous deadlines: nothing asserts a short time.

// soakDeadline bounds every wait in the soak and chaos tests (recovery bounds
// are asserted against it; the agent's own reconnect backoff tops out at 30 s).
const soakDeadline = 3 * time.Minute

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

// eventuallyFor is eventually with a caller chosen deadline.
func eventuallyFor(t *testing.T, d time.Duration, what string, cond func() string) {
	t.Helper()
	end := time.Now().Add(d)
	last := ""
	for time.Now().Before(end) {
		if last = cond(); last == "" {
			return
		}
		time.Sleep(250 * time.Millisecond) // slow enough to stay under the hub API rate limit
	}
	t.Fatalf("timed out after %s waiting for %s: %s", d, what, last)
}

// node is one machine: a daemon manager with its own PMGO_HOME and an agent.
type node struct {
	name string
	home string
	m    *daemon.Manager
	ag   *agent.Agent
}

// newNode starts a manager and an agent that connects to hubURL. PMGO_HOME is
// set to the node's own directory while it is created (the link file and the
// child log files live there); do not run nodes' tests in parallel.
func newNode(t *testing.T, hubURL, key, machine string) *node {
	t.Helper()
	home := scratchDir(t)
	t.Setenv("PMGO_HOME", home)
	if err := common.SaveLink(common.LinkConfig{HubURL: hubURL, Key: key, Machine: machine}); err != nil {
		t.Fatal(err)
	}
	m := daemon.NewManager()
	ctx, cancel := context.WithCancel(context.Background())
	go m.RunMonitor(ctx, 200*time.Millisecond)
	ag := agent.New(m, "soak")
	n := &node{name: machine, home: home, m: m, ag: ag}
	t.Cleanup(func() { ag.Stop(); cancel(); m.StopAll(); _, _ = m.Delete("all") })
	ag.Reload()
	return n
}

// start runs this test binary again as a child in the given mode.
func (n *node) start(t *testing.T, name, mode string, env map[string]string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := map[string]string{"E2E_CHILD": mode}
	for k, v := range env {
		e[k] = v
	}
	t.Setenv("PMGO_HOME", n.home)
	cfg := common.AppConfig{Name: name, Script: exe, Cwd: scratchDir(t), Env: e, RestartDelayMs: 50}
	if _, err := n.m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
}

// adminClient signs in to a hub that still has the bootstrap password and
// changes it, like the first run of the dashboard.
func adminClient(t *testing.T, h *testHub) (*client, string) {
	t.Helper()
	const pw = "soak-changed-password-1"
	c := newClient(t, h.url())
	c.login(h.cfg.AdminPassword)
	c.mustDo("POST", "/api/password", map[string]string{"current": h.cfg.AdminPassword, "new": pw})
	return c, pw
}

type logStats struct {
	Rows      int64 `json:"rows"`
	FileBytes int64 `json:"file_bytes"`
	Written   int64 `json:"written_lines"`
	Dropped   int64 `json:"dropped_lines"`
	DropRate  int64 `json:"dropped_rate_limited"`
	DropFull  int64 `json:"dropped_queue_full"`
}

func (c *client) logStats() (logStats, error) {
	var s logStats
	err := c.getJSON("/api/logs/stats", &s)
	return s, err
}

// manualExits counts the manual exit events of one process of one machine.
func (c *client) manualExits(machine, proc string) int {
	var ev []eventView
	_ = c.getJSON("/api/events?server="+machine+"&limit=1000", &ev)
	n := 0
	for _, e := range ev {
		if e.Name == proc && e.Type == "exit" && e.Manual {
			n++
		}
	}
	return n
}

// connectedAt is the hub's connection time of a machine (0 when unknown or offline).
func (c *client) connectedAt(machine string) int64 {
	var v serverView
	if c.getJSON("/api/servers/"+machine, &v) != nil || !v.Online {
		return 0
	}
	return v.ConnectedAt
}

// dirSize adds up the file sizes below dir (database growth).
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// cpuSeconds is the CPU time this process (hub, agents and daemons of the
// test; not the child processes) has used for user code and the collector.
func cpuSeconds() float64 {
	s := []metrics.Sample{{Name: "/cpu/classes/user:cpu-seconds"}, {Name: "/cpu/classes/gc/total:cpu-seconds"}}
	metrics.Read(s)
	var sum float64
	for _, v := range s {
		if v.Value.Kind() == metrics.KindFloat64 {
			sum += v.Value.Float64()
		}
	}
	return sum
}

func heapMB() float64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return float64(ms.HeapAlloc) / (1 << 20)
}

// cutProxy is a TCP relay between an agent and the hub that can drop every
// connection at once (a cable pull) and refuse new ones (an outage).
type cutProxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	conns  []net.Conn
	down   bool
}

func newCutProxy(t *testing.T, target string) *cutProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &cutProxy{ln: ln, target: target}
	t.Cleanup(func() { ln.Close(); p.cut() })
	go p.serve()
	return p
}

func (p *cutProxy) url() string { return "http://" + p.ln.Addr().String() }

func (p *cutProxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		down := p.down
		p.mu.Unlock()
		if down {
			c.Close()
			continue
		}
		up, err := net.Dial("tcp", p.target)
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, up)
		p.mu.Unlock()
		go func() { _, _ = io.Copy(up, c); up.Close(); c.Close() }()
		go func() { _, _ = io.Copy(c, up); c.Close(); up.Close() }()
	}
}

// cut closes every relayed connection.
func (p *cutProxy) cut() {
	p.mu.Lock()
	cs := p.conns
	p.conns = nil
	p.mu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}

// outage cuts every connection and refuses new ones until restore.
func (p *cutProxy) outage() {
	p.mu.Lock()
	p.down = true
	p.mu.Unlock()
	p.cut()
}

func (p *cutProxy) restore() {
	p.mu.Lock()
	p.down = false
	p.mu.Unlock()
}
