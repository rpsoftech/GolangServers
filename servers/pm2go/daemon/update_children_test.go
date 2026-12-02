//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/utility/updater"
	"github.com/rpsoftech/golang-servers/utility/updater/updatertest"
)

const pm2goPkg = "github.com/rpsoftech/golang-servers/servers/pm2go"

// buildPM2Go builds the real pm2go binary at a version, trusting the test key.
func buildPM2Go(t *testing.T, out, version, pubKey string) {
	t.Helper()
	ld := "-X main.version=" + version +
		" -X github.com/rpsoftech/golang-servers/utility/updater.BuildEnv=STAGING" +
		" -X github.com/rpsoftech/golang-servers/utility/updater.releasePublicKeyB64=" + pubKey +
		" -X github.com/rpsoftech/golang-servers/servers/pm2go/daemon.otaOverride=1"
	cmd := exec.Command("go", "build", "-o", out, "-ldflags", ld, pm2goPkg)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build pm2go v%s: %v\n%s", version, err, b)
	}
}

// TestUpdateKeepsApplicationsRunning installs a real new pm2go over a running
// daemon that manages real children, once with a self-exec restart and once
// with a supervisor that restarts the exited daemon. Every child must keep
// its pid, and the daemon must come back at the new version.
func TestUpdateKeepsApplicationsRunning(t *testing.T) {
	src := updatertest.New(t, updater.PM2GoProjectName)
	dir := t.TempDir()
	v1, v2 := filepath.Join(dir, "v1"), filepath.Join(dir, "v2")
	buildPM2Go(t, v1, "1", src.PublicKeyB64())
	buildPM2Go(t, v2, "2", src.PublicKeyB64())
	newBin, err := os.ReadFile(v2)
	if err != nil {
		t.Fatal(err)
	}
	src.Publish(updatertest.Release{Version: 2, Binary: newBin})

	for _, supervised := range []bool{false, true} {
		name := "exec"
		if supervised {
			name = "supervisor"
		}
		t.Run(name, func(t *testing.T) {
			home, err := os.MkdirTemp("/tmp", "pgup")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(home) })
			t.Setenv("PMGO_HOME", home)
			ca := filepath.Join(home, "ca.pem")
			if err := os.WriteFile(ca, src.CertPEM(), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := writeJSONAtomic(filepath.Join(home, "update.json"), common.UpdateConfig{
				UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeNotify}, KVBaseURL: src.KVBaseURL(), CAFile: ca}, 0o600); err != nil {
				t.Fatal(err)
			}
			exe := filepath.Join(t.TempDir(), "pm2go")
			orig, _ := os.ReadFile(v1)
			if err := os.WriteFile(exe, orig, 0o755); err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(), "PMGO_HOME="+home)
			if supervised {
				env = append(env, "PMGO_SUPERVISED=1")
			}
			var daemonCmd *exec.Cmd
			startBinary := func() {
				cmd := exec.Command(exe, "daemon")
				cmd.Env = env
				if lf, err := os.OpenFile(filepath.Join(home, "daemon.out"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
					cmd.Stdout, cmd.Stderr = lf, lf
				}
				setProcAttr(cmd)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				daemonCmd = cmd
				go cmd.Wait()
			}
			startBinary()
			t.Cleanup(func() {
				if t.Failed() { // the daemon's own output is the only clue when a restart goes wrong
					if b, err := os.ReadFile(filepath.Join(home, "daemon.out")); err == nil {
						t.Logf("daemon.out:\n%s", b)
					}
				}
				_ = exec.Command(exe, "kill").Run() // stops applications and the daemon
				time.Sleep(200 * time.Millisecond)
				if daemonCmd != nil {
					_ = daemonCmd.Process.Kill()
				}
			})
			d := &testDaemon{home: home}
			eventually(t, 60*time.Second, "daemon socket", func() bool { return d.call(common.MethodPing, nil, &map[string]int{}) == nil })

			for _, n := range []string{"a", "b"} {
				if err := d.call(common.MethodStart, common.StartParams{Config: shell(t, n, "sleep 600")}, nil); err != nil {
					t.Fatal(err)
				}
			}
			before := d.waitOnline(t, "a", "b")
			var ping map[string]int
			_ = d.call(common.MethodPing, nil, &ping)
			daemonPID := ping["pid"]

			var st common.UpdateStatus
			if err := d.call(common.MethodUpdateApply, common.UpdateParams{}, &st); err != nil {
				t.Fatal(err)
			}
			// The daemon restarts itself (exec: same pid) or exits (supervisor).
			if supervised {
				eventually(t, 60*time.Second, "daemon exit", func() bool { return d.call(common.MethodPing, nil, &map[string]int{}) != nil })
				startBinary()
			}
			eventually(t, 60*time.Second, "new daemon answers", func() bool {
				var s common.UpdateStatus
				return d.call(common.MethodUpdateStatus, nil, &s) == nil && s.Version == "2"
			})
			_ = d.call(common.MethodPing, nil, &ping)
			if !supervised && ping["pid"] != daemonPID {
				t.Fatalf("exec restart changed the daemon pid %d -> %d", daemonPID, ping["pid"])
			}
			after := d.waitOnline(t, "a", "b")
			for _, n := range []string{"a", "b"} {
				if after[n].PID != before[n].PID {
					t.Fatalf("app %s changed pid %d -> %d", n, before[n].PID, after[n].PID)
				}
				if !processAlive(before[n].PID) {
					t.Fatalf("app %s died", n)
				}
			}
			var s common.UpdateStatus
			_ = d.call(common.MethodUpdateStatus, nil, &s)
			if !s.Pending || !s.CanRollback {
				t.Fatalf("status after the update: %+v", s)
			}

			// And back: rollback restarts the old binary the same way.
			if err := d.call(common.MethodUpdateRollback, nil, &s); err != nil {
				t.Fatal(err)
			}
			if supervised {
				eventually(t, 60*time.Second, "daemon exit", func() bool { return d.call(common.MethodPing, nil, &map[string]int{}) != nil })
				startBinary()
			}
			eventually(t, 60*time.Second, "old daemon answers", func() bool {
				var s common.UpdateStatus
				return d.call(common.MethodUpdateStatus, nil, &s) == nil && s.Version == "1"
			})
			again := d.waitOnline(t, "a", "b")
			for _, n := range []string{"a", "b"} {
				if again[n].PID != before[n].PID {
					t.Fatalf("app %s changed pid after rollback %d -> %d", n, before[n].PID, again[n].PID)
				}
			}
		})
	}
}
