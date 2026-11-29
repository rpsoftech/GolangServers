package hub

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestUpdateAPIRolesAuditAndCommandShape(t *testing.T) {
	srv, api, _ := newAPI(t)
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
	agent := connectAgent(t, srv, func(c common.Command) (common.CommandResult, bool) { return common.CommandResult{OK: true}, true })
	waitServer(t, api, "box1")
	agent.send(t, common.MsgUpdateStatus, common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true, Mode: "notify", State: "idle"})
	updEventually(t, func() bool { s, _ := api.reg.State("box1"); return s.Update != nil })

	apply := "/api/servers/box1/update/apply"
	// viewer: no
	if r := do(t, srv, "POST", apply, `{}`, viewer); r.StatusCode != 403 {
		t.Fatalf("viewer apply = %d", r.StatusCode)
	}
	// operator: plain apply of the newest version works
	if r := do(t, srv, "POST", apply, `{"version":5}`, op); r.StatusCode != 200 {
		t.Fatalf("operator apply = %d", r.StatusCode)
	}
	// operator: forcing and another channel need admin, and never reach the agent
	for _, body := range []string{`{"force":true}`, `{"channel":"PRODUCTION"}`} {
		if r := do(t, srv, "POST", apply, body, op); r.StatusCode != 403 {
			t.Fatalf("operator %s = %d", body, r.StatusCode)
		}
	}
	if r := do(t, srv, "POST", apply, `{"force":true,"version":2}`, ad); r.StatusCode != 200 {
		t.Fatalf("admin force = %d", r.StatusCode)
	}
	// input that is not a version or a channel from the list never leaves the hub
	for _, body := range []string{`{"channel":"prod"}`, `{"channel":"https://evil.example/x"}`, `{"channel":"../../etc"}`, `{"version":-1}`} {
		if r := do(t, srv, "POST", apply, body, ad); r.StatusCode != 400 {
			t.Fatalf("%s = %d, want 400", body, r.StatusCode)
		}
	}
	// extra fields (a URL, a path, a command) are ignored: the agent gets a version and a channel only
	do(t, srv, "POST", apply, `{"version":6,"url":"https://evil.example/pm2go","path":"/tmp/x","command":"rm -rf /","target":"x"}`, ad)
	if r := do(t, srv, "POST", "/api/servers/box1/update/check", ``, op); r.StatusCode != 200 {
		t.Fatalf("check = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/api/servers/box1/update/rollback", ``, op); r.StatusCode != 403 {
		t.Fatalf("operator rollback = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/api/servers/box1/update/rollback", ``, ad); r.StatusCode != 200 {
		t.Fatalf("admin rollback = %d", r.StatusCode)
	}
	pol := `{"policy":{"mode":"auto","channel":"STAGING","window":"02:00-05:00","min_interval":"1h"}}`
	if r := do(t, srv, "PUT", "/api/servers/box1/update/policy", pol, op); r.StatusCode != 403 {
		t.Fatalf("operator policy = %d", r.StatusCode)
	}
	if r := do(t, srv, "PUT", "/api/servers/box1/update/policy", pol, ad); r.StatusCode != 200 {
		t.Fatalf("admin policy = %d", r.StatusCode)
	}
	for _, bad := range []string{`{"policy":{"mode":"auto","window":"x"}}`, `{"policy":{"mode":"always"}}`, `{"policy":{"channel":"nope"}}`, `{}`} {
		if r := do(t, srv, "PUT", "/api/servers/box1/update/policy", bad, ad); r.StatusCode != 400 {
			t.Fatalf("policy %s = %d", bad, r.StatusCode)
		}
	}

	agent.mu.Lock()
	cmds := append([]common.Command{}, agent.cmds...)
	agent.mu.Unlock()
	var actions []string
	for _, c := range cmds {
		actions = append(actions, c.Action)
		if c.Target != "" || c.Config != nil || c.Name != "" || c.Args != nil {
			t.Fatalf("command carries more than an update request: %+v", c)
		}
		if c.Action == common.ActionUpdateApply && c.Version == 6 && (c.Channel != "" || c.Force) {
			t.Fatalf("extra fields leaked into the command: %+v", c)
		}
		if c.Action == common.ActionUpdatePolicy && (c.Policy == nil || c.Policy.Mode != "auto") {
			t.Fatalf("policy command = %+v", c)
		}
	}
	want := []string{"update_apply", "update_apply", "update_apply", "update_check", "update_rollback", "update_policy"}
	if strings.Join(actions, ",") != strings.Join(want, ",") {
		t.Fatalf("commands = %v, want %v", actions, want)
	}

	// audit rows: who, what, from and to
	rows, err := api.store.ListAudit(AuditFilter{Action: "update.*", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var seen = map[string]int{}
	for _, r := range rows {
		seen[r.Action+" "+r.User]++
		if r.Action == "update.apply" && r.Success && r.User == "ad" && strings.Contains(r.Detail, "forced") && !strings.Contains(r.Detail, "from v3") {
			t.Fatalf("audit lacks the from version: %+v", r)
		}
		if strings.Contains(r.Detail, "evil.example") {
			t.Fatalf("audit holds input that was ignored: %+v", r)
		}
	}
	for _, k := range []string{"update.apply op", "update.apply ad", "update.check op", "update.rollback ad", "update.policy ad"} {
		if seen[k] == 0 {
			t.Fatalf("no audit row %q in %v", k, seen)
		}
	}
	var denied int
	for _, r := range rows {
		if !r.Success && r.User == "op" && r.Action == "update.apply" {
			denied++
		}
	}
	if denied != 2 {
		t.Fatalf("denied operator attempts audited %d times, want 2", denied)
	}

	// the overview shows hosts and the hub version, and holds no secrets
	r := do(t, srv, "GET", "/api/updates", "", viewer)
	b, _ := io.ReadAll(r.Body)
	var ov struct {
		HubVersion string       `json:"hub_version"`
		Hosts      []updateView `json:"hosts"`
	}
	if err := json.Unmarshal(b, &ov); err != nil || len(ov.Hosts) != 1 || ov.Hosts[0].Version != "3" || ov.HubVersion == "" {
		t.Fatalf("overview = %s (%v)", b, err)
	}
	// the servers list carries version and chip data
	r = do(t, srv, "GET", "/api/servers", "", viewer)
	b, _ = io.ReadAll(r.Body)
	if !strings.Contains(string(b), `"version":"3"`) {
		t.Fatalf("servers list lacks the version: %s", b)
	}
}

func TestUpdateAPIOfflineHostAndRolloutRoutes(t *testing.T) {
	srv, api, _ := newAPI(t)
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
	if r := do(t, srv, "POST", "/api/servers/ghost/update/apply", `{}`, ad); r.StatusCode != 502 {
		t.Fatalf("offline apply = %d", r.StatusCode)
	}
	if rows, _ := api.store.ListAudit(AuditFilter{Action: "update.apply"}); len(rows) != 1 || rows[0].Success {
		t.Fatalf("audit = %+v", rows)
	}
	if r := do(t, srv, "POST", "/api/updates/rollouts", `{"version":2,"channel":"STAGING"}`, ad); r.StatusCode != 400 {
		t.Fatalf("rollout without hosts = %d", r.StatusCode)
	}
	if r := do(t, srv, "GET", "/api/updates/rollouts/12345", "", ad); r.StatusCode != 404 {
		t.Fatalf("unknown rollout = %d", r.StatusCode)
	}
}

func updEventually(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition never became true")
}
