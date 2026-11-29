package hub

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// updateRoutes registers the update routes (called from API.Handler). Roles:
// viewing is viewer; check and apply on one host are operator; force, another
// channel, rollback, policy and every rollout action are admin.
func (a *API) updateRoutes(mux *http.ServeMux, viewer, operator, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/updates", viewer(a.updatesOverview))
	mux.HandleFunc("POST /api/updates/refresh", operator(a.updatesRefresh))
	mux.HandleFunc("GET /api/updates/rollouts", viewer(a.rolloutList))
	mux.HandleFunc("GET /api/updates/rollouts/{id}", viewer(a.rolloutGet))
	mux.HandleFunc("POST /api/updates/rollouts", admin(a.rolloutStart))
	mux.HandleFunc("POST /api/updates/rollouts/{id}/abort", admin(a.rolloutAbort))
	mux.HandleFunc("POST /api/servers/{name}/update/check", operator(a.updateCheck))
	mux.HandleFunc("POST /api/servers/{name}/update/apply", operator(a.updateApply))
	mux.HandleFunc("POST /api/servers/{name}/update/rollback", admin(a.updateRollback))
	mux.HandleFunc("PUT /api/servers/{name}/update/policy", admin(a.updatePolicy))
}

func (a *API) updatesOverview(w http.ResponseWriter, r *http.Request) {
	ro := a.reg.Rollouts()
	writeJSON(w, map[string]any{
		"hub_version": Version,
		"hosts":       a.reg.Updates(),
		"latest":      a.reg.LatestAll(),
		"active":      ro.Active(),
		"rollouts":    ro.List(10),
		"channels":    common.UpdateChannels,
	})
}

func (a *API) updatesRefresh(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	n := a.reg.RefreshLatest(ctx)
	writeJSON(w, map[string]any{"ok": true, "lookups": n, "latest": a.reg.LatestAll()})
}

func (a *API) rolloutList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, a.reg.Rollouts().List(50))
}

func (a *API) rolloutGet(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ro, err := a.reg.Rollouts().Get(id)
	if err != nil {
		httpErr(w, 404, "unknown rollout")
		return
	}
	writeJSON(w, ro)
}

func (a *API) rolloutStart(w http.ResponseWriter, r *http.Request) {
	var req RolloutRequest
	if !readJSON(w, r, &req) {
		return
	}
	user := ""
	if p := principalOf(r); p != nil {
		user = p.User.Username
	}
	ro, err := a.reg.Rollouts().Start(req, user)
	if err != nil {
		a.audit(r, "update.rollout.start", fmt.Sprintf("v%d %s", req.Version, req.Channel), scrubUpdateText(err.Error()), false)
		httpErr(w, 400, err.Error())
		return
	}
	writeJSON(w, ro)
}

func (a *API) rolloutAbort(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	user := ""
	if p := principalOf(r); p != nil {
		user = p.User.Username
	}
	if err := a.reg.Rollouts().Abort(id, user); err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// hostVersion is the version the host runs now, for audit rows.
func (a *API) hostVersion(server string) string {
	if s, ok := a.reg.State(server); ok {
		if s.Update != nil {
			return s.Update.Version
		}
		return s.Hello.Version
	}
	return "?"
}

type updateReq struct {
	Version int                  `json:"version"`
	Channel string               `json:"channel"`
	Force   bool                 `json:"force"`
	Policy  *common.UpdatePolicy `json:"policy"`
}

func (a *API) updateCheck(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("name")
	var req updateReq
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	if req.Channel != "" && !common.ValidChannel(req.Channel) {
		httpErr(w, 400, "channel must be one of PRODUCTION, STAGING, DEVELOP")
		return
	}
	res, err := a.reg.Call(server, common.Command{Action: common.ActionUpdateCheck, Channel: req.Channel}, commandWait)
	if err == nil && !res.OK {
		err = fmt.Errorf("%s", res.Error)
	}
	if err != nil {
		a.audit(r, "update.check", server, scrubUpdateText(err.Error()), false)
		httpErr(w, 502, scrubUpdateText(err.Error()))
		return
	}
	a.audit(r, "update.check", server, "from "+a.hostVersion(server), true)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *API) updateApply(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("name")
	var req updateReq
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	if req.Channel != "" && !common.ValidChannel(req.Channel) {
		httpErr(w, 400, "channel must be one of PRODUCTION, STAGING, DEVELOP")
		return
	}
	if req.Version < 0 {
		httpErr(w, 400, "version must be a positive number")
		return
	}
	from := a.hostVersion(server)
	detail := "from v" + from
	if req.Version > 0 {
		detail += " to v" + strconv.Itoa(req.Version)
	}
	if req.Channel != "" {
		detail += " channel " + req.Channel
	}
	// Forcing a version (equal, lower or on another channel) is an admin act.
	if (req.Force || req.Channel != "") && roleRank[principalOf(r).Role] < roleRank[roleAdmin] {
		a.audit(r, "update.apply", server, detail+": denied, forcing or changing the channel requires admin", false)
		httpErr(w, 403, "forbidden: forcing a version or changing the channel requires role admin")
		return
	}
	if req.Force {
		detail += " (forced)"
	}
	res, err := a.reg.Call(server, common.Command{Action: common.ActionUpdateApply, Version: req.Version, Channel: req.Channel, Force: req.Force}, commandWait)
	if err == nil && !res.OK {
		err = fmt.Errorf("%s", res.Error)
	}
	if err != nil {
		a.audit(r, "update.apply", server, detail+": "+scrubUpdateText(err.Error()), false)
		httpErr(w, 502, scrubUpdateText(err.Error()))
		return
	}
	a.audit(r, "update.apply", server, detail+": started", true)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *API) updateRollback(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("name")
	from := a.hostVersion(server)
	res, err := a.reg.Call(server, common.Command{Action: common.ActionUpdateRollback}, commandWait)
	if err == nil && !res.OK {
		err = fmt.Errorf("%s", res.Error)
	}
	if err != nil {
		a.audit(r, "update.rollback", server, "from v"+from+": "+scrubUpdateText(err.Error()), false)
		httpErr(w, 502, scrubUpdateText(err.Error()))
		return
	}
	a.audit(r, "update.rollback", server, "from v"+from, true)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *API) updatePolicy(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("name")
	var req updateReq
	if !readJSON(w, r, &req) {
		return
	}
	if req.Policy == nil {
		httpErr(w, 400, "policy is required")
		return
	}
	pol, err := req.Policy.Validate()
	if err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	detail := fmt.Sprintf("mode=%s channel=%s window=%s min_interval=%s", pol.Mode, pol.Channel, pol.Window, pol.MinInterval)
	res, err := a.reg.Call(server, common.Command{Action: common.ActionUpdatePolicy, Policy: &pol}, commandWait)
	if err == nil && !res.OK {
		err = fmt.Errorf("%s", res.Error)
	}
	if err != nil {
		a.audit(r, "update.policy", server, detail+": "+scrubUpdateText(err.Error()), false)
		httpErr(w, 502, scrubUpdateText(err.Error()))
		return
	}
	a.audit(r, "update.policy", server, detail, true)
	writeJSON(w, map[string]bool{"ok": true})
}
