package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestProtocolOfAndSkew(t *testing.T) {
	cases := []struct {
		h    common.Hello
		p    int
		skew string
	}{
		{common.Hello{}, 1, "older"}, // an agent from before the field existed
		{common.Hello{Protocol: common.ProtocolVersion}, common.ProtocolVersion, ""},
		{common.Hello{Protocol: common.ProtocolVersion + 1}, common.ProtocolVersion + 1, "newer"},
	}
	for _, c := range cases {
		if got := ProtocolOf(c.h); got != c.p {
			t.Errorf("ProtocolOf(%+v) = %d, want %d", c.h, got, c.p)
		}
		if got := skewOf(c.h); got != c.skew {
			t.Errorf("skewOf(%+v) = %q, want %q", c.h, got, c.skew)
		}
		if (skewText(c.h) != "") != (c.skew != "") {
			t.Errorf("skewText(%+v) = %q", c.h, skewText(c.h))
		}
	}
}

// TestOldAndNewAgentConnect sends a hello exactly as an agent built before the
// protocol field sends it (raw JSON, no such key) and one from a current agent.
func TestOldAndNewAgentConnect(t *testing.T) {
	srv, api, _ := newAPI(t)
	if err := api.engine.ensureProtocolRule(); err != nil { // setup starts from an empty rule set
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/agent/ws"
	hello := func(raw string) {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Authorization": {"Bearer key"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if err := conn.WriteJSON(common.Envelope{Type: common.MsgHello, Data: json.RawMessage(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	hello(`{"machine":"old","hostname":"h","os":"linux","version":"3","cpu_count":2}`)
	b, _ := json.Marshal(common.Hello{Machine: "new", Hostname: "h", OS: "linux", Version: "9", CPUCount: 2, Protocol: common.ProtocolVersion})
	hello(string(b))

	// no fixed sleep: poll until both agents are attached
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		on := 0
		for _, s := range api.reg.States() {
			if s.Online {
				on++
			}
		}
		if on == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	rec := httptest.NewRecorder()
	api.servers(rec, httptest.NewRequest("GET", "/api/servers", nil))
	var list []serverSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 2 {
		t.Fatalf("servers = %s (%v)", rec.Body.String(), err)
	}
	by := map[string]serverSummary{list[0].Name: list[0], list[1].Name: list[1]}
	if o := by["old"]; !o.Online || o.Protocol != 1 || o.Skew != "older" || o.SkewText == "" {
		t.Errorf("old agent summary = %+v", o)
	}
	if n := by["new"]; !n.Online || n.Protocol != common.ProtocolVersion || n.Skew != "" || n.SkewText != "" {
		t.Errorf("new agent summary = %+v", n)
	}

	// the protocol is stored in the persisted hello, so it survives a hub restart
	var stored string
	if err := api.store.db.QueryRow(`SELECT hello FROM servers WHERE name='new'`).Scan(&stored); err != nil || !strings.Contains(stored, `"protocol"`) {
		t.Errorf("stored hello = %q (%v)", stored, err)
	}

	// the default info rule fires for the old agent only
	api.engine.Evaluate() // first pass: pending
	api.engine.Evaluate() // second pass: firing (duration 0)
	fired := map[string]string{}
	for _, a := range api.engine.Active() {
		if a.Type == TypeProtocolOld && a.State == "firing" {
			fired[a.Server] = a.Level
		}
	}
	if len(fired) != 1 || fired["old"] != "info" {
		t.Errorf("protocol_old alerts = %v, want only old at info", fired)
	}
}

func TestEnsureProtocolRuleIsIdempotent(t *testing.T) {
	e := setup(t)
	count := func() (n int) {
		for _, r := range e.eng.Rules() {
			if r.Type == TypeProtocolOld {
				n++
			}
		}
		return
	}
	if count() != 0 { // the test helper clears the default rules
		t.Fatalf("expected an empty rule set, got %d protocol_old rules", count())
	}
	if err := e.eng.ensureProtocolRule(); err != nil || count() != 1 {
		t.Fatalf("first ensure: err=%v count=%d", err, count())
	}
	if err := e.eng.ensureProtocolRule(); err != nil || count() != 1 {
		t.Fatalf("second ensure: err=%v count=%d", err, count())
	}
}
