package hub

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func lf(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }

// The embedded script must be the packaged one (go:embed cannot reach ../packaging).
func TestInstallScriptCopyMatches(t *testing.T) {
	want, err := os.ReadFile("../packaging/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lf(want), lf(installScript)) {
		t.Fatal("hub/installscript/install.sh differs from packaging/install.sh: copy packaging/install.sh over it")
	}
}

func TestInstallPS1CopyMatches(t *testing.T) {
	want, err := os.ReadFile("../packaging/install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lf(want), lf(installPS1)) {
		t.Fatal("hub/installscript/install.ps1 differs from packaging/install.ps1: copy packaging/install.ps1 over it")
	}
}

func TestWindowsAddServerCommand(t *testing.T) {
	e := newAKEnv(t)
	r := do(t, e.srv, "POST", "/api/servers/add", `{"machine":"win-1","os":"windows","expires_days":1,"version":"pm2go-v1.2.3"}`, e.adm)
	var out addResp
	b := bodyOf(r)
	if r.StatusCode != 200 || json.Unmarshal([]byte(b), &out) != nil {
		t.Fatalf("status %d: %s", r.StatusCode, b)
	}
	for _, want := range []string{"Tls12", "Invoke-RestMethod -UseBasicParsing '" + out.Hub + "/install.ps1'", "-Hub '" + out.Hub + "'", "-Key '" + out.Key + "'", "-Name 'win-1'", "-Version 'pm2go-v1.2.3'"} {
		if !strings.Contains(out.Command, want) {
			t.Errorf("command lacks %q:\n%s", want, out.Command)
		}
	}
	if strings.Contains(out.Command, "sudo") || strings.Contains(out.Command, "curl") {
		t.Errorf("a Windows command must not use sudo or curl:\n%s", out.Command)
	}
	if r := do(t, e.srv, "POST", "/api/servers/add", `{"machine":"x","os":"plan9"}`, e.adm); r.StatusCode != 400 {
		t.Errorf("unknown os: status %d", r.StatusCode)
	}
}

func TestPsQuote(t *testing.T) {
	if got := psQuote("it's"); got != "'it''s'" {
		t.Fatalf("psQuote = %s", got)
	}
}

