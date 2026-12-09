//go:build windows

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// These tests call the real Win32 functions. They are the automated evidence
// that the sampler returns real numbers on Windows (they run in the Windows CI job).

func TestWinAPIHostNumbers(t *testing.T) {
	s := NewSampler()
	a := s.SampleSystem()
	if a.CPUCount < 1 || a.MemTotal <= 0 || a.MemUsed <= 0 || a.MemUsed > a.MemTotal || a.UptimeS <= 0 {
		t.Fatalf("host sample = %+v", a)
	}
	if a.DiskTotal <= 0 || a.DiskUsed <= 0 || a.DiskUsed > a.DiskTotal || len(a.Mounts) == 0 {
		t.Fatalf("disk numbers = %+v", a)
	}
	for _, m := range a.Mounts {
		if len(m.Path) != 2 || m.Path[1] != ':' || m.Total <= 0 || m.Pct < 0 || m.Pct > 100 {
			t.Fatalf("mount %+v", m)
		}
	}
	// burn some CPU so the second sample has a delta to report
	end := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(end) {
		_ = filepath.Join("a", "b")
	}
	b := s.SampleSystem()
	if b.CPU < 0 || b.CPU > 100 || b.MemPercent <= 0 || b.MemPercent > 100 {
		t.Fatalf("second host sample = %+v", b)
	}
	if len(b.Nets) == 0 {
		t.Logf("no network interface is up on this machine")
	}
}

func TestWinAPIOwnProcess(t *testing.T) {
	s := NewSampler()
	pid := os.Getpid()
	first := s.SampleProcs([]int{pid})[pid]
	if first.rss <= 0 || first.fds <= 0 || first.threads <= 0 {
		t.Fatalf("own process = %+v", first)
	}
	end := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(end) {
	}
	second := s.SampleProcs([]int{pid})[pid]
	if second.cpu <= 0 {
		t.Fatalf("a busy loop must show CPU, got %+v", second)
	}
	if _, ok := s.SampleProcs([]int{999999999})[999999999]; ok {
		t.Fatal("a pid that does not exist must be left out")
	}
}

func TestWinAPIProcessList(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	procs, err := listProcesses()
	if err != nil {
		t.Fatal(err)
	}
	var me *procEntry
	for i := range procs {
		if procs[i].pid == os.Getpid() {
			me = &procs[i]
		}
	}
	if me == nil {
		t.Fatalf("own pid missing in a list of %d processes", len(procs))
	}
	if !strings.EqualFold(me.name, filepath.Base(self)) || !samePath(me.path, self) {
		t.Errorf("own entry name=%q path=%q, want %q", me.name, me.path, self)
	}
	if !strings.Contains(strings.ToLower(me.cmdline), strings.ToLower(filepath.Base(self))) {
		t.Errorf("command line %q lacks the exe name", me.cmdline)
	}
	if me.started.IsZero() || time.Since(me.started) < 0 || time.Since(me.started) > 24*time.Hour {
		t.Errorf("start time %v", me.started)
	}
}

func TestWinAPIServiceQuery(t *testing.T) {
	si, err := queryService("EventLog") // present and running on every Windows
	if err != nil {
		t.Fatal(err)
	}
	if si.state != "running" || si.pid <= 0 || si.startType == "" {
		t.Fatalf("EventLog = %+v", si)
	}
	if _, err := queryService("pm2go-no-such-service"); err == nil {
		t.Fatal("a missing service must be an error")
	}
}

// TestWinMonitorRealProcess watches a real child process (ping.exe) by its
// executable name and a marker in its command line, through the real Windows
// process list, and checks that pm2go sees it go away.
func TestWinMonitorRealProcess(t *testing.T) {
	t.Setenv("PMGO_HOME", t.TempDir())
	m := NewManager()
	t.Cleanup(m.StopAll)
	marker := "127.0.0.1" // ping's own argument
	cmd := exec.Command("ping.exe", "-n", "300", marker)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	cfg := common.AppConfig{Name: "pinger", MonitorOnly: true, Match: &common.MonitorMatch{Exe: "ping.exe", Cmdline: `-n 300 ` + marker}}
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	var got common.ProcessInfo
	for time.Now().Before(deadline) {
		m.sample()
		is, _ := m.Describe("pinger")
		got = is[0]
		if got.Status == common.StatusOnline && got.PID == cmd.Process.Pid && got.MemoryB > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got.Status != common.StatusOnline || got.PID != cmd.Process.Pid || got.MemoryB <= 0 {
		t.Fatalf("watched process = %+v (child pid %d)", got, cmd.Process.Pid)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	for time.Now().Before(deadline) {
		m.sample()
		is, _ := m.Describe("pinger")
		got = is[0]
		if got.Status == common.StatusErrored {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("an ended process must show as offline: %+v", got)
}

// TestWinUnixSocketRoundTrip is the proof for the RPC transport decision: the
// daemon socket is an AF_UNIX socket, which Go supports on Windows 10 1803 and
// Windows Server 2019 and later.
func TestWinUnixSocketRoundTrip(t *testing.T) {
	dir, err := os.MkdirTemp("", "pm2go-sock")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("PMGO_HOME", dir)
	ln, err := listenUnixForTest(common.SocketPath())
	if err != nil {
		t.Fatalf("AF_UNIX listen on Windows failed: %v", err)
	}
	defer ln.Close()
	done := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err.Error()
			return
		}
		defer c.Close()
		buf := make([]byte, 5)
		n, _ := c.Read(buf)
		_, _ = c.Write(buf[:n])
		done <- string(buf[:n])
	}()
	c, err := dialUnixForTest(common.SocketPath())
	if err != nil {
		t.Fatalf("AF_UNIX dial on Windows failed: %v", err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("hello"))
	buf := make([]byte, 5)
	n, _ := c.Read(buf)
	if string(buf[:n]) != "hello" || <-done != "hello" {
		t.Fatalf("round trip gave %q", buf[:n])
	}
}
