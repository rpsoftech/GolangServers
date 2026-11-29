package hub

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Admin API for per-host agent keys (docs/knowledge-base/pm2go-agent-keys.md).
// Creating, revoking and rotating mint or end credentials, so like user and
// token management they need a session, not an API token.

func (a *API) agentKeyRoutes(mux *http.ServeMux, viewer func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/agent-keys", viewer(a.listAgentKeys)) // viewers see names and state only
	mux.HandleFunc("POST /api/agent-keys", a.auth.requireSession(roleAdmin, a.createAgentKey))
	mux.HandleFunc("POST /api/agent-keys/{id}/revoke", a.auth.requireSession(roleAdmin, a.revokeAgentKey))
	mux.HandleFunc("POST /api/agent-keys/{id}/rotate", a.auth.requireSession(roleAdmin, a.rotateAgentKey))
	mux.HandleFunc("PUT /api/agent-keys/legacy", a.auth.requireSession(roleAdmin, a.setLegacyAgentKey))
}

type agentKeyView struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Connected    int    `json:"connected,omitempty"`
	Prefix       string `json:"prefix,omitempty"`
	BoundMachine string `json:"bound_machine,omitempty"`
	CreatedBy    string `json:"created_by,omitempty"`
	CreatedAt    int64  `json:"created_at,omitempty"`
	LastUsedAt   int64  `json:"last_used_at,omitempty"`
	LastIP       string `json:"last_ip,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	RotatedAt    int64  `json:"rotated_at,omitempty"`
	RevokedAt    int64  `json:"revoked_at,omitempty"`
}

func (a *API) agentKeyView(k AgentKey, now int64, admin bool, conn map[int64]int) agentKeyView {
	v := agentKeyView{ID: k.ID, Name: k.Name, Status: k.Status(now)}
	if !admin {
		return v
	}
	v.Connected = conn[k.ID]
	v.Prefix, v.BoundMachine, v.CreatedBy, v.CreatedAt = k.Prefix+"…", k.BoundMachine, k.CreatedBy, k.CreatedAt
	v.LastUsedAt, v.LastIP, v.ExpiresAt, v.RotatedAt, v.RevokedAt = k.LastUsedAt, k.LastIP, k.ExpiresAt, k.RotatedAt, k.RevokedAt
	return v
}

func (a *API) listAgentKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := a.store.ListAgentKeys()
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	admin := roleRank[principalOf(r).Role] >= roleRank[roleAdmin]
	now := a.auth.now().UnixMilli()
	conn := a.reg.connectedKeys()
	list := make([]agentKeyView, 0, len(keys))
	for _, k := range keys {
		list = append(list, a.agentKeyView(k, now, admin, conn))
	}
	legacy := map[string]any{"enabled": a.store.LegacyAgentKeyEnabled()}
	if admin {
		legacy["connected"] = conn[legacyKeyID]
		if at, ip := a.auth.seen.get(); at > 0 {
			legacy["last_used_at"], legacy["last_ip"] = at, ip
		}
	}
	writeJSON(w, map[string]any{"keys": list, "legacy": legacy})
}

// machineName trims and validates a machine name typed by an admin.
func machineName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) > maxMachineName {
		return "", false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return "", false
		}
	}
	return s, true
}

func (a *API) createAgentKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name         string `json:"name"`
		BoundMachine string `json:"bound_machine"`
		ExpiresDays  int    `json:"expires_days"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	b.Name = strings.TrimSpace(b.Name)
	if len(b.Name) == 0 || len(b.Name) > 80 {
		httpErr(w, 400, "name must be 1-80 characters")
		return
	}
	bound, ok := machineName(b.BoundMachine)
	if !ok {
		httpErr(w, 400, "bound_machine must be at most 100 characters without control characters")
		return
	}
	if b.ExpiresDays < 0 || b.ExpiresDays > 3650 {
		httpErr(w, 400, "expires_days must be between 0 (never) and 3650")
		return
	}
	now := a.auth.now()
	var exp int64
	if b.ExpiresDays > 0 {
		exp = now.Add(time.Duration(b.ExpiresDays) * 24 * time.Hour).UnixMilli()
	}
	k, secret, err := a.store.CreateAgentKey(b.Name, bound, principalOf(r).User.Username, exp, now.UnixMilli())
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "agentkey.create", k.Name, fmt.Sprintf("id=%d bound=%q expires_days=%d", k.ID, k.BoundMachine, b.ExpiresDays), true)
	writeJSON(w, map[string]any{"key": secret, "info": a.agentKeyView(k, now.UnixMilli(), true, nil)})
}

func (a *API) revokeAgentKey(w http.ResponseWriter, r *http.Request) {
	id, ok := userID(w, r)
	if !ok {
		return
	}
	k, err := a.store.GetAgentKey(id)
	if err != nil {
		httpErr(w, 404, "agent key not found")
		return
	}
	changed, err := a.store.RevokeAgentKey(id, a.auth.now().UnixMilli())
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	n := a.reg.DisconnectKey(id, agentKeyRefusal["revoked"])
	if changed {
		a.audit(r, "agentkey.revoke", k.Name, fmt.Sprintf("id=%d disconnected=%d", id, n), true)
	}
	writeJSON(w, map[string]any{"ok": true, "disconnected": n})
}

func (a *API) rotateAgentKey(w http.ResponseWriter, r *http.Request) {
	id, ok := userID(w, r)
	if !ok {
		return
	}
	var b struct {
		GraceMinutes *int `json:"grace_minutes"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	grace := 60 // default: one hour to roll the new key out
	if b.GraceMinutes != nil {
		grace = *b.GraceMinutes
	}
	if grace < 0 || grace > 7*24*60 {
		httpErr(w, 400, "grace_minutes must be between 0 (revoke the old key now) and 10080")
		return
	}
	now := a.auth.now()
	old, fresh, secret, err := a.store.RotateAgentKey(id, principalOf(r).User.Username, time.Duration(grace)*time.Minute, now.UnixMilli())
	switch err {
	case nil:
	case errNotFound:
		httpErr(w, 404, "agent key not found")
		return
	case errKeyUnusable:
		httpErr(w, 409, err.Error())
		return
	default:
		httpErr(w, 500, err.Error())
		return
	}
	n := 0
	if grace == 0 {
		n = a.reg.DisconnectKey(id, agentKeyRefusal["revoked"])
	}
	a.audit(r, "agentkey.rotate", old.Name, fmt.Sprintf("id=%d new_id=%d grace_minutes=%d disconnected=%d", id, fresh.ID, grace, n), true)
	ms := now.UnixMilli()
	writeJSON(w, map[string]any{"key": secret, "info": a.agentKeyView(fresh, ms, true, nil), "old": a.agentKeyView(old, ms, true, nil)})
}

// setLegacyAgentKey enables or disables the shared key from config.json.
// Disabling also disconnects every agent that connected with it.
func (a *API) setLegacyAgentKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Enabled bool `json:"enabled"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if err := a.store.SetLegacyAgentKeyEnabled(b.Enabled); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	n := 0
	if !b.Enabled {
		n = a.reg.DisconnectKey(legacyKeyID, agentKeyRefusal["legacy-disabled"])
	}
	a.audit(r, "agentkey.legacy", "legacy shared key", fmt.Sprintf("enabled=%v disconnected=%d", b.Enabled, n), true)
	writeJSON(w, map[string]any{"ok": true, "enabled": b.Enabled, "disconnected": n})
}
