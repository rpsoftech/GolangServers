//go:build !windows

package daemon

import (
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// A process that a signal ended shows which signal: the exit code is -1 then,
// which says nothing on its own.
func TestExitSignalIsRecorded(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "sig", `kill -9 $$`)
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "sig", func(i common.ProcessInfo) bool {
		return i.Status == common.StatusStopped || i.Status == common.StatusErrored
	})
	if i.ExitSignal != "killed" {
		t.Fatalf("ExitSignal = %q, want killed (exit code %v)", i.ExitSignal, i.ExitCode)
	}
}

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

// An app that has wait_ready but never signals ready is stopped by pm2go after
// the listen timeout. The reason is shown, so nobody has to read the daemon log.
func TestReadyTimeoutLeavesAnExitNote(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "mute", `exec sleep 300`)
	cfg.WaitReady, cfg.ListenTimeoutMs = true, 300
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Logf("start: %v", err) // a failed first start is also a reason to look at the note
	}
	i := waitFor(t, m, "mute", func(i common.ProcessInfo) bool { return i.ExitNote != "" })
	if !strings.Contains(i.ExitNote, "did not signal ready within 300 ms") || !strings.Contains(i.ExitNote, "remove wait_ready") {
		t.Fatalf("ExitNote = %q", i.ExitNote)
	}
}
