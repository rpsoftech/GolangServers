package hub

import (
	"encoding/json"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// The route matrix and the other suites send hundreds of requests from one
// address: switch the limits off for the package. Tests of the limits set
// API.limitCfg or call rateLimit directly.
func init() { os.Setenv(envRateLimit, "off") }

// ---- rate limit: buckets and the fake clock ----

func TestRateLimiterRefillsWithTheClock(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	l := newRateLimiter(clk.Now)
	c := limitClass{perMin: 60, burst: 3} // one request per second, burst 3
	for i := 0; i < 3; i++ {
		if ok, _ := l.allow("k", c); !ok {
			t.Fatalf("request %d inside the burst was refused", i)
		}
	}
	ok, wait := l.allow("k", c)
	if ok || wait != time.Second {
		t.Fatalf("4th request: ok=%v wait=%v, want refused, 1s", ok, wait)
	}
	if ok, _ := l.allow("other", c); !ok {
		t.Fatal("another key shares the bucket")
	}
	clk.Advance(1500 * time.Millisecond)
	if ok, _ := l.allow("k", c); !ok {
		t.Fatal("one token should be back after 1.5 s")
	}
	if ok, _ := l.allow("k", c); ok {
		t.Fatal("only one token was back")
	}
	clk.Advance(time.Hour)
	for i := 0; i < 3; i++ { // refill never exceeds the burst
		if ok, _ := l.allow("k", c); !ok {
			t.Fatalf("after a long pause request %d refused", i)
		}
	}
	if ok, _ := l.allow("k", c); ok {
		t.Fatal("burst exceeded after a long pause")
	}
}

func TestRateLimiterTableIsBounded(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	l := newRateLimiter(clk.Now)
	l.max = 50
	c := limitClass{perMin: 60, burst: 1}
	for i := 0; i < 500; i++ {
		l.allow("ip"+string(rune('a'+i%26))+strings.Repeat("x", i), c)
	}
	if len(l.buckets) > 50 {
		t.Fatalf("table has %d entries, cap 50", len(l.buckets))
	}
}

func TestRateConfigFromEnv(t *testing.T) {
	env := map[string]string{envRateWrite: "40", envRateRead: "abc", envRateLogin: "0"}
	c, problems := rateConfigFromEnv(func(k string) string { return env[k] })
	if c.Off || c.Write.perMin != 40 || c.Write.burst != 10 {
		t.Fatalf("write = %+v", c.Write)
	}
	if c.Read != defaultRateConfig().Read || c.Login != defaultRateConfig().Login || len(problems) != 2 {
		t.Fatalf("bad values must keep the defaults: %+v problems=%v", c, problems)
	}
	for _, off := range []string{"off", "OFF", "0", "false"} {
		c, _ := rateConfigFromEnv(func(k string) string {
			if k == envRateLimit {
				return off
			}
			return ""
		})
		if !c.Off {
			t.Fatalf("%q should switch the limits off", off)
		}
	}
}

// ---- rate limit: middleware ----

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
}

