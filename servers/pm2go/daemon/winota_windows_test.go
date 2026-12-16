//go:build windows

package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/utility/updater"
	"github.com/rpsoftech/golang-servers/utility/updater/updatertest"
)

// Real Windows OTA tests (Windows CI job): the update replaces an exe that is
// running at that moment, and the previous exe comes back on rollback.

// buildOTAHelper builds testdata/otahelper as an exe reporting version.
func buildOTAHelper(t *testing.T, version string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "helper-"+version+".exe")
	cmd := exec.Command("go", "build", "-o", out, "-ldflags", "-X main.version="+version+" -X main.mode=ok", "./testdata/otahelper")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// startRunningExe copies this test binary to dir\pm2go.exe and runs it in its
// sleep helper mode, so the file is in use like a running pm2go.exe.
func startRunningExe(t *testing.T, dir string) (exe string, pid int, image []byte) {
	t.Helper()
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(dir, "pm2go.exe")
	if err := os.WriteFile(exe, self, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), helperEnv+"=sleep")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	time.Sleep(300 * time.Millisecond) // let the image load
	if err := os.WriteFile(exe, self, 0o755); err == nil {
		t.Fatal("a running exe was overwritten: the test does not model Windows")
	}
	return exe, cmd.Process.Pid, self
}

func TestWinOTAReplacesARunningExeAndRollsBack(t *testing.T) {
	old := otaSupported
	otaSupported = true
	t.Cleanup(func() { otaSupported = old })
	t.Setenv("PMGO_HOME", t.TempDir())
	exe, pid, image := startRunningExe(t, t.TempDir())
	src := updatertest.New(t, updater.PM2GoProjectName)
	if err := writeJSONAtomic(common.UpdateConfigFile(), common.UpdateConfig{
		UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeNotify}, KVBaseURL: src.KVBaseURL()}, 0o600); err != nil {
		t.Fatal(err)
	}
	next := buildOTAHelper(t, "2")
	src.Publish(updatertest.Release{Version: 2, Binary: next})
	restarts := 0
	u := NewUpdater(UpdaterDeps{Version: "1", BuildEnv: "STAGING", ExePath: exe, Client: src.Client(), Restart: func() { restarts++ }})

	if err := u.Apply(context.Background(), common.UpdateParams{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, next) {
		t.Fatal("the new binary is not installed")
	}
	if got, _ := os.ReadFile(exe + ".prev"); !bytes.Equal(got, image) {
		t.Fatal("the running binary was not kept as .prev")
	}
	if !processAlive(pid) {
		t.Fatal("the process that ran the old exe ended")
	}
	if _, err := os.Stat(newBinaryPath(exe, true)); err == nil {
		t.Fatal("the staged file is left behind")
	}
	if p := readPending(); p == nil || p.To != "2" || restarts != 1 {
		t.Fatalf("pending=%+v restarts=%d", p, restarts)
	}
	if st := u.Status(); !st.CanRollback || !st.Pending {
		t.Fatalf("status = %+v", st)
	}

	if err := u.Rollback(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, image) {
		t.Fatal("rollback did not restore the previous binary")
	}
	if restarts != 2 || readPending() != nil {
		t.Fatalf("restarts=%d pending=%+v", restarts, readPending())
	}
}

func TestWinOTAFailedSwapKeepsTheRunningExe(t *testing.T) {
	d := t.TempDir()
	exe, _, image := startRunningExe(t, d)
	if err := swapByRename(exe, filepath.Join(d, "no-such-file.exe"), exe+".prev"); err == nil {
		t.Fatal("swap without a staged file succeeded")
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, image) {
		t.Fatal("the running exe was lost")
	}
}

func TestWinExecSelfAsServiceAsksForARestart(t *testing.T) {
	old := runsAsService
	runsAsService = func() bool { return true }
	t.Cleanup(func() { runsAsService = old })
	if err := execSelf(`C:\does\not\matter.exe`); !errors.Is(err, ErrServiceRestart) {
		t.Fatalf("err = %v", err)
	}
}

func TestWinExecSelfStartsADetachedCopyWithoutService(t *testing.T) {
	old := runsAsService
	runsAsService = func() bool { return false }
	t.Cleanup(func() { runsAsService = old })
	d := t.TempDir()
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(d, "pm2go.exe")
	if err := os.WriteFile(exe, self, 0o755); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(d, "mark")
	t.Setenv(helperEnv, "marker")
	t.Setenv("PMGO_WINHELPER_FILE", mark)
	if err := execSelf(exe); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if b, err := os.ReadFile(mark + ".started"); err == nil {
			if _, perr := strconv.Atoi(string(b)); perr != nil {
				t.Fatalf("marker = %q", b)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the new process did not start")
}

func TestWinFreeBytes(t *testing.T) {
	n, err := freeBytes(t.TempDir())
	if err != nil || n == 0 {
		t.Fatalf("free = %d, %v", n, err)
	}
}
