package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func useFakeClock(a *auth) *fakeClock {
	c := &fakeClock{t: time.Now()}
	a.clock = c.Now
	return c
}

type akEnv struct {
	srv *httptest.Server
	api *API
	clk *fakeClock
	adm authz
}

func newAKEnv(t *testing.T) *akEnv {
	srv, api, _ := newAPI(t)
	return &akEnv{srv: srv, api: api, clk: useFakeClock(api.auth), adm: authz{cookie: mkSession(t, api, readyAdmin(t, api))}}
}

// create makes a key through the admin API and returns id and secret.
func (e *akEnv) create(t *testing.T, body string) (int64, string) {
	t.Helper()
	r := do(t, e.srv, "POST", "/api/agent-keys", body, e.adm)
	var out struct {
		Key  string
		Info struct{ ID int64 }
	}
	b := bodyOf(r)
	if r.StatusCode != 200 || json.Unmarshal([]byte(b), &out) != nil || !strings.HasPrefix(out.Key, "pm2go_ak_") {
		t.Fatalf("create = %d %s", r.StatusCode, b)
	}
	return out.Info.ID, out.Key
}

func (e *akEnv) dial(key string) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	if key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(e.srv.URL, "http")+"/agent/ws", h)
}

func (e *akEnv) hello(t *testing.T, key, machine string) *websocket.Conn {
	t.Helper()
	c, _, err := e.dial(key)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	b, _ := json.Marshal(common.Hello{Machine: machine, Hostname: "h", OS: "linux", CPUCount: 1})
	if err := c.WriteJSON(common.Envelope{Type: common.MsgHello, Data: b}); err != nil {
		t.Fatal(err)
	}
	return c
}

// closedWith waits for the hub to close c and returns the close error text.
func closedWith(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return err.Error()
		}
	}
}

func (e *akEnv) waitConnected(t *testing.T, id int64) {
	t.Helper()
	waitFor(t, "agent attached", func() bool { return e.api.reg.connectedKeys()[id] > 0 })
}

func (e *akEnv) auditHas(t *testing.T, action, detail string) bool {
	rows, _ := e.api.store.ListAudit(AuditFilter{Action: action, Limit: 200})
	for _, r := range rows {
		if strings.Contains(r.Detail, detail) {
			return true
		}
	}
	return false
}

func (e *akEnv) status(t *testing.T, id int64) string {
	k, err := e.api.store.GetAgentKey(id)
	if err != nil {
		t.Fatal(err)
	}
	return k.Status(e.clk.Now().UnixMilli())
}

