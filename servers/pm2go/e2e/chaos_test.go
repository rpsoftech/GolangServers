//go:build soak

package e2e

import (
	"fmt"
	"testing"
	"time"
)

// Chaos tests: abrupt failures with logs flowing. Limits they assert (and
// pm2go-load.md documents): data the hub already stored survives a hub kill;
// events raised while the hub or the network is gone are replayed after the
// reconnect (the agent keeps the newest 500); live log lines sent during the
// outage are not replayed (the files on the host keep them); the agent is back
// within the soak deadline (its backoff tops out at 30 s).
//
// "kill -9 the daemon, children are adopted" is covered by
// daemon.TestDaemonKilledAndRestartedKeepsProcesses (a real daemon process and
// SIGKILL); the scheduled workflow repeats it under load.

// TestChaosHubKilledRepeatedly stops the hub without a goodbye (every
// connection dropped, databases closed) and starts it again on the same data
// directory, several times, while a process keeps logging.
func TestChaosHubKilledRepeatedly(t *testing.T) {
	rounds := envInt("CHAOS_ROUNDS", 5)
	t.Setenv("PMGO_HOME", scratchDir(t))
	h := newTestHub(t, newFakeTelegram(t))
	h.start()
	n := newNode(t, h.url(), h.cfg.AgentKey, "chaos-hub")
	n.start(t, "web", "serve", nil)
	c, pw := adminClient(t, h)

	waitFlow := func(c *client, above int64) logStats {
		var st logStats
		eventuallyFor(t, soakDeadline, "log rows to grow", func() string {
			var err error
			if st, err = c.logStats(); err != nil {
				return err.Error()
			}
			if st.Rows <= above {
				return fmt.Sprintf("rows %d, want more than %d", st.Rows, above)
			}
			return ""
		})
		return st
	}
	st := waitFlow(c, 0)

	for i := 1; i <= rounds; i++ {
		rowsBefore, exitsBefore, connBefore := st.Rows, c.manualExits("chaos-hub", "web"), c.connectedAt("chaos-hub")
		h.stop()
		eventuallyFor(t, soakDeadline, "the agent to notice the dead hub", func() string {
			if n.ag.Connected() {
				return "agent still connected"
			}
			return ""
		})
		if _, err := n.m.Restart("web"); err != nil { // an event raised during the outage
			t.Fatal(err)
		}
		begin := time.Now()
		h.start()
		c = newClient(t, h.url())
		c.login(pw)
		eventuallyFor(t, soakDeadline, fmt.Sprintf("round %d: the agent back on the new hub", i), func() string {
			if at := c.connectedAt("chaos-hub"); at == 0 || at <= connBefore {
				return "not reconnected yet"
			}
			return ""
		})
		t.Logf("round %d: agent back after %s", i, time.Since(begin).Round(time.Millisecond))
		eventuallyFor(t, soakDeadline, fmt.Sprintf("round %d: the outage event replayed", i), func() string {
			if got := c.manualExits("chaos-hub", "web"); got <= exitsBefore {
				return fmt.Sprintf("manual exits %d, want more than %d", got, exitsBefore)
			}
			return ""
		})
		// Nothing stored before the kill is gone, and logging resumes.
		st = waitFlow(c, rowsBefore)
	}
}

// TestChaosNetworkCutRepeatedly drops the agent's connection (a pulled cable)
// and then refuses new ones for a while (an outage), several times.
func TestChaosNetworkCutRepeatedly(t *testing.T) {
	rounds := envInt("CHAOS_ROUNDS", 5)
	t.Setenv("PMGO_HOME", scratchDir(t))
	h := newTestHub(t, newFakeTelegram(t))
	h.start()
	px := newCutProxy(t, h.addr)
	n := newNode(t, px.url(), h.cfg.AgentKey, "chaos-net")
	n.start(t, "web", "serve", nil)
	c, _ := adminClient(t, h)

	online := func(after int64) string {
		if at := c.connectedAt("chaos-net"); at == 0 || at <= after {
			return "not reconnected yet"
		}
		return ""
	}
	eventuallyFor(t, soakDeadline, "the first connection", func() string { return online(0) })

	for i := 1; i <= rounds; i++ {
		connBefore, exitsBefore := c.connectedAt("chaos-net"), c.manualExits("chaos-net", "web")
		px.outage()
		eventuallyFor(t, soakDeadline, "the agent to notice the cut", func() string {
			if n.ag.Connected() {
				return "agent still connected"
			}
			return ""
		})
		if _, err := n.m.Restart("web"); err != nil {
			t.Fatal(err)
		}
		px.restore()
		begin := time.Now()
		eventuallyFor(t, soakDeadline, fmt.Sprintf("round %d: reconnect", i), func() string { return online(connBefore) })
		t.Logf("round %d: agent back after %s", i, time.Since(begin).Round(time.Millisecond))
		eventuallyFor(t, soakDeadline, fmt.Sprintf("round %d: the event of the outage replayed", i), func() string {
			if got := c.manualExits("chaos-net", "web"); got <= exitsBefore {
				return fmt.Sprintf("manual exits %d, want more than %d", got, exitsBefore)
			}
			return ""
		})
	}
	// A cut with no outage: the agent reconnects by itself.
	connBefore := c.connectedAt("chaos-net")
	px.cut()
	eventuallyFor(t, soakDeadline, "reconnect after a plain cut", func() string { return online(connBefore) })
}
