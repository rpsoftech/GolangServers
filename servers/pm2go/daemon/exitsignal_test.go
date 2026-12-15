package daemon

import (
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// A normal exit with a code has no signal.
func TestExitCodeHasNoSignal(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "code", `exit 3`)
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "code", func(i common.ProcessInfo) bool {
		return i.Status == common.StatusStopped || i.Status == common.StatusErrored
	})
	if i.ExitSignal != "" || i.ExitCode == nil || *i.ExitCode != 3 {
		t.Fatalf("ExitSignal = %q, code = %v", i.ExitSignal, i.ExitCode)
	}
}
