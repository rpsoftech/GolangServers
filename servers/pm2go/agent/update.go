package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func (a *Agent) sendUpdateStatus() {
	if u := a.m.Update(); u != nil {
		a.send(common.MsgUpdateStatus, u.Status())
	}
}

// execUpdate runs an update command of the hub. The hub can only name a
// version number, a channel from the fixed list, a force flag and policy
// fields; they are validated here and again by the updater. No URL, path or
// command is read from the message.
func (a *Agent) execUpdate(c common.Command) (json.RawMessage, error) {
	u := a.m.Update()
	if u == nil {
		return nil, errors.New("updates are not available on this daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch c.Action {
	case common.ActionUpdateCheck:
		st, err := u.Check(ctx, c.Channel)
		if err != nil {
			return nil, err
		}
		return json.Marshal(st)
	case common.ActionUpdateApply:
		// Accepted means validated and started; progress and outcome arrive
		// as update_status messages (the download can outlast a command).
		return nil, u.ApplyAsync(common.UpdateParams{Channel: c.Channel, Version: c.Version, Force: c.Force, Remote: true})
	case common.ActionUpdateRollback:
		return nil, u.Rollback(ctx, true)
	default:
		if c.Policy == nil {
			return nil, errors.New("policy is required")
		}
		st, err := u.SetPolicy(*c.Policy)
		if err != nil {
			return nil, err
		}
		return json.Marshal(st)
	}
}
