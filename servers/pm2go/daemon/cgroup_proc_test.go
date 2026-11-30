//go:build !windows

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestStartRefusedWithoutCgroups(t *testing.T) {
	old := cgEnv
	t.Cleanup(func() { cgEnv = old })
	cgEnv = &cgroupEnv{reason: "memory_limit, cpu_limit and pids_limit need Linux cgroup v2"}
	m := testManager(t)
	cfg := shell(t, "lim", "sleep 30")
	cfg.MemoryLimit = "64M"
	if _, err := m.Start(common.StartParams{Config: cfg}); err == nil || !strings.Contains(err.Error(), "cgroup") {
		t.Fatalf("err = %v", err)
	}
	if len(m.List()) != 0 {
		t.Fatal("refused app must not be registered")
	}
	// An app without limits is unaffected.
	if _, err := m.Start(common.StartParams{Config: shell(t, "free", "sleep 30")}); err != nil {
		t.Fatal(err)
	}
}

func TestLimitedAppLifecycleInFakeCgroup(t *testing.T) {
	_, base := fakeCgroupRoot(t, "cpu memory pids")
	m := testManager(t)
	var mu sync.Mutex
	var evs []common.Event
	m.SetHooks(func(e common.Event) { mu.Lock(); evs = append(evs, e); mu.Unlock() }, func(common.LogLine) {})
	cfg := shell(t, "lim", "sleep 30")
	cfg.MemoryLimit = "64M"
	cfg.PidsLimit = 50
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	info := waitFor(t, m, "lim", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	dir := filepath.Join(base, "pm2go", "lim-0")
	if got := cgRead(t, filepath.Join(dir, "memory.max")); got != strconv.Itoa(64<<20) {
		t.Fatalf("memory.max = %q", got)
	}
	if got := cgRead(t, filepath.Join(dir, "cgroup.procs")); got != strconv.Itoa(info.PID) {
		t.Fatalf("cgroup.procs = %q, want pid %d", got, info.PID)
	}
	if info.Limits == nil || info.Limits.Cgroup != dir {
		t.Fatalf("limits = %+v", info.Limits)
	}

	// The kernel counted an OOM kill and CPU throttling.
	os.WriteFile(filepath.Join(dir, "memory.events"), []byte("oom_kill 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("nr_throttled 2\nthrottled_usec 3000\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "memory.current"), []byte("999\n"), 0o644)
	ps, _ := m.resolve("lim")
	ps[0].pollLimits()
	ps[0].pollLimits() // the same counters must not report twice
	got := m.List()[0].Limits
	if got == nil || got.OOMKills != 1 || got.Throttled != 2 || got.ThrottledMs != 3 || got.MemoryCurrent != 999 {
		t.Fatalf("limits = %+v", got)
	}
	m.Stop("lim")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("cgroup not removed after stop: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	var reasons []string
	for _, e := range evs {
		if e.Type == "limit" {
			reasons = append(reasons, e.Reason)
		}
	}
	if strings.Join(reasons, ",") != "oom_kill,cpu_throttled" {
		t.Fatalf("limit events = %v, all = %+v", reasons, evs)
	}
	if got := m.List()[0].Limits; got == nil || got.MemoryCurrent != 0 || got.Cgroup != "" {
		t.Fatalf("limits after stop = %+v", got)
	}
}

func TestRestartRecreatesCgroupAndReloadSharesIt(t *testing.T) {
	_, base := fakeCgroupRoot(t, "cpu memory pids")
	m := testManager(t)
	cfg := shell(t, "lim", "sleep 30")
	cfg.PidsLimit = 20
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	a := waitFor(t, m, "lim", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	dir := filepath.Join(base, "pm2go", "lim-0")
	ps, _ := m.resolve("lim")
	ps[0].requestRestart("test")
	b := waitFor(t, m, "lim", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline && i.PID != a.PID })
	if got := cgRead(t, filepath.Join(dir, "cgroup.procs")); got != strconv.Itoa(b.PID) {
		t.Fatalf("cgroup.procs after restart = %q, want %d", got, b.PID)
	}
	// Reload runs two children in the one leaf; it must survive the old one ending.
	if _, err := m.Reload("lim"); err != nil {
		t.Fatal(err)
	}
	c := waitFor(t, m, "lim", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline && i.PID != b.PID })
	eventually(t, 30*time.Second, "old child gone", func() bool { return gone(b.PID) })
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("cgroup removed while the new child runs: %v", err)
	}
	m.Stop("lim")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("cgroup not removed: %v", err)
	}
	_ = c
}
