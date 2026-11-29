package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/utility/ops/requestid"
)

// captureLogs routes the default slog logger into a buffer for one test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	if err := SetupLogging("json", "debug", &buf); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line is not JSON: %q", l)
		}
		out = append(out, m)
	}
	return out
}

func TestRequestIDAndAccessLog(t *testing.T) {
	buf := captureLogs(t)
	srv, _, _ := newAPI(t)

	// error body carries the same id as header and log line
	resp := do(t, srv, "GET", "/api/servers/nope?token=SENTINEL_QUERY", "", authz{})
	id := resp.Header.Get(requestid.Header)
	if id == "" {
		t.Fatal("no X-Request-Id header")
	}
	var body struct {
		Error     string `json:"error"`
		RequestID string `json:"request_id"`
	}
	json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != 401 || body.Error == "" || body.RequestID != id {
		t.Fatalf("status %d body %+v id %s", resp.StatusCode, body, id)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q", ct)
	}

	// an inbound id is reused
	req, _ := http.NewRequest("POST", srv.URL+"/api/login", strings.NewReader(`{"username":"x","password":"SENTINEL_BODY_PASSWORD"}`))
	req.Header.Set(requestid.Header, "client-supplied-1234")
	req.Header.Set("Content-Type", "application/json")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.Header.Get(requestid.Header) != "client-supplied-1234" {
		t.Fatalf("inbound id not reused: %q", r2.Header.Get(requestid.Header))
	}

	var seen, seenInbound bool
	for _, m := range logLines(t, buf) {
		if m["request_id"] == id {
			seen = true
			if m["route"] != "GET /api/servers/{name}" || m["status"].(float64) != 401 {
				t.Fatalf("access line %v", m)
			}
		}
		if m["request_id"] == "client-supplied-1234" {
			seenInbound = true
		}
	}
	if !seen || !seenInbound {
		t.Fatalf("access log lines missing (seen=%v inbound=%v):\n%s", seen, seenInbound, buf.String())
	}
	for _, s := range []string{"SENTINEL_QUERY", "SENTINEL_BODY_PASSWORD", "nope"} {
		if strings.Contains(buf.String(), s) {
			t.Fatalf("%q appears in the log:\n%s", s, buf.String())
		}
	}
}

func TestHealthzLoggedAtDebugOnly(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	if err := SetupLogging("json", "info", &buf); err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newAPI(t)
	do(t, srv, "GET", "/healthz", "", authz{}).Body.Close()
	if strings.Contains(buf.String(), "healthz") {
		t.Fatalf("healthz at info level: %s", buf.String())
	}
}

func TestSetupLoggingRejectsBadOptions(t *testing.T) {
	old := slog.Default()
	defer slog.SetDefault(old)
	if SetupLogging("xml", "", &bytes.Buffer{}) == nil || SetupLogging("", "loud", &bytes.Buffer{}) == nil {
		t.Fatal("bad options accepted")
	}
}

func writeCfg(t *testing.T, home string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckConfigReportsEverythingAtOnce(t *testing.T) {
	home := t.TempDir()
	writeCfg(t, home, map[string]any{
		"listen": "not-an-address", "retention_days": 99999, "public_url": "htp:/broken",
		"tls_cert": filepath.Join(home, "missing.pem"), "lisen": ":1", "trust_proxy": true,
		"log_max_mb": -5,
	})
	problems := CheckConfig(home, CheckFlags{TLS: TLSOptions{CertFile: filepath.Join(home, "missing.pem")}, Listen: "not-an-address", LogLevel: "loud", LogFormat: "xml"})
	all := strings.Join(problems, "\n")
	for _, want := range []string{`unknown key "lisen"`, `"trust_proxy" is not read from the file`, "not a valid listen address", "retention_days is 99999", "public_url", "tls_cert (--tls-cert) and tls_key (--tls-key) must be set together", "missing.pem", "log_max_mb is -5", "log level", "log format"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing problem %q in:\n%s", want, all)
		}
	}
	var out bytes.Buffer
	if err := runCheckConfig(home, CheckFlags{Listen: "bad"}, &out); err != ErrConfigInvalid || !strings.Contains(out.String(), "configuration problem(s)") {
		t.Fatalf("err=%v out=%s", err, out.String())
	}
}