func TestAgentKeyHashedAndBoundOnFirstUse(t *testing.T) {
	e := newAKEnv(t)
	id, key := e.create(t, `{"name":"web-1"}`)
	var stored string
	if err := e.api.store.db.QueryRow(`SELECT key_hash FROM agent_keys WHERE id=?`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == key || strings.Contains(stored, key) || stored != sha256Hex(key) {
		t.Fatalf("key not hashed at rest: %q", stored)
	}
	c := e.hello(t, key, "web-1")
	e.waitConnected(t, id)
	k, _ := e.api.store.GetAgentKey(id)
	if k.BoundMachine != "web-1" || k.LastUsedAt == 0 || k.LastIP == "" {
		t.Fatalf("after first use: %+v", k)
	}
	c.Close()
	// reconnect with the same name works, another name is refused with a clear close reason
	waitFor(t, "detach", func() bool { return e.api.reg.connectedKeys()[id] == 0 })
	e.hello(t, key, "web-1")
	e.waitConnected(t, id)
	other := e.hello(t, key, "db-9")
	msg := closedWith(t, other)
	if !strings.Contains(msg, "bound to machine") || !strings.Contains(msg, "web-1") {
		t.Fatalf("refusal = %q", msg)
	}
	if !e.auditHas(t, "agentkey.auth", "refused") {
		t.Fatal("no audit row for the wrong-machine refusal")
	}
}

func TestAgentKeyPreBoundMachine(t *testing.T) {
	e := newAKEnv(t)
	id, key := e.create(t, `{"name":"only-db","bound_machine":"db-1"}`)
	if msg := closedWith(t, e.hello(t, key, "web-1")); !strings.Contains(msg, "bound to machine") {
		t.Fatalf("pre-bound key accepted another machine: %q", msg)
	}
	e.hello(t, key, "db-1")
	e.waitConnected(t, id)
}

func TestAgentKeyWrongRevokedExpiredAreRefusedAndAudited(t *testing.T) {
	e := newAKEnv(t)
	idRev, revoked := e.create(t, `{"name":"gone"}`)
	_, expiring := e.create(t, `{"name":"short","expires_days":1}`)
	if r := do(t, e.srv, "POST", fmt.Sprintf("/api/agent-keys/%d/revoke", idRev), "", e.adm); r.StatusCode != 200 {
		t.Fatalf("revoke = %d", r.StatusCode)
	}
	e.clk.Advance(48 * time.Hour)
	for name, tc := range map[string]struct{ key, reason string }{
		"wrong":   {"pm2go_ak_nope-nope-nope", "wrong"},
		"revoked": {revoked, "revoked"},
		"expired": {expiring, "expired"},
	} {
		e.clk.Advance(time.Hour) // clear the per-IP back-off between tries
		_, resp, err := e.dial(tc.key)
		if err == nil || resp == nil || resp.StatusCode != 401 {
			t.Fatalf("%s: err=%v resp=%v, want 401", name, err, resp)
		}
		if !e.auditHas(t, "agentkey.auth", tc.reason) {
			t.Errorf("%s: no audit row with reason %q", name, tc.reason)
		}
	}
	// profile upload takes the same path
	e.clk.Advance(time.Hour)
	req, _ := http.NewRequest("PUT", e.srv.URL+"/agent/profiles?job=x", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+revoked)
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 401 {
		t.Fatalf("upload with revoked key = %d", r.StatusCode)
	}
}

func TestAgentKeyRevokeDisconnectsAtOnce(t *testing.T) {
	e := newAKEnv(t)
	id, key := e.create(t, `{"name":"w"}`)
	c := e.hello(t, key, "w")
	e.waitConnected(t, id)
	r := do(t, e.srv, "POST", fmt.Sprintf("/api/agent-keys/%d/revoke", id), "", e.adm)
	if r.StatusCode != 200 || !strings.Contains(bodyOf(r), `"disconnected":1`) {
		t.Fatalf("revoke = %d", r.StatusCode)
	}
	if msg := closedWith(t, c); !strings.Contains(msg, "revoked") {
		t.Fatalf("close reason = %q", msg)
	}
	e.clk.Advance(time.Hour)
	if _, resp, err := e.dial(key); err == nil || resp.StatusCode != 401 {
		t.Fatal("revoked key dialled again")
	}
	if !e.auditHas(t, "agentkey.revoke", "disconnected=1") {
		t.Fatal("no revoke audit row")
	}
}

func TestAgentKeyRotateGracePeriod(t *testing.T) {
	e := newAKEnv(t)
	id, oldKey := e.create(t, `{"name":"rot"}`)
	e.hello(t, oldKey, "rot-host")
	e.waitConnected(t, id)
	r := do(t, e.srv, "POST", fmt.Sprintf("/api/agent-keys/%d/rotate", id), `{"grace_minutes":30}`, e.adm)
	var out struct {
		Key  string
		Info struct{ ID int64 }
	}
	if err := json.Unmarshal([]byte(bodyOf(r)), &out); err != nil || r.StatusCode != 200 || out.Key == oldKey {
		t.Fatalf("rotate = %d %v", r.StatusCode, err)
	}
	if e.status(t, id) != "retiring" {
		t.Fatalf("old key status = %s", e.status(t, id))
	}
	// inside the grace period both keys connect; the new one inherits the binding
	e.clk.Advance(29 * time.Minute)
	e.hello(t, oldKey, "rot-host")
	e.hello(t, out.Key, "rot-host")
	if msg := closedWith(t, e.hello(t, out.Key, "elsewhere")); !strings.Contains(msg, "bound") {
		t.Fatalf("rotated key lost its binding: %q", msg)
	}
	// after it, the old key is expired and the new one keeps working
	e.clk.Advance(2 * time.Minute)
	if _, resp, err := e.dial(oldKey); err == nil || resp.StatusCode != 401 {
		t.Fatal("old key still valid after the grace period")
	}
	e.clk.Advance(time.Hour)
	e.hello(t, out.Key, "rot-host")
	if r := do(t, e.srv, "POST", fmt.Sprintf("/api/agent-keys/%d/rotate", id), `{}`, e.adm); r.StatusCode != 409 {
		t.Fatalf("rotating an expired key = %d, want 409", r.StatusCode)
	}
	// grace 0 revokes the old key and disconnects it at once
	id2 := out.Info.ID
	e.waitConnected(t, id2)
	r = do(t, e.srv, "POST", fmt.Sprintf("/api/agent-keys/%d/rotate", id2), `{"grace_minutes":0}`, e.adm)
	if r.StatusCode != 200 || e.status(t, id2) != "revoked" {
		t.Fatalf("rotate without grace: %d %s", r.StatusCode, e.status(t, id2))
	}
	if !e.auditHas(t, "agentkey.rotate", "grace_minutes=30") {
		t.Fatal("no rotate audit row")
	}
}

func TestAgentKeyExpiryWhileConnected(t *testing.T) {
	old := agentKeyRecheck
	agentKeyRecheck = 10 * time.Millisecond
	t.Cleanup(func() { agentKeyRecheck = old })
	e := newAKEnv(t)
	id, key := e.create(t, `{"name":"x","expires_days":1}`)
	c := e.hello(t, key, "x")
	e.waitConnected(t, id)
	e.clk.Advance(25 * time.Hour)
	if msg := closedWith(t, c); !strings.Contains(msg, "expired") {
		t.Fatalf("close reason = %q", msg)
	}
}

func TestLegacyAgentKeyUntilDisabled(t *testing.T) {
	e := newAKEnv(t)
	c := e.hello(t, "key", "old-box") // the shared key from config
	waitFor(t, "legacy agent attached", func() bool { return e.api.reg.connectedKeys()[legacyKeyID] > 0 })
	r := do(t, e.srv, "GET", "/api/agent-keys", "", e.adm)
	if b := bodyOf(r); !strings.Contains(b, `"legacy":{"connected":1`) || !strings.Contains(b, `"enabled":true`) {
		t.Fatalf("list = %s", b)
	}
	if r := do(t, e.srv, "PUT", "/api/agent-keys/legacy", `{"enabled":false}`, e.adm); r.StatusCode != 200 {
		t.Fatalf("disable = %d", r.StatusCode)
	}
	if msg := closedWith(t, c); !strings.Contains(msg, "disabled") {
		t.Fatalf("close reason = %q", msg)
	}
	e.clk.Advance(time.Hour)
	if _, resp, err := e.dial("key"); err == nil || resp.StatusCode != 401 {
		t.Fatal("legacy key accepted while disabled")
	}
	if !e.auditHas(t, "agentkey.auth", "legacy-disabled") || !e.auditHas(t, "agentkey.legacy", "enabled=false") {
		t.Fatal("missing audit rows")
	}
	if r := do(t, e.srv, "PUT", "/api/agent-keys/legacy", `{"enabled":true}`, e.adm); r.StatusCode != 200 {
		t.Fatal("re-enable failed")
	}
	e.hello(t, "key", "old-box")
	// info hides the legacy key once it is off
	do(t, e.srv, "PUT", "/api/agent-keys/legacy", `{"enabled":false}`, e.adm)
	if b := bodyOf(do(t, e.srv, "GET", "/api/settings/info", "", e.adm)); strings.Contains(b, `"key"`) || !strings.Contains(b, `"legacy_agent_key_enabled":false`) {
		t.Fatalf("info = %s", b)
	}
}

func TestFailedAgentAuthBackoffPerIP(t *testing.T) {
	e := newAKEnv(t)
	_, good := e.create(t, `{"name":"g"}`)
	_, resp, _ := e.dial("pm2go_ak_bad")
	if resp.StatusCode != 401 {
		t.Fatalf("first failure = %d", resp.StatusCode)
	}
	if _, resp, _ = e.dial("pm2go_ak_bad2"); resp.StatusCode != 429 {
		t.Fatalf("second failure inside the window = %d, want 429", resp.StatusCode)
	}
	// the dashboard login is not affected by agent failures
	if r := do(t, e.srv, "POST", "/api/login", `{"username":"admin","password":"admin-changed-1"}`, authz{}); r.StatusCode == 429 {
		t.Fatal("agent failures blocked the dashboard login")
	}
	// a valid key is never throttled (hosts behind one NAT address)
	c, _, err := e.dial(good)
	if err != nil {
		t.Fatalf("valid key refused during back-off: %v", err)
	}
	c.Close()
	e.clk.Advance(time.Minute)
	if _, resp, _ = e.dial("pm2go_ak_bad3"); resp.StatusCode != 401 {
		t.Fatalf("after the window = %d, want 401", resp.StatusCode)
	}
	rows, _ := e.api.store.ListAudit(AuditFilter{Action: "agentkey.auth", Limit: 50})
	if len(rows) != 2 { // the 429 answer writes no audit row
		t.Fatalf("audit rows = %d, want 2", len(rows))
	}
}

func TestUploadWithKeyBoundToAnotherMachine(t *testing.T) {
	srv, api := newProfileAPI(t)
	clk := useFakeClock(api.auth)
	_, key, err := api.store.CreateAgentKey("other", "box2", "t", 0, clk.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	j, _ := api.profiles.StartJob(ProfileJob{Server: "box1", Proc: "api", Kind: "heap"})
	q := "job=" + j.ID + "&machine=box1&proc=api&kind=heap&pid=5"
	if r := upload(t, srv, key, q, mkProfile(t)); r.StatusCode != 403 {
		t.Fatalf("upload with a key bound to box2 = %d, want 403", r.StatusCode)
	}
	if rows, _ := api.store.ListAudit(AuditFilter{Action: "agentkey.auth"}); len(rows) != 1 || rows[0].Success {
		t.Fatalf("audit = %+v", rows)
	}
}

// No secret may appear in any response, in the audit log or in the log output.
func TestAgentKeySecretsNeverLeak(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logs.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	e := newAKEnv(t)
	idA, a := e.create(t, `{"name":"a"}`)
	_, b := e.create(t, `{"name":"b"}`)
	secrets := []string{a, b, "key"} // "key" is the legacy shared key of newAPI
	e.hello(t, a, "a")
	e.waitConnected(t, idA)
	e.dial("pm2go_ak_" + strings.Repeat("z", 20))
	do(t, e.srv, "POST", fmt.Sprintf("/api/agent-keys/%d/rotate", idA), `{}`, e.adm)
	var bodies []string
	for _, p := range []string{"/api/agent-keys", "/api/audit?limit=500", "/api/servers", "/api/events"} {
		bodies = append(bodies, bodyOf(do(t, e.srv, "GET", p, "", e.adm)))
	}
	v := authz{cookie: mkSession(t, e.api, mkUser(t, e.api, "v", roleViewer))}
	vb := bodyOf(do(t, e.srv, "GET", "/api/agent-keys", "", v))
	bodies = append(bodies, vb)
	if strings.Contains(vb, "last_ip") || strings.Contains(vb, "prefix") || strings.Contains(vb, "bound_machine") {
		t.Fatalf("viewer sees more than names: %s", vb)
	}
	rotated := bodyOf(do(t, e.srv, "GET", "/api/audit?limit=500", "", e.adm))
	mu.Lock()
	bodies = append(bodies, logs.String(), rotated)
	mu.Unlock()
	for _, body := range bodies {
		for _, s := range secrets[:2] {
			if strings.Contains(body, s) {
				t.Fatalf("secret %q… leaked", s[:12])
			}
		}
	}
	// the legacy key may be shown to admins only in settings/info, never to a viewer or elsewhere
	if strings.Contains(vb, `"key"`) || strings.Contains(bodies[0], `"key":"key"`) {
		t.Fatal("legacy key leaked")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestAgentKeysNeedASessionAndValidInput(t *testing.T) {
	e := newAKEnv(t)
	tok := authz{bearer: mkToken(t, e.api, "admin", roleAdmin)}
	if r := do(t, e.srv, "POST", "/api/agent-keys", `{"name":"x"}`, tok); r.StatusCode != 403 {
		t.Fatalf("API token created an agent key: %d", r.StatusCode)
	}
	for _, body := range []string{`{}`, `{"name":""}`, `{"name":"x","expires_days":-1}`, `{"name":"x","bound_machine":"a\nb"}`, `{"name":"x","bound_machine":"` + strings.Repeat("m", 101) + `"}`} {
		if r := do(t, e.srv, "POST", "/api/agent-keys", body, e.adm); r.StatusCode != 400 {
			t.Errorf("%s = %d, want 400", body, r.StatusCode)
		}
	}
	if r := do(t, e.srv, "POST", "/api/agent-keys/999/revoke", "", e.adm); r.StatusCode != 404 {
		t.Fatalf("revoke unknown = %d", r.StatusCode)
	}
	if r := do(t, e.srv, "POST", "/api/agent-keys/1/rotate", `{"grace_minutes":-5}`, e.adm); r.StatusCode != 400 {
		t.Fatalf("negative grace = %d", r.StatusCode)
	}
}

func TestMigrationTenCreatesAgentKeysAndLegacyDefaultsOn(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=10`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 10 recorded %d times (%v)", n, err)
	}
	if !s.LegacyAgentKeyEnabled() {
		t.Fatal("legacy key must default to on for upgraded databases")
	}
}

func TestFirstRunPrintsAKeyAndTurnsLegacyOff(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rd, wr, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = wr
	err = firstRunKeys(s, Config{AdminPassword: "pw1"}, "/h")
	os.Stdout = old
	wr.Close()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.ReadFrom(rd)
	out := buf.String()
	if !strings.Contains(out, "agent key: pm2go_ak_") || !strings.Contains(out, "initial admin password") {
		t.Fatalf("first-run output:\n%s", out)
	}
	if s.LegacyAgentKeyEnabled() {
		t.Fatal("legacy key still on for a new install")
	}
	keys, _ := s.ListAgentKeys()
	if len(keys) != 1 || keys[0].Name != "first-host" {
		t.Fatalf("keys = %+v", keys)
	}
}
