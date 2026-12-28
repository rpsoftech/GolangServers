//go:build windows

package daemon

import (
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// checkProcessesGone has nothing to look for on Windows: there is no pgrep. The
// test still proves that Stop and StopAll do not block behind a hanging check.
func checkProcessesGone(t *testing.T) { t.Helper() }

// shell: true runs through cmd.exe (there is no sh), with the app's environment.
func TestWinProbeCommandThroughTheShell(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "x", "true")
	cfg.Env = map[string]string{"WANT": "yes"}
	p := newProc(m, 1, 0, cfg, nil)
	run := func(line string) (bool, string) {
		return m.runProbe(t.Context(), p, common.HealthCheck{Type: common.HealthCommand, Shell: true, Command: line, TimeoutMs: 30_000})
	}
	if ok, d := run(`if "%WANT%"=="yes" (exit 0) else (exit 3)`); !ok {
		t.Fatal(d)
	}
	if ok, d := run("exit 7"); ok || d != "exit status 7" {
		t.Fatalf("ok=%v %q", ok, d)
	}
}