func TestInstallPS1ServedPublicly(t *testing.T) {
	e := newAKEnv(t)
	r := do(t, e.srv, "GET", "/install.ps1", "", authz{})
	if r.StatusCode != 200 || !strings.Contains(bodyOf(r), "SupportsShouldProcess") {
		t.Fatalf("status %d", r.StatusCode)
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
}

func TestInstallScriptServedPublicly(t *testing.T) {
	e := newAKEnv(t)
	r := do(t, e.srv, "GET", "/install.sh", "", authz{})
	if r.StatusCode != 200 || !strings.HasPrefix(bodyOf(r), "#!/bin/sh") {
		t.Fatalf("GET /install.sh = %d", r.StatusCode)
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/x-shellscript") {
		t.Fatalf("content type %q", ct)
	}
}

type addResp struct {
	Command, Key, Hub string
	Info              struct{ ID int64 }
}

func TestAddServerCreatesKeyCommandAndAudit(t *testing.T) {
	e := newAKEnv(t)
	r := do(t, e.srv, "POST", "/api/servers/add", `{"machine":"web-1","expires_days":30}`, e.adm)
	b := bodyOf(r)
	var out addResp
	if r.StatusCode != 200 || json.Unmarshal([]byte(b), &out) != nil {
		t.Fatalf("add = %d %s", r.StatusCode, b)
	}
	if !strings.HasPrefix(out.Key, "pm2go_ak_") || !strings.HasPrefix(out.Hub, "http://127.0.0.1:") {
		t.Fatalf("key/hub: %+v", out)
	}
	want := "curl -fsSL '" + out.Hub + "/install.sh' | sudo sh -s -- --hub '" + out.Hub + "' --key '" + out.Key + "' --name 'web-1'"
	if out.Command != want {
		t.Fatalf("command\n got %s\nwant %s", out.Command, want)
	}
	// the key works and is bound to the machine name
	c := e.hello(t, out.Key, "web-1")
	e.waitConnected(t, out.Info.ID)
	c.Close()
	k, _ := e.api.store.GetAgentKey(out.Info.ID)
	if k.BoundMachine != "web-1" || k.Name != "web-1" || k.ExpiresAt == 0 {
		t.Fatalf("stored key: %+v", k)
	}
	// audit entry without the secret
	if !e.auditHas(t, "server.add", "key_id=") {
		t.Fatal("no server.add audit entry")
	}
	rows, _ := e.api.store.ListAudit(AuditFilter{Limit: 200})
	for _, row := range rows {
		if strings.Contains(row.Detail+row.Target, out.Key) {
			t.Fatalf("key leaked into audit: %+v", row)
		}
	}
}

func TestAddServerOptions(t *testing.T) {
	e := newAKEnv(t)
	post := func(body string) (int, addResp) {
		r := do(t, e.srv, "POST", "/api/servers/add", body, e.adm)
		var out addResp
		json.Unmarshal([]byte(bodyOf(r)), &out)
		return r.StatusCode, out
	}
	code, out := post(`{"machine":"db.1","sudo":false,"version":"v1.2.3"}`)
	if code != 200 || !strings.Contains(out.Command, "| sh -s -- ") || !strings.HasSuffix(out.Command, "--version 'v1.2.3'") {
		t.Fatalf("%d %s", code, out.Command)
	}
	e.api.cfg.PublicURL = "https://hub.example.com/"
	_, out = post(`{"machine":"web-2"}`)
	if out.Hub != "https://hub.example.com" || !strings.Contains(out.Command, "'https://hub.example.com/install.sh'") {
		t.Fatalf("public url not used: %+v", out)
	}
	e.api.cfg.PublicURL = "https://x.example.com/'; rm -rf /; '"
	if code, _ = post(`{"machine":"web-3"}`); code != 400 {
		t.Fatalf("unsafe public_url accepted: %d", code)
	}
	e.api.cfg.PublicURL = ""
	for _, bad := range []string{`{}`, `{"machine":""}`, `{"machine":"a b"}`, `{"machine":"a';id;'"}`, `{"machine":"-x"}`,
		`{"machine":"` + strings.Repeat("a", 64) + `"}`, `{"machine":"ok","expires_days":-1}`, `{"machine":"ok","version":"x; id"}`} {
		if code, _ = post(bad); code != 400 {
			t.Fatalf("%s accepted: %d", bad, code)
		}
	}
	n, _ := e.api.store.ListAgentKeys()
	if len(n) != 2 { // only the two good keys exist (db.1, web-2)
		t.Fatalf("keys after refusals = %d", len(n))
	}
}

func TestAddServerAdminSessionOnly(t *testing.T) {
	e := newAKEnv(t)
	op := authz{cookie: mkSession(t, e.api, mkUser(t, e.api, "oper", roleOperator))}
	if r := do(t, e.srv, "POST", "/api/servers/add", `{"machine":"web-1"}`, op); r.StatusCode != 403 {
		t.Fatalf("operator = %d", r.StatusCode)
	}
	if r := do(t, e.srv, "POST", "/api/servers/add", `{"machine":"web-1"}`, authz{}); r.StatusCode != 401 {
		t.Fatalf("anonymous = %d", r.StatusCode)
	}
	// an API token (even an admin's) cannot mint keys
	tok := do(t, e.srv, "POST", "/api/tokens", `{"name":"t"}`, e.adm)
	var tr struct{ Token string }
	json.Unmarshal([]byte(bodyOf(tok)), &tr)
	if r := do(t, e.srv, "POST", "/api/servers/add", `{"machine":"web-1"}`, authz{bearer: tr.Token}); r.StatusCode == 200 {
		t.Fatal("api token created a host key")
	}
}
