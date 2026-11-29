package e2e

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/agent"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
	"github.com/rpsoftech/golang-servers/servers/pm2go/hub"
)

const machine = "e2e-box"

// serverView is the part of GET /api/servers/{name} the test reads.
type serverView struct {
	Online      bool  `json:"online"`
	ConnectedAt int64 `json:"connected_at"`
	Snapshot    *struct {
		TS        int64                `json:"ts"`
		Processes []common.ProcessInfo `json:"processes"`
	} `json:"snapshot"`
}

type eventView struct {
	Server   string `json:"server"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	Manual   bool   `json:"manual"`
	ExitCode *int   `json:"exit_code"`
}

type alertView struct {
	RuleName string `json:"rule_name"`
	Type     string `json:"type"`
	Server   string `json:"server"`
	Process  string `json:"process"`
	State    string `json:"state"`
}

func startChild(t *testing.T, m *daemon.Manager, name, mode string, maxRestarts int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := common.AppConfig{Name: name, Script: exe, Cwd: scratchDir(t),
		Env: map[string]string{"E2E_CHILD": mode}, MaxRestarts: maxRestarts, RestartDelayMs: 50}
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
}

func TestHubAgentDaemonEndToEnd(t *testing.T) {
	// Agent state (link.json, child logs) lives in a private PMGO_HOME.
	t.Setenv("PMGO_HOME", scratchDir(t))

	tg := newFakeTelegram(t)
	h := newTestHub(t, tg)
	h.start()

	// Real daemon manager with real children, and the real agent.
	m := daemon.NewManager()
	t.Cleanup(func() { m.StopAll(); _, _ = m.Delete("all") }) // delete closes the log files
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.RunMonitor(ctx, 200*time.Millisecond)
	startChild(t, m, "web", "serve", 0)

	ag := agent.New(m, "e2e")
	// The shared agent key from the hub config: other key kinds are not needed here.
	if err := common.SaveLink(common.LinkConfig{HubURL: h.url(), Key: h.cfg.AgentKey, Machine: machine}); err != nil {
		t.Fatal(err)
	}
	ag.Reload()
	t.Cleanup(ag.Stop)

	// Browser side: sign in, change the bootstrap password, add the Telegram channel.
	const adminPW = "e2e-changed-password-1"
	c := newClient(t, h.url())
	c.login(h.cfg.AdminPassword)
	c.mustDo("POST", "/api/password", map[string]string{"current": h.cfg.AdminPassword, "new": adminPW})
	c.mustDo("POST", "/api/channels", map[string]any{"kind": "telegram", "name": "e2e", "enabled": true,
		"min_level": "info", "bot_token": telegramToken, "chat_id": "424242"})

	server := func() (serverView, string) {
		var v serverView
		if err := c.getJSON("/api/servers/"+machine, &v); err != nil {
			return v, err.Error()
		}
		return v, ""
	}
	procOnHub := func(name string) (common.ProcessInfo, bool) {
		v, _ := server()
		if v.Snapshot != nil {
			for _, p := range v.Snapshot.Processes {
				if p.Name == name {
					return p, true
				}
			}
		}
		return common.ProcessInfo{}, false
	}
	events := func() []eventView {
		var ev []eventView
		_ = c.getJSON("/api/events?server="+machine+"&limit=200", &ev)
		return ev
	}
	hasEvent := func(name, typ string, manual bool) bool {
		for _, e := range events() {
			if e.Name == name && e.Type == typ && e.Manual == manual {
				return true
			}
		}
		return false
	}

	// 1. The agent connects and snapshots arrive with the live process.
	var pid1 int
	eventually(t, "a snapshot with web online", func() string {
		p, ok := procOnHub("web")
		if !ok {
			return "no web process in the hub snapshot"
		}
		if p.Status != common.StatusOnline || p.PID == 0 {
			return "web status " + p.Status
		}
		pid1 = p.PID
		return ""
	})
	if v, _ := server(); !v.Online {
		t.Fatal("hub does not list the server online")
	}

	// 2. Log lines of the child reach the hub.
	eventually(t, "child log lines at the hub", func() string {
		var logs []struct {
			Stream string `json:"stream"`
			Line   string `json:"line"`
		}
		if err := c.getJSON("/api/servers/"+machine+"/logs?proc=web", &logs); err != nil {
			return err.Error()
		}
		for _, l := range logs {
			if l.Stream == "out" && strings.HasPrefix(l.Line, "e2e-line ") {
				return ""
			}
		}
		return "no e2e-line yet"
	})

	// 3. A remote restart: browser -> hub -> WebSocket -> agent -> daemon.
	c.mustDo("POST", "/api/servers/"+machine+"/command", map[string]string{"action": "restart", "target": "web"})
	eventually(t, "web running under a new pid", func() string {
		infos, err := m.Describe("web")
		if err != nil || len(infos) == 0 {
			return "describe failed"
		}
		if infos[0].PID == 0 || infos[0].PID == pid1 || infos[0].Status != common.StatusOnline {
			return fmt.Sprintf("pid %d (old %d) status %s", infos[0].PID, pid1, infos[0].Status)
		}
		return ""
	})
	eventually(t, "the manual exit event at the hub", func() string {
		if hasEvent("web", "exit", true) {
			return ""
		}
		return "no manual exit event for web"
	})
	eventually(t, "the hub snapshot to show the new pid", func() string {
		if p, ok := procOnHub("web"); ok && p.PID != pid1 && p.Status == common.StatusOnline {
			return ""
		}
		return "hub still shows the old pid"
	})

	// 4. A crash loop ends errored: proc_status alert fires and Telegram gets the message.
	startChild(t, m, "crasher", "crash", 2)
	eventually(t, "the errored event at the hub", func() string {
		if hasEvent("crasher", "errored", false) {
			return ""
		}
		return "no errored event for crasher"
	})
	eventually(t, "the proc_status alert to fire", func() string {
		var active []alertView
		if err := c.getJSON("/api/alerts/active", &active); err != nil {
			return err.Error()
		}
		for _, a := range active {
			if a.Type == hub.TypeProcStatus && a.Server == machine && a.Process == "crasher" && a.State == "firing" {
				return ""
			}
		}
		return "not firing yet"
	})
	eventually(t, "the Telegram message", func() string {
		for _, txt := range tg.texts() {
			if strings.Contains(txt, "crasher") && strings.Contains(txt, "Process crashed and gave up") {
				return ""
			}
		}
		return "no matching message in " + strings.Join(tg.texts(), " | ")
	})

	// 5. Hub restart: the agent reconnects with the same key, an event raised
	// while the hub was down is replayed after the hello.
	before, _ := server()
	h.stop()
	eventually(t, "the agent to notice the lost hub", func() string {
		if ag.Connected() {
			return "agent still connected"
		}
		return ""
	})
	if _, err := m.Restart("web"); err != nil {
		t.Fatal(err)
	}
	h.start()
	c2 := newClient(t, h.url())
	c2.login(adminPW)
	c = c2
	eventually(t, "the agent to reconnect to the new hub", func() string {
		v, why := server()
		if why != "" {
			return why
		}
		if !v.Online || v.ConnectedAt <= before.ConnectedAt || v.Snapshot == nil {
			return "server not online with a new connection yet"
		}
		if p, ok := procOnHub("web"); !ok || p.Status != common.StatusOnline {
			return "web not online in the new snapshot"
		}
		return ""
	})
	// The manual restart done while the hub was down is in the new hub's event list
	// (the hub keeps its database across the restart, so count manual exits).
	eventually(t, "two manual exit events for web (remote restart and the one during the outage)", func() string {
		n := 0
		for _, e := range events() {
			if e.Name == "web" && e.Type == "exit" && e.Manual {
				n++
			}
		}
		if n >= 2 {
			return ""
		}
		return fmt.Sprintf("manual exit events: %d", n)
	})
}
