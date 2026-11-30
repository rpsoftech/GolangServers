package hub

import (
	"fmt"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// MinAgentProtocol is the oldest agent protocol the hub fully supports. Agents
// below it still connect (the hello is accepted) but are flagged in the server
// list and raise the info alert of type protocol_old. Agents that do not send
// a protocol (builds before the field existed) count as protocol 1.
const MinAgentProtocol = 2

// legacyProtocol is what a hello without the protocol field means.
const legacyProtocol = 1

// ProtocolOf returns the protocol version a hello announces.
func ProtocolOf(h common.Hello) int {
	if h.Protocol <= 0 {
		return legacyProtocol
	}
	return h.Protocol
}

// skewOf describes how the agent of a server relates to this hub.
// "" = compatible, "older" = agent protocol below MinAgentProtocol,
// "newer" = agent speaks a protocol newer than this hub (hub should update).
func skewOf(h common.Hello) string {
	switch p := ProtocolOf(h); {
	case p < MinAgentProtocol:
		return "older"
	case p > common.ProtocolVersion:
		return "newer"
	}
	return ""
}

// skewText is the human text for the badge tooltip and the alert detail.
func skewText(h common.Hello) string {
	switch skewOf(h) {
	case "older":
		return fmt.Sprintf("agent protocol %d is older than the hub minimum %d: update pm2go on this host", ProtocolOf(h), MinAgentProtocol)
	case "newer":
		return fmt.Sprintf("agent protocol %d is newer than this hub (%d): update the hub", ProtocolOf(h), common.ProtocolVersion)
	}
	return ""
}

// observeProtocol is the alert observation for a protocol_old rule.
func observeProtocol(r *Rule, sv ServerState) observation {
	return observation{server: sv.Name, hit: sv.Online && skewOf(sv.Hello) == "older", value: float64(ProtocolOf(sv.Hello)),
		detail: skewText(sv.Hello)}
}

// ensureProtocolRule adds the default info rule once, on new and existing
// hubs alike, unless a rule of that type exists (a deleted default comes back
// only if no protocol_old rule is left, so delete it by disabling instead).
func (e *Engine) ensureProtocolRule() error {
	for _, r := range e.Rules() {
		if r.Type == TypeProtocolOld {
			return nil
		}
	}
	_, err := e.AddRule(Rule{Name: "Agent protocol outdated", Enabled: true, Level: "info", Type: TypeProtocolOld, NotifyResolved: true})
	return err
}
