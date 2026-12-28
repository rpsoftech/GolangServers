package daemon

import (
	"fmt"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestPickSession(t *testing.T) {
	yes := func(uint32) bool { return true }
	only := func(want uint32) func(uint32) bool { return func(id uint32) bool { return id == want } }
	all := []userSession{{id: 0}, {id: 2, rank: 1}, {id: 5}, {id: 3}}
	if id, ok := pickSession(all, yes); !ok || id != 3 {
		t.Fatalf("got %d %v, want the lowest session in use", id, ok)
	}
	if id, ok := pickSession(all, only(2)); !ok || id != 2 {
		t.Fatalf("got %d %v, want the disconnected session of the user", id, ok)
	}
	if _, ok := pickSession(all, only(0)); ok {
		t.Fatal("session 0 has no desktop and must not be used")
	}
	if _, ok := pickSession(all, only(9)); ok {
		t.Fatal("found a session of a user who is not logged in")
	}
}

// fakeSession makes user_session usable on any OS; loggedIn decides whether
// the user has a session.
func fakeSession(t *testing.T, loggedIn *atomic.Bool) {
	t.Helper()
	oldGOOS, oldApply, oldPoll := runAsGOOS, applyCred, sessionPoll
	t.Cleanup(func() { runAsGOOS, applyCred, sessionPoll = oldGOOS, oldApply, oldPoll })
	runAsGOOS, sessionPoll = "windows", 10*time.Millisecond
	applyCred = func(_ *exec.Cmd, c *credential) error {
		if c.session != "trader" {
			return fmt.Errorf("session %q", c.session)
		}
		if !loggedIn.Load() {
			return fmt.Errorf("user_session: %s is %w", c.session, errNoUserSession)
		}
		return nil
	}
}

func TestUserSessionWaitsForTheLogin(t *testing.T) {
	var loggedIn atomic.Bool
	fakeSession(t, &loggedIn)
	m := testManager(t)
	t.Cleanup(func() { m.StopAll() })
	cfg := shell(t, "mt5", "exec sleep 600")
	cfg.UserSession, cfg.MaxRestarts = "trader", 2
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // many polls, more than max_restarts
	i := info(t, m, "mt5")
	if i.Status != common.StatusWaitingRestart || i.Restarts != 0 || i.Unstable != 0 || !strings.Contains(i.Error, "not logged in") {
		t.Fatalf("status=%s restarts=%d unstable=%d error=%q", i.Status, i.Restarts, i.Unstable, i.Error)
	}
	if i.User != "trader (desktop session)" {
		t.Fatalf("user %q", i.User)
	}
	loggedIn.Store(true)
	eventually(t, generous, "online after the login", func() bool {
		i := info(t, m, "mt5")
		return i.Status == common.StatusOnline && i.Error == ""
	})
}

func TestUserSessionStopWhileWaiting(t *testing.T) {
	var loggedIn atomic.Bool
	fakeSession(t, &loggedIn)
	m := testManager(t)
	cfg := shell(t, "mt5", "exec sleep 600")
	cfg.UserSession = "trader"
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	eventually(t, generous, "waiting", func() bool { return info(t, m, "mt5").Status == common.StatusWaitingRestart })
	if _, err := m.Stop("mt5"); err != nil {
		t.Fatal(err)
	}
	if i := info(t, m, "mt5"); i.Status != common.StatusStopped {
		t.Fatalf("status %s", i.Status)
	}
}

func TestUserSessionRestartsAreNotImmediate(t *testing.T) {
	p := &Proc{cfg: common.AppConfig{UserSession: "trader"}}
	if d := p.delay(1); d != sessionRestartDelay {
		t.Fatalf("delay %v", d)
	}
	p.cfg.RestartDelayMs = 60_000
	if d := p.delay(1); d != time.Minute {
		t.Fatalf("a longer restart_delay must win, got %v", d)
	}
}

func TestUserSessionIsRefusedOutsideWindows(t *testing.T) {
	old := runAsGOOS
	t.Cleanup(func() { runAsGOOS = old })
	runAsGOOS = "linux"
	m := testManager(t)
	cfg := shell(t, "mt5", "exec sleep 600")
	cfg.UserSession = "trader"
	if _, err := m.Start(common.StartParams{Config: cfg}); err == nil || !strings.Contains(err.Error(), "only supported on Windows") {
		t.Fatalf("err = %v", err)
	}
	ps := m.checkBatch([]common.AppConfig{cfg})
	if len(ps) != 1 || ps[0].Key != "user_session" {
		t.Fatalf("problems %+v", ps)
	}
}
