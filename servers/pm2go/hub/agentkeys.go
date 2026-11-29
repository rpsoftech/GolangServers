package hub

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Per-host agent keys (docs/knowledge-base/pm2go-agent-keys.md). Each host gets
// its own key. Only the SHA-256 of a key is stored, the key is shown once at
// creation. A key binds to the machine name of the first agent that uses it, so
// a copied key cannot pose as another host. The old shared key from config.json
// keeps working as a "legacy" key until an admin disables it.

const (
	agentKeyPrefix = "pm2go_ak_"
	settingLegacy  = "legacy_agent_key_enabled"
	maxMachineName = 100 // same limit as the hello check in agentWS
)

const schemaV10 = `
CREATE TABLE agent_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  prefix TEXT NOT NULL,
  key_hash TEXT NOT NULL UNIQUE,
  created_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  last_ip TEXT NOT NULL DEFAULT '',
  revoked_at INTEGER NOT NULL DEFAULT 0,
  bound_machine TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL DEFAULT 0,
  rotated_at INTEGER NOT NULL DEFAULT 0);
`

// AgentKey is the stored form of a key. The secret is never part of it.
type AgentKey struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Prefix       string `json:"prefix"`
	CreatedBy    string `json:"created_by"`
	CreatedAt    int64  `json:"created_at"`
	LastUsedAt   int64  `json:"last_used_at"`
	LastIP       string `json:"last_ip"`
	RevokedAt    int64  `json:"revoked_at"`
	BoundMachine string `json:"bound_machine"`
	ExpiresAt    int64  `json:"expires_at"`
	RotatedAt    int64  `json:"rotated_at"`
}

// Status is active, retiring (rotated, still valid until the grace period
// ends), expired or revoked, at time now (Unix milliseconds).
func (k AgentKey) Status(now int64) string {
	switch {
	case k.RevokedAt > 0:
		return "revoked"
	case k.ExpiresAt > 0 && now >= k.ExpiresAt:
		return "expired"
	case k.RotatedAt > 0:
		return "retiring"
	}
	return "active"
}

const agentKeyCols = `id, name, prefix, created_by, created_at, last_used_at, last_ip, revoked_at, bound_machine, expires_at, rotated_at`

func scanAgentKey(row interface{ Scan(...any) error }) (AgentKey, error) {
	var k AgentKey
	err := row.Scan(&k.ID, &k.Name, &k.Prefix, &k.CreatedBy, &k.CreatedAt, &k.LastUsedAt, &k.LastIP, &k.RevokedAt, &k.BoundMachine, &k.ExpiresAt, &k.RotatedAt)
	return k, err
}

func newAgentKeySecret() string { return agentKeyPrefix + randToken(32) }

// CreateAgentKey stores a new key and returns it with its secret (shown once).
func (s *Store) CreateAgentKey(name, bound, createdBy string, expiresAt, now int64) (AgentKey, string, error) {
	raw := newAgentKeySecret()
	prefix := raw[:len(agentKeyPrefix)+4]
	res, err := s.db.Exec(`INSERT INTO agent_keys(name,prefix,key_hash,created_by,created_at,bound_machine,expires_at) VALUES(?,?,?,?,?,?,?)`,
		name, prefix, sha256Hex(raw), createdBy, now, bound, expiresAt)
	if err != nil {
		return AgentKey{}, "", err
	}
	id, _ := res.LastInsertId()
	k, err := s.GetAgentKey(id)
	return k, raw, err
}

