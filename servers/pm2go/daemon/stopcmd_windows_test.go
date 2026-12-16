//go:build windows

package daemon

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// stopcmdArg makes the test binary act as a stop command: it records that it
// ran and ends the process named by PMGO_PID. init runs before TestMain, so the
// helper modes of winsup_windows_test.go stay untouched.
const stopcmdArg = "__stopcmd"

func init() {
	if len(os.Args) < 2 || os.Args[1] != stopcmdArg {
		return
	}
	pid, err := strconv.Atoi(os.Getenv("PMGO_PID"))
	if err != nil {
		os.Exit(2)
	}
	_ = os.WriteFile(os.Getenv("PMGO_WINHELPER_FILE")+".stopcmd", []byte(os.Getenv("PMGO_NAME")), 0o644)
	p, err := os.FindProcess(pid)
	if err != nil || p.Kill() != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestWinStopCommandStopsAnAppThatIgnoresCtrlBreak(t *testing.T) {
	useTestCtrlBreak(t)
	m := winManager(t)
	cfg, base := winCfg(t, "viacmd", "ignore", nil)
	cfg.KillTimeoutMs = 60000 // the command must not need the timeout
	cfg.StopCommand = `"` + winExe(t) + `" ` + stopcmdArg
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "helper up", func() bool { return fileExists(base + ".up") })
	info := winWait(t, m, "viacmd", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	start := time.Now()
	if _, err := m.Stop("viacmd"); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 50*time.Second {
		t.Fatalf("stop took %v, it waited for the kill timeout", time.Since(start))
	}
	if b, err := os.ReadFile(base + ".stopcmd"); err != nil || string(b) != "viacmd" {
		t.Fatalf("stop command did not run with PMGO_NAME: %q %v", b, err)
	}
	if processAlive(info.PID) {
		t.Fatal("app still running after the stop command")
	}
}

func TestWinFailingStopCommandFallsBackToCtrlBreak(t *testing.T) {
	useTestCtrlBreak(t)
	m := winManager(t)
	cfg, base := winCfg(t, "failcmd", "graceful", nil)
	cfg.KillTimeoutMs = 60000
	cfg.StopCommand = "exit 3"
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "helper up", func() bool { return fileExists(base + ".up") })
	winWait(t, m, "failcmd", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if _, err := m.Stop("failcmd"); err != nil {
		t.Fatal(err)
	}
	if !fileExists(base + ".graceful") {
		t.Fatal("CTRL_BREAK_EVENT fallback did not reach the app")
	}
}

func TestWinStopCommandThatDoesNothingEndsInAKill(t *testing.T) {
	useTestCtrlBreak(t)
	m := winManager(t)
	cfg, base := winCfg(t, "nostop", "ignore", nil)
	cfg.KillTimeoutMs = 1500
	cfg.StopCommand = "rem does nothing"
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "helper up", func() bool { return fileExists(base + ".up") })
	info := winWait(t, m, "nostop", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if _, err := m.Stop("nostop"); err != nil {
		t.Fatal(err)
	}
	if processAlive(info.PID) {
		t.Fatal("app survived the kill timeout")
	}
}
