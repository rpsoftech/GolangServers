package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Update returns the update engine of this daemon, nil when the manager was
// not created by Run (unit tests).
func (m *Manager) Update() *Updater { return m.upd.Load() }

// handleUpdate answers the update RPC methods of the CLI. The second result
// is false for any other method.
func (s *server) handleUpdate(req common.Request) (common.Response, bool) {
	switch req.Method {
	case common.MethodUpdateStatus, common.MethodUpdateCheck, common.MethodUpdateApply,
		common.MethodUpdateRollback, common.MethodUpdatePolicy:
	default:
		return common.Response{}, false
	}
	u := s.m.Update()
	if u == nil {
		return fail(errors.New("updates are not available")), true
	}
	var p common.UpdateParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(err), true
		}
	}
	p.Remote = false // a unix socket caller is the local user, never the hub
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	switch req.Method {
	case common.MethodUpdateStatus:
		return ok(u.Status()), true
	case common.MethodUpdateCheck:
		st, err := u.Check(ctx, p.Channel)
		if err != nil {
			return fail(err), true
		}
		return ok(st), true
	case common.MethodUpdateApply:
		if err := u.Apply(ctx, p); err != nil {
			return fail(err), true
		}
		return ok(u.Status()), true
	case common.MethodUpdateRollback:
		if err := u.Rollback(ctx, false); err != nil {
			return fail(err), true
		}
		return ok(u.Status()), true
	default:
		if p.Policy == nil {
			return fail(errors.New("policy is required")), true
		}
		st, err := u.SetPolicy(*p.Policy)
		if err != nil {
			return fail(err), true
		}
		return ok(st), true
	}
}