func (s *Store) GetAgentKey(id int64) (AgentKey, error) {
	k, err := scanAgentKey(s.db.QueryRow(`SELECT `+agentKeyCols+` FROM agent_keys WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return k, errNotFound
	}
	return k, err
}

// lookupAgentKey finds a key by its secret, whatever its state.
func (s *Store) lookupAgentKey(raw string) (AgentKey, bool) {
	k, err := scanAgentKey(s.db.QueryRow(`SELECT `+agentKeyCols+` FROM agent_keys WHERE key_hash=?`, sha256Hex(raw)))
	return k, err == nil
}

func (s *Store) ListAgentKeys() ([]AgentKey, error) {
	rows, err := s.db.Query(`SELECT ` + agentKeyCols + ` FROM agent_keys ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentKey{}
	for rows.Next() {
		if k, err := scanAgentKey(rows); err == nil {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}

// RevokeAgentKey marks a key revoked. changed is false when it already was.
func (s *Store) RevokeAgentKey(id, now int64) (changed bool, err error) {
	res, err := s.db.Exec(`UPDATE agent_keys SET revoked_at=? WHERE id=? AND revoked_at=0`, now, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

var errKeyUnusable = errors.New("key is revoked, expired or already rotated")

// RotateAgentKey creates a replacement with the same name, bound machine and
// expiry. The old key stays valid for grace (zero = revoked at once) and is
// marked rotated; a key that is not active cannot be rotated.
func (s *Store) RotateAgentKey(id int64, createdBy string, grace time.Duration, now int64) (old, fresh AgentKey, secret string, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	old, err = scanAgentKey(tx.QueryRow(`SELECT `+agentKeyCols+` FROM agent_keys WHERE id=?`, id))
	if err == sql.ErrNoRows {
		err = errNotFound
		return
	}
	if err != nil {
		return
	}
	if old.Status(now) != "active" {
		err = errKeyUnusable
		return
	}
	secret = newAgentKeySecret()
	prefix := secret[:len(agentKeyPrefix)+4]
	res, err := tx.Exec(`INSERT INTO agent_keys(name,prefix,key_hash,created_by,created_at,bound_machine,expires_at) VALUES(?,?,?,?,?,?,?)`,
		old.Name, prefix, sha256Hex(secret), createdBy, now, old.BoundMachine, old.ExpiresAt)
	if err != nil {
		return
	}
	newID, _ := res.LastInsertId()
	if grace <= 0 {
		_, err = tx.Exec(`UPDATE agent_keys SET revoked_at=?, rotated_at=? WHERE id=?`, now, now, id)
	} else {
		end := now + grace.Milliseconds()
		if old.ExpiresAt > 0 && old.ExpiresAt < end {
			end = old.ExpiresAt
		}
		_, err = tx.Exec(`UPDATE agent_keys SET expires_at=?, rotated_at=? WHERE id=?`, end, now, id)
	}
	if err != nil {
		return
	}
	if err = tx.Commit(); err != nil {
		return
	}
	old, _ = s.GetAgentKey(id)
	fresh, err = s.GetAgentKey(newID)
	return
}

// TouchAgentKey records a use of the key.
func (s *Store) TouchAgentKey(id int64, ip string, now int64) {
	_, _ = s.db.Exec(`UPDATE agent_keys SET last_used_at=?, last_ip=? WHERE id=?`, now, clip(ip, 64), id)
}

// BindAgentMachine ties a key to the machine name of its first connection and
// returns the machine the key is bound to (not necessarily the one asked for
// when two agents race for the same new key).
func (s *Store) BindAgentMachine(id int64, machine string) (string, error) {
	if _, err := s.db.Exec(`UPDATE agent_keys SET bound_machine=? WHERE id=? AND bound_machine=''`, machine, id); err != nil {
		return "", err
	}
	k, err := s.GetAgentKey(id)
	return k.BoundMachine, err
}

// LegacyAgentKeyEnabled reports whether the shared key from config.json is
// accepted. Absent means yes: databases from before agent keys keep working.
// A new install writes false at first start.
func (s *Store) LegacyAgentKeyEnabled() bool {
	var on bool
	if ok, err := s.GetSetting(settingLegacy, &on); err != nil || !ok {
		return true
	}
	return on
}

func (s *Store) SetLegacyAgentKeyEnabled(on bool) error { return s.PutSetting(settingLegacy, on) }

// ---- authentication ----

// agentIdent is who an authenticated agent request is: a stored key, or the
// legacy shared key (KeyID legacyKeyID).
type agentIdent struct {
	KeyID int64
	Name  string
	Bound string // machine the key is bound to at authentication time
}

const legacyKeyID int64 = -1

func (i agentIdent) legacy() bool { return i.KeyID == legacyKeyID }

type legacySeen struct {
	mu sync.Mutex
	at int64
	ip string
}

func (l *legacySeen) set(at int64, ip string) { l.mu.Lock(); l.at, l.ip = at, ip; l.mu.Unlock() }
func (l *legacySeen) get() (int64, string)    { l.mu.Lock(); defer l.mu.Unlock(); return l.at, l.ip }

func bearerOf(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// checkAgentKey resolves a secret. A non-empty reason means refusal: wrong,
// revoked, expired or legacy-disabled; name is the key's name when it is known.
func (a *auth) checkAgentKey(raw string) (id agentIdent, name, reason string) {
	now := a.now().UnixMilli()
	if strings.HasPrefix(raw, agentKeyPrefix) {
		k, ok := a.store.lookupAgentKey(raw)
		if !ok {
			return id, "", "wrong"
		}
		switch k.Status(now) {
		case "revoked":
			return id, k.Name, "revoked"
		case "expired":
			return id, k.Name, "expired"
		}
		return agentIdent{KeyID: k.ID, Name: k.Name, Bound: k.BoundMachine}, k.Name, ""
	}
	if a.cfg.AgentKey == "" || raw == "" || !eq(raw, a.cfg.AgentKey) {
		return id, "", "wrong"
	}
	if !a.store.LegacyAgentKeyEnabled() {
		return id, "legacy", "legacy-disabled"
	}
	return agentIdent{KeyID: legacyKeyID, Name: "legacy shared key"}, "legacy", ""
}

var agentKeyRefusal = map[string]string{
	"wrong":           "bad agent key",
	"revoked":         "agent key revoked: ask an admin for a new key and run pm2go link",
	"expired":         "agent key expired: ask an admin for a new key and run pm2go link",
	"legacy-disabled": "the shared agent key is disabled on this hub: use a per-host agent key (pm2go link --key pm2go_ak_...)",
}

func agentFailKey(ip string) string { return "agent|" + ip }

// agentAuth authenticates an agent request (WebSocket or profile upload). On
// failure it writes the response, counts the failure against the client IP and
// audits it. A valid key is always accepted: the per-IP back-off only silences
// repeated failures (429, no audit row), so hosts sharing a NAT address are not
// locked out by one host with a stale key.
func (a *auth) agentAuth(w http.ResponseWriter, r *http.Request) (agentIdent, bool) {
	ip := clientIP(r, a.trust)
	id, name, reason := a.checkAgentKey(bearerOf(r))
	if reason == "" {
		if id.legacy() {
			a.seen.set(a.now().UnixMilli(), ip)
		} else {
			a.store.TouchAgentKey(id.KeyID, ip, a.now().UnixMilli())
		}
		return id, true
	}
	if !a.agentFailed(ip) {
		http.Error(w, "too many failed attempts, wait a moment", http.StatusTooManyRequests)
		return id, false
	}
	target := name
	if target == "" {
		target = "unknown"
	}
	a.store.Audit(AuditEntry{User: "agent", IP: ip, Action: "agentkey.auth", Target: target, Detail: reason, Success: false})
	http.Error(w, agentKeyRefusal[reason], http.StatusUnauthorized)
	return id, false
}

// agentFailed counts a failure for ip. It returns false (and counts nothing)
// while ip is still in its back-off window.
func (a *auth) agentFailed(ip string) bool {
	k := agentFailKey(ip)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wait(k) > 0 {
		return false
	}
	a.fail(k)
	return true
}

// agentMachineOK checks the machine name against the key's binding. With bind
// set (the hello message) the first use binds the key; without it (profile
// upload) an unbound key is refused. The legacy key is not bound to anything.
func (a *auth) agentMachineOK(r *http.Request, id agentIdent, machine string, bind bool) (string, bool) {
	if id.legacy() {
		return "", true
	}
	bound := id.Bound
	if bound == "" && bind {
		var err error
		if bound, err = a.store.BindAgentMachine(id.KeyID, machine); err != nil {
			return "internal error", false
		}
	}
	if bound != "" && eq(bound, machine) {
		return "", true
	}
	ip := clientIP(r, a.trust)
	a.agentFailed(ip)
	a.store.Audit(AuditEntry{User: "agent", IP: ip, Action: "agentkey.auth", Target: id.Name,
		Detail: fmt.Sprintf("machine %q refused, key is bound to %q", clip(machine, 100), bound), Success: false})
	return fmt.Sprintf("agent key %q is bound to machine %q, not %q", id.Name, bound, clip(machine, 100)), false
}

// agentKeyUsable re-checks a stored key (revoked or expired while connected).
func (a *auth) agentKeyUsable(id agentIdent) (string, bool) {
	if id.legacy() {
		if !a.store.LegacyAgentKeyEnabled() {
			return agentKeyRefusal["legacy-disabled"], false
		}
		return "", true
	}
	k, err := a.store.GetAgentKey(id.KeyID)
	if err != nil {
		return agentKeyRefusal["wrong"], false
	}
	switch k.Status(a.now().UnixMilli()) {
	case "revoked":
		return agentKeyRefusal["revoked"], false
	case "expired":
		return agentKeyRefusal["expired"], false
	}
	return "", true
}

// ---- connected agents ----

// agentKeyRecheck is how often a connected agent's key is checked for expiry
// (a var so tests can shorten it).
var agentKeyRecheck = 15 * time.Second

// setKey records which key an attached agent authenticated with.
func (r *Registry) setKey(a *agentConn, keyID int64) {
	r.mu.Lock()
	a.keyID = keyID
	r.mu.Unlock()
}

// closeAgent ends an agent connection with a close message the agent logs.
func closeAgent(a *agentConn, reason string) {
	_ = a.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, clip(reason, 120)), time.Now().Add(2*time.Second))
	a.conn.Close()
}

// DisconnectKey closes every connection that authenticated with key id
// (legacyKeyID for the shared key) and returns how many it closed.
func (r *Registry) DisconnectKey(id int64, reason string) int {
	r.mu.Lock()
	var hit []*agentConn
	for _, a := range r.agents {
		if a.keyID == id {
			hit = append(hit, a)
		}
	}
	r.mu.Unlock()
	for _, a := range hit {
		closeAgent(a, reason)
	}
	return len(hit)
}

// connectedKeys counts live connections per key id.
func (r *Registry) connectedKeys() map[int64]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[int64]int{}
	for _, a := range r.agents {
		if a.keyID != 0 {
			out[a.keyID]++
		}
	}
	return out
}

// watchAgentKey closes the connection when its key expires or is revoked while
// connected (revoke also disconnects at once; this covers expiry and the end
// of a rotation grace period).
func (a *API) watchAgentKey(ag *agentConn, id agentIdent, every time.Duration, done <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if msg, ok := a.auth.agentKeyUsable(id); !ok {
				closeAgent(ag, msg)
				return
			}
		}
	}
}
