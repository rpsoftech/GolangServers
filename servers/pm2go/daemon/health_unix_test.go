//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Health check command tests that need the real sh, pgrep or process groups.

func TestProbeCommandWithSh(t *testing.T) {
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
	// no shell: a shell metacharacter must not run a second command
	marker := t.TempDir() + "/ran"
	run(common.HealthCheck{Command: "true ; touch " + marker})
	if _, err := os.Lstat(marker); err == nil {
		t.Fatal("the command ran through a shell")
	}
}

func TestProbeCommandTimeoutKillsTheProcessGroup(t *testing.T) {
	m := testManager(t)
	p := newProc(m, 1, 0, shell(t, "x", "true"), nil)
	cfg := common.HealthCheck{Type: common.HealthCommand, Command: "sleep 600", TimeoutMs: 100}
	ok, d := m.runProbe(t.Context(), p, cfg)
	if ok || d != "timeout" {
		t.Fatalf("ok=%v %q", ok, d)
	}
	checkProcessesGone(t)
}

// checkProcessesGone waits until no "sleep 600" process started by a check is
// left. Other tests never use that exact command line.
func checkProcessesGone(t *testing.T) {
	t.Helper()
	eventually(t, generous, "the hanging check process was killed", func() bool {
		out, _ := exec.Command("pgrep", "-f", "^sleep 600$|-c sleep 600$").Output()
		return len(strings.Fields(string(out))) == 0
	})
}
