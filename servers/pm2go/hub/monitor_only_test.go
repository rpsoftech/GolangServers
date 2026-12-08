package hub

import (
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Control actions on a monitor-only entry are refused with a clear message
// before they reach the agent; other entries and other actions are untouched.
func TestMonitorOnlyCommandsRefused(t *testing.T) {
	srv, api, _ := newAPI(t)
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
	api.reg.mu.Lock()
	api.reg.servers["win1"] = &ServerState{Name: "win1", Online: true, LastSeen: time.Now().UnixMilli(),
		Snapshot: &common.Snapshot{Processes: []common.ProcessInfo{
			{ID: 3, Name: "billing", Status: common.StatusOnline, Monitor: "process"},
			{ID: 4, Name: "web", Status: common.StatusOnline},
		}}}
	api.reg.mu.Unlock()
	for _, action := range []string{"stop", "restart", "reload", "delete", "scale"} {
		for _, target := range []string{"billing", "3"} {
			r := do(t, srv, "POST", "/api/servers/win1/command", `{"action":"`+action+`","target":"`+target+`","count":2}`, ad)
			if r.StatusCode != 400 || !strings.Contains(bodyOf(r), "monitor-only") {
				t.Errorf("%s %s = %d %s, want 400 monitor-only", action, target, r.StatusCode, bodyOf(r))
			}
		}
	}
	// a normal process is not affected (the agent is not connected here, so the command fails later with 502)
	if r := do(t, srv, "POST", "/api/servers/win1/command", `{"action":"restart","target":"web"}`, ad); r.StatusCode != 502 {
		t.Errorf("restart of a normal process = %d", r.StatusCode)
	}
	// flush and save are not control actions on the watched process
	if r := do(t, srv, "POST", "/api/servers/win1/command", `{"action":"flush","target":"billing"}`, ad); r.StatusCode == 400 {
		t.Errorf("flush must not be refused as monitor-only: %s", bodyOf(r))
	}
}