func TestCheckConfigValidAndMissingFile(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	if err := runCheckConfig(home, CheckFlags{}, &out); err != nil || !strings.Contains(out.String(), "configuration ok") {
		t.Fatalf("missing file: %v %s", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "config.json")); err == nil {
		t.Fatal("--check-config created config.json")
	}
	if _, _, err := LoadConfig(home); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runCheckConfig(home, CheckFlags{Listen: "127.0.0.1:0"}, &out); err != nil {
		t.Fatalf("fresh config rejected: %v %s", err, out.String())
	}
}

func TestLoadConfigRejectsUnknownKey(t *testing.T) {
	home := t.TempDir()
	writeCfg(t, home, map[string]any{"listen": ":8080", "retention_dayz": 3})
	if _, _, err := LoadConfig(home); err == nil || !strings.Contains(err.Error(), "retention_dayz") {
		t.Fatalf("typo accepted: %v", err)
	}
}

func TestCheckConfigTrustProxyAndACME(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PMGO_TRUST_PROXY_ACK", "")
	p := strings.Join(CheckConfig(home, CheckFlags{Listen: ":8080", TrustProxy: true}), "\n")
	if !strings.Contains(p, "trust-proxy is on while the hub listens on :8080") {
		t.Fatalf("no trust proxy problem: %s", p)
	}
	if got := CheckConfig(home, CheckFlags{Listen: "127.0.0.1:8080", TrustProxy: true}); len(got) != 0 {
		t.Fatalf("loopback proxy listener rejected: %v", got)
	}
	t.Setenv("PMGO_TRUST_PROXY_ACK", "1")
	if got := CheckConfig(home, CheckFlags{Listen: ":8080", TrustProxy: true}); len(got) != 0 {
		t.Fatalf("acknowledged proxy rejected: %v", got)
	}
	p = strings.Join(CheckConfig(home, CheckFlags{Listen: ":443", TLS: TLSOptions{ACMEDomain: "https://x.example.com", ACMEHTTP: ":8081"}}), "\n")
	if !strings.Contains(p, "plain host name") || !strings.Contains(p, "port 80") {
		t.Fatalf("acme problems missing: %s", p)
	}
}

func TestCheckConfigStoredSettings(t *testing.T) {
	home := t.TempDir()
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	st.PutSetting(settingOps, OpsSettings{HeartbeatURL: "nonsense", HeartbeatInterval: 1, HeartbeatWhen: "sometimes"})
	st.PutSetting(settingChannels, []Destination{{ID: "a", Kind: KindWebhook, Name: "broken", URL: "::bad::", Enabled: true, MinLevel: "info"}})
	st.Close()
	p := strings.Join(CheckConfig(home, CheckFlags{Listen: ":8080"}), "\n")
	for _, want := range []string{"heartbeat_url", "heartbeat_interval is 1", "heartbeat_when", `alert channel "broken"`} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %q in:\n%s", want, p)
		}
	}
}

