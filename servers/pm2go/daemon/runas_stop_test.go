//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// An app adopted after a daemon restart was not built by this daemon, so
// p.runAs is empty. The stop command must still run as the app's account.
func TestStopCommandOfAnAdoptedAppRunsAsTheAccount(t *testing.T) {
	useFakeStore(t, fakeSealer{})
	var mu sync.Mutex
	var got *credential
	old := applyCred
	applyCred = func(_ *exec.Cmd, c *credential) error { mu.Lock(); got = c; mu.Unlock(); return nil }
	t.Cleanup(func() { applyCred = old })

	dir := t.TempDir()
	cfg := common.AppConfig{Name: "adopted", Script: "x", Cwd: dir, RunAs: `.\svcapp`,
		StopCommand: "echo ran > " + filepath.Join(dir, "ran")}
	p := newProc(NewManager(), 1, 0, cfg, os.Environ())
	if p.runAs != nil {
		t.Fatal("test needs a proc that was not built")
	}
	cancel := p.requestStop(os.Getpid(), 10*time.Second)
	defer cancel()
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err != nil {
		t.Fatal("the stop command did not run")
	}
	mu.Lock()
	defer mu.Unlock()
	if got == nil || got.winAccount != `.\svcapp` {
		t.Fatalf("stop command ran with credential %+v, want the account of run_as", got)
	}
}
