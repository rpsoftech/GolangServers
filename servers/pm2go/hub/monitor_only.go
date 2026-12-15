package hub

import (
	"fmt"
	"strconv"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// monitorOnlyRefusal returns why a dashboard command is refused for a
// monitor-only entry (a process or Windows service that pm2go only watches),
// or "" when the command may go to the agent. The daemon refuses the same
// actions; checking here gives the operator a clear message at once and keeps
// the audit trail free of commands that could never run. Removing an entry is
// done on the host (`pm2go delete`), not from the dashboard.
func (a *API) monitorOnlyRefusal(server string, c common.Command) string {
	switch c.Action {
	case "stop", "restart", "reload", "scale", "delete":
	default:
		return ""
	}
	st, ok := a.reg.State(server)
	if !ok || st.Snapshot == nil {
		return ""
	}
	for _, p := range st.Snapshot.Processes {
		if p.Monitor == "" {
			continue
		}
		if c.Target == p.Name || c.Target == strconv.Itoa(p.ID) {
			return fmt.Sprintf("%q is monitor-only (pm2go only watches this %s, it never starts, stops or kills it): %s is not allowed here; remove the entry on the host with `pm2go delete %s`", p.Name, p.Monitor, c.Action, p.Name)
		}
	}
	return ""
}