func TestOpsSettingsAPIWriteOnlyURL(t *testing.T) {
	srv, api, _ := newAPI(t)
	readyAdmin(t, api)
	admin := authz{bearer: mkToken(t, api, "admin", "admin")}
	api.ops = NewHeartbeat(api.store, func() (bool, string) { return true, "" })
	defer api.ops.Stop()
	secretURL := "https://kuma.example.com/api/push/SENTINEL_PUSH_TOKEN?status=up"
	resp := do(t, srv, "PUT", "/api/settings/ops", `{"hub_name":"staging","heartbeat_url":"`+secretURL+`","heartbeat_interval":30}`, admin)
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || strings.Contains(buf.String(), "SENTINEL_PUSH_TOKEN") || !strings.Contains(buf.String(), `"heartbeat_url_set":true`) || !strings.Contains(buf.String(), "kuma.example.com") {
		t.Fatalf("put: %d %s", resp.StatusCode, buf.String())
	}
	resp = do(t, srv, "GET", "/api/settings/ops", "", admin)
	buf.Reset()
	buf.ReadFrom(resp.Body)
	resp.Body.Close()
	if strings.Contains(buf.String(), "SENTINEL_PUSH_TOKEN") || !strings.Contains(buf.String(), `"hub_name":"staging"`) {
		t.Fatalf("get: %s", buf.String())
	}
	// audit never records the value
	rows, _ := api.store.db.Query(`SELECT detail FROM audit WHERE action='settings.ops'`)
	n := 0
	for rows.Next() {
		var d string
		rows.Scan(&d)
		n++
		if strings.Contains(d, "SENTINEL") {
			t.Fatalf("audit leaks the URL: %s", d)
		}
	}
	rows.Close()
	if n == 0 {
		t.Fatal("no audit row")
	}
	for _, bad := range []string{`{"heartbeat_url":"ftp://x"}`, `{"heartbeat_interval":2}`, `{"heartbeat_when":"never"}`, `{"hub_name":"a\nb"}`} {
		r := do(t, srv, "PUT", "/api/settings/ops", bad, admin)
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Errorf("%s accepted: %d", bad, r.StatusCode)
		}
	}
	// operators may not read or change it
	op := authz{bearer: mkToken(t, api, "admin", "operator")}
	if r := do(t, srv, "GET", "/api/settings/ops", "", op); r.StatusCode != 403 {
		t.Fatalf("operator got %d", r.StatusCode)
	}
	resp = do(t, srv, "PUT", "/api/settings/ops", `{"clear_heartbeat_url":true}`, admin)
	resp.Body.Close()
	if LoadOpsSettings(api.store).HeartbeatURL != "" {
		t.Fatal("clear did not remove the URL")
	}
}

func TestHeartbeatManagerPingsOnlyWhenHealthy(t *testing.T) {
	var hits atomicCounter
	mon := newCountingServer(t, &hits)
	st := newTestStore(t)
	healthy := &atomicBool{}
	healthy.Set(true)
	saveOpsSettings(st, OpsSettings{HeartbeatURL: mon.URL + "/api/push/TOK", HeartbeatInterval: 5, HeartbeatBackupURL: mon.URL + "/api/push/BACKUP"})
	hb := NewHeartbeat(st, func() (bool, string) {
		if healthy.Get() {
			return true, ""
		}
		return false, "database unreachable"
	})
	hb.Apply()
	defer hb.Stop()
	waitFor(t, "first heartbeat", func() bool { return hits.Get("/api/push/TOK") >= 1 })
	if s := hb.Status(); s.Main.LastOK.IsZero() || s.Main.Host == "" {
		t.Fatalf("status %+v", s)
	}
	// the backup heartbeat is sent only when the backup job asks for it
	if hits.Get("/api/push/BACKUP") != 0 {
		t.Fatal("backup pinged without a backup")
	}
	if err := hb.PingBackup(context.Background()); err != nil || hits.Get("/api/push/BACKUP") != 1 {
		t.Fatalf("backup ping: %v %d", err, hits.Get("/api/push/BACKUP"))
	}
	// direct beat while unhealthy sends nothing
	healthy.Set(false)
	before := hits.Get("/api/push/TOK")
	hb.mu.Lock()
	c := hb.main
	hb.mu.Unlock()
	c.Beat(context.Background())
	if hits.Get("/api/push/TOK") != before {
		t.Fatal("pinged while unhealthy")
	}
	if hb.Status().Main.Skipped != "database unreachable" {
		t.Fatalf("status %+v", hb.Status())
	}
}

func TestHubHealthChecks(t *testing.T) {
	e := setup(t)
	now := time.Now()
	h := hubHealth(e.store, e.reg, e.eng, nil, func() time.Time { return now })
	if ok, why := h(); ok || !strings.Contains(why, "alert engine") {
		t.Fatalf("before first tick: %v %q", ok, why)
	}
	e.eng.Evaluate()
	if ok, why := h(); !ok {
		t.Fatalf("healthy hub reported %q", why)
	}
	now = now.Add(2 * time.Minute)
	if ok, why := h(); ok || !strings.Contains(why, "alert engine") {
		t.Fatalf("stale engine: %v %q", ok, why)
	}
	e.store.Close()
	now = time.Now()
	e.eng.Evaluate()
	if ok, why := h(); ok || why != "database unreachable" {
		t.Fatalf("closed db: %v %q", ok, why)
	}
}