func hit(h http.Handler, method, path, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRateLimitPerClientAndClass(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	cfg := rateConfig{Read: limitClass{60, 2}, Write: limitClass{60, 1}, Login: limitClass{6, 1}}
	h := rateLimit(cfg, false, clk.Now, okHandler())

	for i := 0; i < 2; i++ {
		if r := hit(h, "GET", "/api/servers", "1.1.1.1:5", nil); r.Code != 200 {
			t.Fatalf("read %d = %d", i, r.Code)
		}
	}
	r := hit(h, "GET", "/api/servers", "1.1.1.1:6", nil) // a new source port is the same client
	if r.Code != 429 || r.Header().Get("Retry-After") != "1" || !strings.Contains(r.Body.String(), "rate limit") {
		t.Fatalf("3rd read = %d retry-after=%q body=%s", r.Code, r.Header().Get("Retry-After"), r.Body)
	}
	if r := hit(h, "GET", "/api/servers", "2.2.2.2:5", nil); r.Code != 200 {
		t.Fatalf("another client = %d", r.Code)
	}
	// reads and writes have separate budgets
	if r := hit(h, "POST", "/api/issues/status", "1.1.1.1:5", nil); r.Code != 200 {
		t.Fatalf("write after exhausted reads = %d", r.Code)
	}
	if r := hit(h, "DELETE", "/api/logs", "1.1.1.1:5", nil); r.Code != 429 {
		t.Fatalf("2nd write = %d", r.Code)
	}
	// login is the strictest: 6 per minute is one per 10 s
	if r := hit(h, "POST", "/api/login", "1.1.1.1:5", nil); r.Code != 200 {
		t.Fatalf("login = %d", r.Code)
	}
	r = hit(h, "POST", "/api/login", "1.1.1.1:5", nil)
	if r.Code != 429 || r.Header().Get("Retry-After") != "10" {
		t.Fatalf("2nd login = %d retry-after=%q", r.Code, r.Header().Get("Retry-After"))
	}
	clk.Advance(10 * time.Second)
	if r := hit(h, "POST", "/api/login", "1.1.1.1:5", nil); r.Code != 200 {
		t.Fatalf("login after the wait = %d", r.Code)
	}
}

func TestRateLimitExemptRoutes(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	one := limitClass{60, 1}
	h := rateLimit(rateConfig{Read: one, Write: one, Login: one}, false, clk.Now, okHandler())
	for _, p := range []string{"/agent/ws", "/healthz", "/metrics", "/", "/app.js", "/agent/profiles"} {
		for i := 0; i < 5; i++ {
			if r := hit(h, "GET", p, "1.1.1.1:5", map[string]string{"Authorization": "Bearer agentkey"}); r.Code != 200 {
				t.Fatalf("%s request %d = %d, agents, health, metrics and UI files are not limited", p, i, r.Code)
			}
		}
	}
}

func TestRateLimitPerToken(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	h := rateLimit(rateConfig{Read: limitClass{60, 2}, Write: limitClass{60, 2}, Login: limitClass{60, 2}}, false, clk.Now, okHandler())
	tok := func(s string) map[string]string { return map[string]string{"Authorization": "Bearer " + s} }
	// one token used from many addresses is still one budget
	for i, addr := range []string{"1.1.1.1:1", "2.2.2.2:1"} {
		if r := hit(h, "GET", "/api/servers", addr, tok("pm2go_a")); r.Code != 200 {
			t.Fatalf("token request %d = %d", i, r.Code)
		}
	}
	if r := hit(h, "GET", "/api/servers", "3.3.3.3:1", tok("pm2go_a")); r.Code != 429 {
		t.Fatalf("3rd request of one token from a third address = %d", r.Code)
	}
	if r := hit(h, "GET", "/api/servers", "3.3.3.3:1", tok("pm2go_b")); r.Code != 200 {
		t.Fatalf("another token = %d", r.Code)
	}
}

func TestRateLimitTrustProxy(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	cfg := rateConfig{Read: limitClass{60, 1}, Write: limitClass{60, 1}, Login: limitClass{60, 1}}
	xff := func(ip string) map[string]string { return map[string]string{"X-Forwarded-For": ip} }

	trusted := rateLimit(cfg, true, clk.Now, okHandler())
	hit(trusted, "GET", "/api/servers", "10.0.0.1:1", xff("5.5.5.5"))
	if r := hit(trusted, "GET", "/api/servers", "10.0.0.1:1", xff("6.6.6.6")); r.Code != 200 {
		t.Fatal("behind a trusted proxy two forwarded clients must have two budgets")
	}
	if r := hit(trusted, "GET", "/api/servers", "10.0.0.1:1", xff("5.5.5.5")); r.Code != 429 {
		t.Fatalf("same forwarded client = %d", r.Code)
	}

	direct := rateLimit(cfg, false, clk.Now, okHandler())
	hit(direct, "GET", "/api/servers", "9.9.9.9:1", xff("5.5.5.5"))
	if r := hit(direct, "GET", "/api/servers", "9.9.9.9:1", xff("6.6.6.6")); r.Code != 429 {
		t.Fatal("without trust a forged X-Forwarded-For must not give a fresh budget")
	}
}

func TestRateLimitOff(t *testing.T) {
	h := rateLimit(rateConfig{Off: true, Read: limitClass{1, 1}}, false, nil, okHandler())
	for i := 0; i < 20; i++ {
		if r := hit(h, "GET", "/api/servers", "1.1.1.1:1", nil); r.Code != 200 {
			t.Fatalf("request %d = %d with limits off", i, r.Code)
		}
	}
}

// ---- CSRF ----

func TestCSRFProtect(t *testing.T) {
	h := csrfProtect("s3cret", okHandler())
	cookie := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookieName, Value: "sess1"}) }
	do := func(method, path string, mod func(*http.Request)) int {
		req := httptest.NewRequest(method, path, nil)
		if mod != nil {
			mod(req)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	good := csrfToken("s3cret", "sess1")
	withTok := func(tok string) func(*http.Request) {
		return func(r *http.Request) { cookie(r); r.Header.Set(csrfHeader, tok) }
	}
	cases := []struct {
		name   string
		method string
		path   string
		mod    func(*http.Request)
		want   int
	}{
		{"cookie POST without token", "POST", "/api/users", cookie, 403},
		{"cookie POST wrong token", "POST", "/api/users", withTok("nope"), 403},
		{"token of another session", "POST", "/api/users", withTok(csrfToken("s3cret", "sess2")), 403},
		{"token under another secret", "POST", "/api/users", withTok(csrfToken("other", "sess1")), 403},
		{"cookie POST right token", "POST", "/api/users", withTok(good), 200},
		{"cookie PUT without token", "PUT", "/api/users/1", cookie, 403},
		{"cookie DELETE without token", "DELETE", "/api/users/1", cookie, 403},
		{"cookie GET needs none", "GET", "/api/servers", cookie, 200},
		{"API token POST needs none", "POST", "/api/users", func(r *http.Request) { r.Header.Set("Authorization", "Bearer pm2go_x") }, 200},
		{"API token with a stray cookie", "POST", "/api/users", func(r *http.Request) { cookie(r); r.Header.Set("Authorization", "Bearer pm2go_x") }, 200},
		{"no cookie: authentication answers 401", "POST", "/api/users", nil, 200},
		{"login exempt", "POST", "/api/login", cookie, 200},
		{"logout exempt", "POST", "/api/logout", cookie, 200},
		{"agent route is not an API route", "PUT", "/agent/profiles", cookie, 200},
	}
	for _, c := range cases {
		if got := do(c.method, c.path, c.mod); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestCSRFThroughTheAPI(t *testing.T) {
	srv, api, _ := newAPI(t)
	cookie := mkSession(t, api, readyAdmin(t, api))
	body := `{"name":"x"}`

	if r := do(t, srv, "POST", "/api/issues/status", body, authz{cookie: cookie, noCSRF: true}); r.StatusCode != 403 || !strings.Contains(bodyOf(r), "csrf") {
		t.Fatalf("cookie write without token = %d", r.StatusCode)
	}
	// the token comes from /api/csrf and then works
	r := do(t, srv, "GET", "/api/csrf", "", authz{cookie: cookie})
	var out struct{ Token string }
	if r.StatusCode != 200 || json.Unmarshal([]byte(bodyOf(r)), &out) != nil || out.Token != csrfToken("secret", cookie) {
		t.Fatalf("/api/csrf = %d", r.StatusCode)
	}
	if r := do(t, srv, "POST", "/api/issues/status", body, authz{cookie: cookie}); r.StatusCode == 403 {
		t.Fatalf("cookie write with the token = %d %s", r.StatusCode, bodyOf(r))
	}
	// API tokens never need it, and cannot fetch one
	readyAdmin(t, api)
	tok := mkToken(t, api, "admin", roleAdmin)
	if r := do(t, srv, "POST", "/api/issues/status", body, authz{bearer: tok}); r.StatusCode == 403 && strings.Contains(bodyOf(r), "csrf") {
		t.Fatal("API token write was asked for a csrf token")
	}
	if r := do(t, srv, "GET", "/api/csrf", "", authz{bearer: tok}); r.StatusCode != 403 {
		t.Fatalf("/api/csrf with an API token = %d", r.StatusCode)
	}
	if r := do(t, srv, "GET", "/api/csrf", "", authz{}); r.StatusCode != 401 {
		t.Fatalf("/api/csrf without a session = %d", r.StatusCode)
	}
}

// ---- headers ----

func TestSecurityHeaders(t *testing.T) {
	h := secureHeaders(true, okHandler())
	plain := hit(h, "GET", "/", "1.1.1.1:1", nil)
	for k, want := range map[string]string{
		"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin",
	} {
		if plain.Header().Get(k) != want {
			t.Errorf("%s = %q", k, plain.Header().Get(k))
		}
	}
	for _, k := range []string{"Permissions-Policy", "Content-Security-Policy", "Cross-Origin-Opener-Policy"} {
		if plain.Header().Get(k) == "" {
			t.Errorf("%s missing", k)
		}
	}
	if !strings.Contains(plain.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Error("CSP lacks frame-ancestors")
	}
	if plain.Header().Get("Strict-Transport-Security") != "" || plain.Header().Get("Cache-Control") != "" {
		t.Error("HSTS over plain HTTP or Cache-Control on a UI file")
	}
	api := hit(h, "GET", "/api/servers", "1.1.1.1:1", map[string]string{"X-Forwarded-Proto": "https"})
	if api.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("API Cache-Control = %q", api.Header().Get("Cache-Control"))
	}
	if api.Header().Get("Strict-Transport-Security") == "" {
		t.Error("no HSTS behind a trusted HTTPS proxy")
	}
	if hit(secureHeaders(false, okHandler()), "GET", "/", "1.1.1.1:1", map[string]string{"X-Forwarded-Proto": "https"}).Header().Get("Strict-Transport-Security") != "" {
		t.Error("forwarded proto trusted without trust-proxy")
	}
}

// ---- wired into the real handler ----

func TestHandlerRateLimitsAndKeepsAgentsAndTokensWorking(t *testing.T) {
	srv, api, _ := newAPI(t)
	clk := &fakeClock{t: time.Now()}
	api.limitClock = clk.Now
	api.limitCfg = &rateConfig{Read: limitClass{60, 3}, Write: limitClass{60, 3}, Login: limitClass{60, 3}}
	// a second server on the same API picks the limits up
	srv2 := httptest.NewServer(api.Handler())
	defer srv2.Close()
	_ = srv

	admin := readyAdmin(t, api)
	cookie := mkSession(t, api, admin)
	codes := func(z authz, n int) []int {
		var out []int
		for i := 0; i < n; i++ {
			out = append(out, do(t, srv2, "GET", "/api/servers", "", z).StatusCode)
		}
		return out
	}
	got := codes(authz{cookie: cookie}, 5)
	if got[2] != 200 || got[3] != 429 || got[4] != 429 {
		t.Fatalf("session reads = %v, want 200 x3 then 429", got)
	}
	r := do(t, srv2, "GET", "/api/servers", "", authz{cookie: cookie})
	if r.Header.Get("Retry-After") == "" || r.Header.Get("X-Request-Id") == "" || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("429 headers = %v", r.Header)
	}
	clk.Advance(time.Minute)
	if got := codes(authz{cookie: cookie}, 1); got[0] != 200 {
		t.Fatalf("after a minute = %v", got)
	}
	// agents are untouched: with a budget of 3 per client, 10 agent connects all succeed
	wsURL := "ws" + strings.TrimPrefix(srv2.URL, "http") + "/agent/ws"
	for i := 0; i < 10; i++ {
		c, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Authorization": {"Bearer key"}})
		if err != nil {
			t.Fatalf("agent connect %d: %v", i, err)
		}
		c.Close()
	}
}
