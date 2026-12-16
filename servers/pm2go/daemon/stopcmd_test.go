//go:build !windows

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// stopApp is a shell app that records which stop it received. USR1 stands for
// what the stop command does; TERM is the fallback signal. TERM is ignored
// when ignoreTerm is set.
func stopApp(t *testing.T, name, stopCmd string, ignoreTerm bool) (common.AppConfig, string) {
	t.Helper()
	dir := t.TempDir()
	term := "echo term > " + filepath.Join(dir, "term") + "; exit 0"
	if ignoreTerm {
		term = ":"
	}
	script := "trap 'echo cmd > " + filepath.Join(dir, "cmd") + "; exit 0' USR1; trap '" + term + "' TERM; while :; do sleep 0.05; done"
	cfg := shell(t, name, script)
	f := false
	cfg.Autorestart = &f
	cfg.StopCommand = stopCmd
	return cfg, dir
}

func startOnline(t *testing.T, m *Manager, cfg common.AppConfig) {
	t.Helper()
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, cfg.Name, func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	time.Sleep(300 * time.Millisecond) // the shell must have installed its traps
}

func TestStopCommandStopsTheAppWithoutASignal(t *testing.T) {
	m := testManager(t)
	cfg, dir := stopApp(t, "viacmd", `kill -USR1 "$PMGO_PID"; echo "$PMGO_NAME" > stopcmd.ran`, false)
	cfg.KillTimeoutMs = 20000 // the command must not need the timeout
	startOnline(t, m, cfg)
	start := time.Now()
	if _, err := m.Stop("viacmd"); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("stop took %v", time.Since(start))
	}
	if _, err := os.Stat(filepath.Join(dir, "cmd")); err != nil {
		t.Fatal("the app did not get the stop from the command")
	}
	if _, err := os.Stat(filepath.Join(dir, "term")); err == nil {
		t.Fatal("SIGTERM was sent although the stop command succeeded")
	}
	if b, err := os.ReadFile(filepath.Join(cfg.Cwd, "stopcmd.ran")); err != nil || strings.TrimSpace(string(b)) != "viacmd" {
		t.Fatalf("the command did not run in cwd with PMGO_NAME: %q %v", b, err)
	}
	if got := waitFor(t, m, "viacmd", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped }).Status; got != common.StatusStopped {
		t.Fatalf("status %s", got)
	}
}

func TestFailingStopCommandFallsBackToTheSignal(t *testing.T) {
	m := testManager(t)
	cfg, dir := stopApp(t, "failcmd", "echo nope >&2; exit 3", false)
	cfg.KillTimeoutMs = 20000
	startOnline(t, m, cfg)
	if _, err := m.Stop("failcmd"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "term")); err != nil {
		t.Fatal("SIGTERM fallback did not reach the app")
	}
}

func TestStopCommandThatDoesNotStopTheAppEndsInAKill(t *testing.T) {
	m := testManager(t)
	cfg, _ := stopApp(t, "hang", "sleep 60", true) // neither the command nor SIGTERM stops it
	cfg.KillTimeoutMs = 700
	startOnline(t, m, cfg)
	info := describeOne(t, m, "hang")
	start := time.Now()
	if _, err := m.Stop("hang"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 600*time.Millisecond || d > 20*time.Second {
		t.Fatalf("stop took %v, want about the kill timeout", d)
	}
	eventually(t, 10*time.Second, "app killed", func() bool { return gone(info.PID) })
}

func describeOne(t *testing.T, m *Manager, name string) common.ProcessInfo {
	t.Helper()
	infos, err := m.Describe(name)
	if err != nil || len(infos) == 0 {
		t.Fatalf("describe %s: %v", name, err)
	}
	return infos[0]
}

func TestStopCommandIsUsedByRestart(t *testing.T) {
	m := testManager(t)
	cfg, dir := stopApp(t, "again", `kill -USR1 "$PMGO_PID"`, false)
	cfg.KillTimeoutMs = 20000
	f := true
	cfg.Autorestart = &f
	startOnline(t, m, cfg)
	a := describeOne(t, m, "again")
	if _, err := m.Restart("again"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "again", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline && i.PID != a.PID })
	if _, err := os.Stat(filepath.Join(dir, "cmd")); err != nil {
		t.Fatal("restart did not stop the old process through the stop command")
	}
	if _, err := os.Stat(filepath.Join(dir, "term")); err == nil {
		t.Fatal("SIGTERM was sent on restart although the stop command succeeded")
	}
}
