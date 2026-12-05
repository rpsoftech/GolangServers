package hub

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---- fake issuer ----

const (
	testClientID     = "pm2go-client"
	testClientSecret = "s3cr3t-client-value"
)

type ssoClock struct{ ns atomic.Int64 }

func newSSOClock() *ssoClock {
	c := &ssoClock{}
	c.ns.Store(time.Now().UnixNano())
	return c
}
func (c *ssoClock) now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *ssoClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

type issuedCode struct{ nonce, challenge, redirect string }

// fakeIssuer is an in-process OpenID provider: discovery, JWKS, token endpoint.
type fakeIssuer struct {
	t   *testing.T
	srv *httptest.Server
	clk *ssoClock

	mu       sync.Mutex
	key      *rsa.PrivateKey
	kid      string
	codes    map[string]issuedCode
	user     map[string]any // claims merged over the defaults (nil value deletes)
	sign     func(c map[string]any) string
	jwksHits int
	issuer   string // what discovery reports (default: own URL)
	tokenErr string // token endpoint answers 400 with this error
}

func newFakeIssuer(t *testing.T, clk *ssoClock) *fakeIssuer {
	f := &fakeIssuer{t: t, clk: clk, codes: map[string]issuedCode{}, kid: "k1", user: map[string]any{}}
	f.key = mustRSA(t)
	f.sign = func(c map[string]any) string { return f.rs256(f.key, f.kid, c) }
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		iss := f.issuer
		f.mu.Unlock()
		if iss == "" {
			iss = f.srv.URL
		}
		json.NewEncoder(w).Encode(map[string]any{"issuer": iss, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.jwksHits++
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{rsaJWK(&f.key.PublicKey, f.kid)}})
	})
	mux.HandleFunc("/token", f.token)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func mustRSA(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func rsaJWK(p *rsa.PublicKey, kid string) map[string]any {
	return map[string]any{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(p.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(p.E)).Bytes())}
}

func jwtJoin(hdr, claims map[string]any, sign func(in string) []byte) string {
	hb, _ := json.Marshal(hdr)
	cb, _ := json.Marshal(claims)
	in := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	return in + "." + base64.RawURLEncoding.EncodeToString(sign(in))
}

func (f *fakeIssuer) rs256(k *rsa.PrivateKey, kid string, c map[string]any) string {
	return jwtJoin(map[string]any{"alg": "RS256", "kid": kid, "typ": "JWT"}, c, func(in string) []byte {
		d := sha256.Sum256([]byte(in))
		s, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, d[:])
		if err != nil {
			f.t.Fatal(err)
		}
		return s
	})
}

func (f *fakeIssuer) setKey(k *rsa.PrivateKey, kid string) {
	f.mu.Lock()
	f.key, f.kid = k, kid
	f.mu.Unlock()
}

func (f *fakeIssuer) hits() int { f.mu.Lock(); defer f.mu.Unlock(); return f.jwksHits }

// claims builds the default good claims, then applies the test's overrides.
func (f *fakeIssuer) claims(nonce string) map[string]any {
	now := f.clk.now()
	c := map[string]any{"iss": f.srv.URL, "sub": "sub-alice", "aud": testClientID, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"nonce": nonce, "email": "alice@corp.test", "email_verified": true, "groups": []string{"staff"}}
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range f.user {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

func (f *fakeIssuer) set(k string, v any) { f.mu.Lock(); f.user[k] = v; f.mu.Unlock() }
func (f *fakeIssuer) reset()              { f.mu.Lock(); f.user = map[string]any{}; f.tokenErr = ""; f.mu.Unlock() }

// authorize plays the provider's authorization endpoint: it records the request and hands back a code.
func (f *fakeIssuer) authorize(q url.Values) string {
	code := randToken(12)
	f.mu.Lock()
	f.codes[code] = issuedCode{q.Get("nonce"), q.Get("code_challenge"), q.Get("redirect_uri")}
	f.mu.Unlock()
	return code
}

func (f *fakeIssuer) token(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	id, sec, hasBasic := r.BasicAuth()
	f.mu.Lock()
	ic, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code")) // single use
	terr := f.tokenErr
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	bad := func(e string) { w.WriteHeader(400); fmt.Fprintf(w, `{"error":%q}`, e) }
	d := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	switch {
	case terr != "":
		bad(terr)
	case !ok:
		bad("invalid_grant")
	case !hasBasic || id != testClientID || sec != testClientSecret:
		bad("invalid_client")
	case r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("redirect_uri") != ic.redirect:
		bad("invalid_request")
	case base64.RawURLEncoding.EncodeToString(d[:]) != ic.challenge:
		bad("invalid_grant") // PKCE verifier does not match
	default:
		json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "access_token": "at-" + randToken(8), "id_token": f.sign(f.claims(ic.nonce))})
	}
}

// ---- hub under test and a browser ----

type ssoEnv struct {
	t   *testing.T
	srv *httptest.Server
	api *API
	iss *fakeIssuer
	clk *ssoClock
	cl  *http.Client
}

// newSSOEnv starts a hub whose public_url is its own loopback address, a fake
// issuer, and saves working settings (staff group, corp.test domain).
func newSSOEnv(t *testing.T, mod func(*OIDCSettings)) *ssoEnv {
	t.Helper()
	e := setup(t)
	clk := newSSOClock()
	srv := httptest.NewUnstartedServer(nil)
	cfg := Config{AdminPassword: "pw", AgentKey: "key", SessionSecret: "secret", RetentionDays: 1, PublicURL: "http://" + srv.Listener.Addr().String()}
	au, err := newAuth(cfg, e.store)
	if err != nil {
		t.Fatal(err)
	}
	api := &API{cfg: cfg, auth: au, store: e.store, reg: e.reg, engine: e.eng, notif: e.notif}
	srv.Config.Handler = api.Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	svc := api.sso()
	svc.now = clk.now
	svc.budget = limitClass{perMin: 1e6, burst: 1e6} // TestSSOLoginIsRateLimited sets its own
	iss := newFakeIssuer(t, clk)
	set := OIDCSettings{Enabled: true, Issuer: iss.srv.URL, ClientID: testClientID, ClientSecret: testClientSecret,
		AllowedDomains: []string{"corp.test"}, AllowedGroups: []string{"staff", "admins"}, RoleMap: map[string]string{"admins": "admin"}}
	if mod != nil {
		mod(&set)
	}
	if err := e.store.PutSetting(settingOIDC, set); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &ssoEnv{t: t, srv: srv, api: api, iss: iss, clk: clk, cl: cl}
}

func (e *ssoEnv) get(path string) *http.Response {
	e.t.Helper()
	r, err := e.cl.Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Body.Close()
	return r
}

// start performs /auth/oidc/login and returns the authorization request the provider would see.
func (e *ssoEnv) start(next string) url.Values {
	e.t.Helper()
	p := oidcLoginPath
	if next != "" {
		p += "?next=" + url.QueryEscape(next)
	}
	r := e.get(p)
	if r.StatusCode != 302 {
		e.t.Fatalf("login start = %d, want 302", r.StatusCode)
	}
	loc, _ := url.Parse(r.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), e.iss.srv.URL+"/authorize") {
		e.t.Fatalf("login redirects to %s", loc)
	}
	return loc.Query()
}

// signIn runs the whole flow and returns the callback response.
func (e *ssoEnv) signIn() *http.Response {
	e.t.Helper()
	q := e.start("")
	code := e.iss.authorize(q)
	return e.get(oidcCallbackPath + "?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(q.Get("state")))
}

func (e *ssoEnv) loggedIn() bool {
	u, _ := url.Parse(e.srv.URL)
	for _, c := range e.cl.Jar.Cookies(u) {
		if c.Name == cookieName {
			r, _ := http.NewRequest("GET", e.srv.URL+"/api/me", nil)
			r.AddCookie(c)
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				e.t.Fatal(err)
			}
			resp.Body.Close()
			return resp.StatusCode == 200
		}
	}
	return false
}

func (e *ssoEnv) lastLogin() AuditEntry {
	e.t.Helper()
	rows, _ := e.api.store.ListAudit(AuditFilter{Action: "login", Limit: 1})
	if len(rows) == 0 {
		e.t.Fatal("no login audit row")
	}
	return rows[0]
}

func (e *ssoEnv) wantRefused(r *http.Response, code, detail string) {
	e.t.Helper()
	if loc := r.Header.Get("Location"); r.StatusCode != 302 || !strings.Contains(loc, "sso_error="+code) {
		e.t.Fatalf("callback = %d %s, want redirect with sso_error=%s", r.StatusCode, loc, code)
	}
	if e.loggedIn() {
		e.t.Fatal("a session was created although the sign-in was refused")
	}
	a := e.lastLogin()
	if a.Success || !strings.Contains(a.Detail, detail) {
		e.t.Fatalf("audit row = %+v, want a failed login mentioning %q", a, detail)
	}
}

func (e *ssoEnv) wantOK(r *http.Response) {
	e.t.Helper()
	if r.StatusCode != 302 || strings.Contains(r.Header.Get("Location"), "sso_error") {
		e.t.Fatalf("callback = %d %s, want a successful sign-in (last audit %+v)", r.StatusCode, r.Header.Get("Location"), e.lastLogin())
	}
	if !e.loggedIn() {
		e.t.Fatal("no working session after sign-in")
	}
}

func (e *ssoEnv) logout() {
	u, _ := url.Parse(e.srv.URL)
	e.cl.Jar.SetCookies(u, []*http.Cookie{{Name: cookieName, Value: "", MaxAge: -1, Path: "/"}})
}

func (e *ssoEnv) user(name string) User {
	e.t.Helper()
	u, _, err := e.api.store.userWithHash(name)
	if err != nil {
		e.t.Fatalf("user %s: %v", name, err)
	}
	return u
}

// ---- the flow ----

func TestSSOProvisionRoleMappingAndRepeatLogin(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.wantOK(e.signIn())
	u := e.user("alice@corp.test")
	if u.Source != "oidc" || u.Role != roleViewer || u.MustChange {
		t.Fatalf("provisioned user = %+v, want source oidc, role viewer", u)
	}
	if a := e.lastLogin(); !a.Success || !strings.Contains(a.Detail, "sso: created") || a.User != "alice@corp.test" {
		t.Fatalf("audit = %+v", a)
	}
	// the groups decide the role at every login
	e.logout()
	e.iss.set("groups", []string{"staff", "admins"})
	e.wantOK(e.signIn())
	if u2 := e.user("alice@corp.test"); u2.ID != u.ID || u2.Role != roleAdmin {
		t.Fatalf("after repeat login: %+v, want same user as admin", u2)
	}
	// another admin exists, so a demotion by groups is applied
	e.api.store.CreateUser("rootish", "password-rootish", roleAdmin, false)
	e.logout()
	e.iss.set("groups", []string{"staff"})
	e.wantOK(e.signIn())
	if u3 := e.user("alice@corp.test"); u3.Role != roleViewer {
		t.Fatalf("role = %s, want viewer after the group was removed", u3.Role)
	}
	// SSO accounts cannot use a password
	r := do(t, e.srv, "POST", "/api/login", `{"username":"alice@corp.test","password":"!"}`, authz{})
	if r.StatusCode != 401 {
		t.Fatalf("password login of an SSO account = %d, want 401", r.StatusCode)
	}
	if n, _ := e.api.store.CountUsers(); n != 3 { // admin, rootish, alice
		t.Fatalf("%d users, repeat logins must not create new ones", n)
	}
}

func TestSSOLastAdminIsNeverDemotedByGroups(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.iss.set("groups", []string{"admins"})
	e.wantOK(e.signIn())
	e.api.store.UpdateUser(e.user("admin").ID, nil, ptr(true)) // the bootstrap admin goes away
	e.logout()
	e.iss.set("groups", []string{"staff"})
	e.wantOK(e.signIn())
	if u := e.user("alice@corp.test"); u.Role != roleAdmin {
		t.Fatalf("the last enabled admin was demoted to %s", u.Role)
	}
	if a := e.lastLogin(); !strings.Contains(a.Detail, "role kept") {
		t.Fatalf("audit detail %q should say the role was kept", a.Detail)
	}
}

func ptr[T any](v T) *T { return &v }

func TestSSORefusals(t *testing.T) {
	cases := []struct {
		name, code, detail string
		setup              func(e *ssoEnv)
	}{
		{"unverified email", "unverified", "not verified", func(e *ssoEnv) { e.iss.set("email_verified", false) }},
		{"email_verified missing", "unverified", "not verified", func(e *ssoEnv) { e.iss.set("email_verified", nil) }},
		{"no email", "email", "no usable email", func(e *ssoEnv) { e.iss.set("email", nil) }},
		{"wrong audience", "token", "audience", func(e *ssoEnv) { e.iss.set("aud", "someone-else") }},
		{"several audiences without azp", "token", "authorized party", func(e *ssoEnv) { e.iss.set("aud", []string{testClientID, "other"}) }},
		{"wrong azp", "token", "authorized party", func(e *ssoEnv) { e.iss.set("azp", "other") }},
		{"expired", "token", "expired", func(e *ssoEnv) { e.iss.set("exp", e.clk.now().Add(-10*time.Minute).Unix()) }},
		{"no expiry", "token", "expiry", func(e *ssoEnv) { e.iss.set("exp", nil) }},
		{"not valid yet", "token", "not valid yet", func(e *ssoEnv) { e.iss.set("nbf", e.clk.now().Add(time.Hour).Unix()) }},
		{"issued in the future", "token", "future", func(e *ssoEnv) { e.iss.set("iat", e.clk.now().Add(time.Hour).Unix()) }},
		{"wrong nonce", "token", "nonce", func(e *ssoEnv) { e.iss.set("nonce", "not-the-one") }},
		{"no nonce", "token", "nonce", func(e *ssoEnv) { e.iss.set("nonce", nil) }},
		{"wrong issuer claim", "token", "issuer mismatch", func(e *ssoEnv) { e.iss.set("iss", "https://evil.example") }},
		{"no subject", "token", "subject", func(e *ssoEnv) { e.iss.set("sub", nil) }},
		{"domain not allowed", "not_allowed", "domain", func(e *ssoEnv) { e.iss.set("email", "mallory@evil.test") }},
		{"group not allowed", "not_allowed", "group", func(e *ssoEnv) { e.iss.set("groups", []string{"visitors"}) }},
		{"no groups claim", "not_allowed", "group", func(e *ssoEnv) { e.iss.set("groups", nil) }},
		{"signed by another key", "token", "signature", func(e *ssoEnv) {
			other := mustRSA(t)
			e.iss.sign = func(c map[string]any) string { return e.iss.rs256(other, "k1", c) }
		}},
		{"token endpoint refuses", "token", "invalid_grant", func(e *ssoEnv) { e.iss.mu.Lock(); e.iss.tokenErr = "invalid_grant"; e.iss.mu.Unlock() }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			c.setup(e)
			e.wantRefused(e.signIn(), c.code, c.detail)
			if n, _ := e.api.store.CountUsers(); n != 1 {
				t.Fatalf("%d users: a refused sign-in must not provision anybody", n)
			}
		})
	}
}

func TestSSODisabledUserIsRefused(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.wantOK(e.signIn())
	u := e.user("alice@corp.test")
	e.api.store.UpdateUser(u.ID, nil, ptr(true))
	e.logout()
	e.wantRefused(e.signIn(), "disabled", "account disabled")
	if a := e.lastLogin(); a.User != "alice@corp.test" {
		t.Fatalf("audit user = %q, the real account name is logged for a disabled account", a.User)
	}
}

func TestSSOStateIsSingleUseAndBoundToTheBrowser(t *testing.T) {
	e := newSSOEnv(t, nil)
	q := e.start("")
	code := e.iss.authorize(q)
	cb := oidcCallbackPath + "?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(q.Get("state"))
	e.wantOK(e.get(cb))
	e.logout()
	// replay of the same callback: the state is gone, and so is the code
	e.wantRefused(e.get(cb), "state", "already used")

	// an unknown state
	e.start("")
	e.wantRefused(e.get(oidcCallbackPath+"?code=x&state=nope"), "state", "unknown")

	// the right state in a browser that did not start the login (login CSRF)
	q = e.start("")
	code = e.iss.authorize(q)
	other := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := other.Get(e.srv.URL + oidcCallbackPath + "?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(q.Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if !strings.Contains(r.Header.Get("Location"), "sso_error=state") {
		t.Fatalf("callback without the binding cookie = %s, want sso_error=state", r.Header.Get("Location"))
	}
	if a := e.lastLogin(); a.Success || !strings.Contains(a.Detail, "browser") {
		t.Fatalf("audit = %+v", a)
	}
	// that state was consumed by the failed attempt
	e.wantRefused(e.get(oidcCallbackPath+"?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(q.Get("state"))), "state", "already used")
}

func TestSSOStateExpires(t *testing.T) {
	e := newSSOEnv(t, nil)
	q := e.start("")
	code := e.iss.authorize(q)
	e.clk.advance(oidcStateTTL + time.Second)
	e.wantRefused(e.get(oidcCallbackPath+"?code="+code+"&state="+url.QueryEscape(q.Get("state"))), "state", "expired")
}

func TestSSORequestShape(t *testing.T) {
	e := newSSOEnv(t, nil)
	q := e.start("")
	for k, want := range map[string]string{"response_type": "code", "client_id": testClientID, "code_challenge_method": "S256",
		"redirect_uri": e.srv.URL + oidcCallbackPath, "scope": "openid email profile"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if len(q.Get(k)) < 20 {
			t.Errorf("%s = %q, want a long random value", k, q.Get(k))
		}
	}
	if q.Get("state") == q.Get("nonce") {
		t.Error("state and nonce must differ")
	}
	if q2 := e.start(""); q2.Get("state") == q.Get("state") || q2.Get("code_challenge") == q.Get("code_challenge") {
		t.Error("state and PKCE challenge must be new for every login")
	}
}

func TestSSONextCannotRedirectOffSite(t *testing.T) {
	for _, bad := range []string{"https://evil.example", "//evil.example", "/\\evil.example", "evil", "/a\r\nSet-Cookie: x=y", "javascript:alert(1)", strings.Repeat("/a", 200)} {
		if got := safeNext(bad); got != "/" {
			t.Errorf("safeNext(%q) = %q, want /", bad, got)
		}
	}
	if got := safeNext("/#/servers"); got != "/#/servers" {
		t.Errorf("safeNext keeps a local path, got %q", got)
	}
	e := newSSOEnv(t, nil)
	q := e.start("//evil.example/x")
	code := e.iss.authorize(q)
	r := e.get(oidcCallbackPath + "?code=" + code + "&state=" + url.QueryEscape(q.Get("state")))
	if r.Header.Get("Location") != "/" {
		t.Fatalf("redirect after login = %q, want /", r.Header.Get("Location"))
	}
	e.logout()
	q = e.start("/#/servers")
	code = e.iss.authorize(q)
	r = e.get(oidcCallbackPath + "?code=" + code + "&state=" + url.QueryEscape(q.Get("state")))
	if r.Header.Get("Location") != "/#/servers" {
		t.Fatalf("redirect after login = %q, want /#/servers", r.Header.Get("Location"))
	}
}

func TestSSOProviderErrorAndIssuerMixUp(t *testing.T) {
	e := newSSOEnv(t, nil)
	q := e.start("")
	e.wantRefused(e.get(oidcCallbackPath+"?error=access_denied&state="+url.QueryEscape(q.Get("state"))), "denied", "access_denied")
	// the provider's text is never copied into the audit log
	q = e.start("")
	e.wantRefused(e.get(oidcCallbackPath+"?error="+url.QueryEscape("<script>x</script>")+"&state="+url.QueryEscape(q.Get("state"))), "denied", "other")
	// RFC 9207: the callback names another issuer
	q = e.start("")
	code := e.iss.authorize(q)
	e.wantRefused(e.get(oidcCallbackPath+"?iss="+url.QueryEscape("https://evil.example")+"&code="+code+"&state="+url.QueryEscape(q.Get("state"))), "provider", "different issuer")
	// discovery that reports another issuer than configured
	e2 := newSSOEnv(t, nil)
	e2.iss.mu.Lock()
	e2.iss.issuer = "https://evil.example"
	e2.iss.mu.Unlock()
	r := e2.get(oidcLoginPath)
	if !strings.Contains(r.Header.Get("Location"), "sso_error=provider") {
		t.Fatalf("login with a mismatching discovery issuer = %s", r.Header.Get("Location"))
	}
}

// ---- algorithm confusion ----

func TestSSOAlgorithmConfusion(t *testing.T) {
	attacks := map[string]func(e *ssoEnv) func(c map[string]any) string{
		"alg none": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string {
				return jwtJoin(map[string]any{"alg": "none", "kid": "k1"}, c, func(string) []byte { return nil })
			}
		},
		"alg None unsigned with fake signature": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string {
				return jwtJoin(map[string]any{"alg": "None", "kid": "k1"}, c, func(string) []byte { return []byte("x") })
			}
		},
		"HS256 with the client secret": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string {
				return jwtJoin(map[string]any{"alg": "HS256", "kid": "k1"}, c, func(in string) []byte {
					m := hmac.New(sha256.New, []byte(testClientSecret))
					m.Write([]byte(in))
					return m.Sum(nil)
				})
			}
		},
		"HS256 with the public key as secret": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string {
				return jwtJoin(map[string]any{"alg": "HS256", "kid": "k1"}, c, func(in string) []byte {
					m := hmac.New(sha256.New, e.iss.key.PublicKey.N.Bytes())
					m.Write([]byte(in))
					return m.Sum(nil)
				})
			}
		},
		"ES256 header on an RSA key": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string {
				return jwtJoin(map[string]any{"alg": "ES256", "kid": "k1"}, c, func(in string) []byte { return make([]byte, 64) })
			}
		},
		"RS256 signature with a bad kid": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string { return e.iss.rs256(e.iss.key, "unknown-kid", c) }
		},
		"empty signature": func(e *ssoEnv) func(map[string]any) string {
			return func(c map[string]any) string {
				return jwtJoin(map[string]any{"alg": "RS256", "kid": "k1"}, c, func(string) []byte { return nil })
			}
		},
	}
	for name, mk := range attacks {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.iss.sign = mk(e)
			e.wantRefused(e.signIn(), "token", "id token refused")
			if n, _ := e.api.store.CountUsers(); n != 1 {
				t.Fatal("a forged token provisioned an account")
			}
		})
	}
}

func TestSSOOversizedTokenIsRefused(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.iss.set("groups", []string{"staff", strings.Repeat("g", maxJWTSize)})
	e.wantRefused(e.signIn(), "token", "too large")
}

func TestSSOECDSAKeysVerify(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwks, _ := json.Marshal(map[string]any{"keys": []any{
		map[string]any{"kty": "EC", "kid": "e1", "crv": "P-256", "x": b64(k.X.FillBytes(make([]byte, 32))), "y": b64(k.Y.FillBytes(make([]byte, 32)))},
		map[string]any{"kty": "oct", "kid": "h1", "k": "AAAA"}, // unusable keys are skipped
		map[string]any{"kty": "RSA", "kid": "enc", "use": "enc", "n": "AQAB", "e": "AQAB"}}})
	keys, err := parseJWKS(jwks)
	if err != nil || len(keys) != 1 {
		t.Fatalf("parseJWKS = %d keys, %v, want exactly the EC key", len(keys), err)
	}
	tok := jwtJoin(map[string]any{"alg": "ES256", "kid": "e1"}, map[string]any{"sub": "x"}, func(in string) []byte {
		d := sha256.Sum256([]byte(in))
		r, s, _ := ecdsa.Sign(rand.Reader, k, d[:])
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	})
	h, parts, err := splitJWT(tok)
	if err != nil {
		t.Fatal(err)
	}
	c := pickKeys(keys, h)
	if len(c) != 1 || !verifySignature(h, parts, c[0].pub) {
		t.Fatal("a valid ES256 token does not verify")
	}
	parts[1] = b64([]byte(`{"sub":"y"}`))
	if verifySignature(h, parts, c[0].pub) {
		t.Fatal("a tampered payload verifies")
	}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ---- JWKS rotation ----

func TestSSOJWKSRotation(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.wantOK(e.signIn())
	if e.iss.hits() != 1 {
		t.Fatalf("%d JWKS fetches for the first login, want 1", e.iss.hits())
	}
	e.logout()
	e.wantOK(e.signIn()) // keys are cached
	if e.iss.hits() != 1 {
		t.Fatalf("%d JWKS fetches, the second login must use the cache", e.iss.hits())
	}
	// the provider rotates its key: a new key id appears
	e.iss.setKey(mustRSA(t), "k2")
	e.logout()
	e.clk.advance(oidcJWKSMinGap + time.Second)
	e.wantOK(e.signIn())
	if e.iss.hits() != 2 {
		t.Fatalf("%d JWKS fetches after rotation, want 2", e.iss.hits())
	}
	// a flood of tokens with unknown key ids does not hammer the provider
	e.logout()
	e.iss.sign = func(c map[string]any) string { return e.iss.rs256(mustRSA(t), "fresh-"+randToken(4), c) }
	for i := 0; i < 5; i++ {
		e.wantRefused(e.signIn(), "token", "id token refused")
	}
	if e.iss.hits() > 3 {
		t.Fatalf("%d JWKS fetches for 5 unknown key ids, want at most one refetch per interval", e.iss.hits())
	}
}

// ---- linking and name clashes ----

func TestSSOLinkByEmail(t *testing.T) {
	e := newSSOEnv(t, nil)
	local, _ := e.api.store.CreateUser("alice@corp.test", "password-alice", roleOperator, false)
	e.wantRefused(e.signIn(), "conflict", "local account")

	e2 := newSSOEnv(t, func(s *OIDCSettings) { s.LinkByEmail = true })
	local, _ = e2.api.store.CreateUser("alice@corp.test", "password-alice", roleOperator, false)
	e2.wantOK(e2.signIn())
	u := e2.user("alice@corp.test")
	if u.ID != local.ID || u.Source != "local" || u.Role != roleOperator {
		t.Fatalf("linked user = %+v, want the local account kept as it was", u)
	}
	if a := e2.lastLogin(); !strings.Contains(a.Detail, "linked") {
		t.Fatalf("audit = %+v", a)
	}
	// the local password still works for a linked account
	if r := do(t, e2.srv, "POST", "/api/login", `{"username":"alice@corp.test","password":"password-alice"}`, authz{}); r.StatusCode != 200 {
		t.Fatalf("password login of a linked account = %d", r.StatusCode)
	}
	// a different subject with the same email no longer links to it
	e2.logout()
	e2.iss.set("sub", "sub-someone-else")
	e2.wantRefused(e2.signIn(), "conflict", "local account")
}

// ---- settings, password login switch, reset-admin ----

func TestSSOSettingsAPIAndSecrets(t *testing.T) {
	e := newSSOEnv(t, func(s *OIDCSettings) { *s = OIDCSettings{} })
	admin := authz{cookie: mkSession(t, e.api, readyAdmin(t, e.api))}
	body := fmt.Sprintf(`{"enabled":true,"issuer":%q,"client_id":%q,"client_secret":%q,"allowed_domains":["@Corp.Test"],"role_map":{"admins":"admin"},"link_by_email":true}`,
		e.iss.srv.URL, testClientID, testClientSecret)
	r := do(t, e.srv, "PUT", "/api/settings/oidc", body, admin)
	out := bodyOf(r)
	if r.StatusCode != 200 {
		t.Fatalf("PUT = %d %s", r.StatusCode, out)
	}
	if strings.Contains(out, testClientSecret) || !strings.Contains(out, `"client_secret_set":true`) || !strings.Contains(out, `"redirect_uri":"`+e.srv.URL+oidcCallbackPath+`"`) {
		t.Fatalf("PUT answer leaks the secret or lacks the flags: %s", out)
	}
	if got := bodyOf(do(t, e.srv, "GET", "/api/settings/oidc", "", admin)); strings.Contains(got, testClientSecret) || !strings.Contains(got, `"allowed_domains":["corp.test"]`) {
		t.Fatalf("GET = %s", got)
	}
	// a PUT without the secret keeps it
	do(t, e.srv, "PUT", "/api/settings/oidc", fmt.Sprintf(`{"enabled":true,"issuer":%q,"client_id":%q,"allowed_domains":["corp.test"]}`, e.iss.srv.URL, testClientID), admin)
	if LoadOIDCSettings(e.api.store).ClientSecret != testClientSecret {
		t.Fatal("the client secret was lost by a PUT that did not send it")
	}
	// the stored value is encrypted at rest
	var raw string
	e.api.store.db.QueryRow(`SELECT value FROM settings WHERE key=?`, settingOIDC).Scan(&raw)
	if strings.Contains(raw, testClientSecret) || !isSealed(raw) {
		t.Fatalf("settings row is not sealed: %.40s", raw)
	}
	// an API token cannot read or change it
	tok := authz{bearer: mkToken(t, e.api, "admin", roleAdmin)}
	if r := do(t, e.srv, "PUT", "/api/settings/oidc", `{}`, tok); r.StatusCode != 403 {
		t.Fatalf("PUT with an API token = %d, want 403", r.StatusCode)
	}
	// a full flow, then no secret or token anywhere in the audit log or the log output
	e.wantOK(e.signIn())
	rows, _ := e.api.store.ListAudit(AuditFilter{Limit: 100})
	for _, a := range rows {
		s := fmt.Sprintf("%+v", a)
		if strings.Contains(s, testClientSecret) || strings.Contains(s, "eyJ") || strings.Contains(s, "at-") {
			t.Fatalf("audit row leaks a secret: %s", s)
		}
	}
	found := false
	for _, a := range rows {
		found = found || (a.Action == "settings.oidc" && strings.Contains(a.Detail, "client_secret"))
	}
	if !found {
		t.Fatal("no audit row for the settings change")
	}
}

func TestSSOSettingsValidation(t *testing.T) {
	e := newSSOEnv(t, func(s *OIDCSettings) { *s = OIDCSettings{} })
	admin := authz{cookie: mkSession(t, e.api, readyAdmin(t, e.api))}
	good := func(extra string) string {
		return fmt.Sprintf(`{"enabled":true,"issuer":%q,"client_id":"c","allowed_domains":["corp.test"]%s}`, e.iss.srv.URL, extra)
	}
	bad := map[string]string{
		"issuer over plain http":  `{"enabled":true,"issuer":"http://idp.example.com","client_id":"c","allowed_domains":["corp.test"]}`,
		"issuer with credentials": `{"enabled":true,"issuer":"https://u:p@idp.example.com","client_id":"c","allowed_domains":["corp.test"]}`,
		"no client id":            `{"enabled":true,"issuer":"https://idp.example.com","allowed_domains":["corp.test"]}`,
		"no rule":                 fmt.Sprintf(`{"enabled":true,"issuer":%q,"client_id":"c"}`, e.iss.srv.URL),
		"default role admin":      good(`,"default_role":"admin"`),
		"role map bad role":       good(`,"role_map":{"x":"root"}`),
		"bad domain":              `{"enabled":true,"issuer":"https://idp.example.com","client_id":"c","allowed_domains":["not a domain"]}`,
		"bad scope":               good(`,"scopes":"openid bad;scope"`),
		"unreachable issuer":      `{"enabled":true,"issuer":"https://127.0.0.1:1","client_id":"c","allowed_domains":["corp.test"]}`,
	}
	for name, b := range bad {
		if r := do(t, e.srv, "PUT", "/api/settings/oidc", b, admin); r.StatusCode != 400 {
			t.Errorf("%s: PUT = %d %s, want 400", name, r.StatusCode, bodyOf(r))
		}
	}
	if r := do(t, e.srv, "PUT", "/api/settings/oidc", good(`,"scopes":"email"`), admin); r.StatusCode != 200 {
		t.Fatalf("good settings = %d %s", r.StatusCode, bodyOf(r))
	}
	if s := LoadOIDCSettings(e.api.store); s.Scopes != "openid email" {
		t.Fatalf("scopes = %q, openid is always added", s.Scopes)
	}
	// no public_url: refused with a clear message
	e.api.cfg.PublicURL = ""
	if r := do(t, e.srv, "PUT", "/api/settings/oidc", good(""), admin); r.StatusCode != 400 || !strings.Contains(bodyOf(r), "public_url") {
		t.Fatalf("PUT without public_url = %d", r.StatusCode)
	}
}

func TestSSOPublicOptions(t *testing.T) {
	e := newSSOEnv(t, func(s *OIDCSettings) { s.ButtonLabel = "Sign in with Acme" })
	var o struct {
		PasswordLogin bool           `json:"password_login"`
		SSO           map[string]any `json:"sso"`
	}
	r, _ := http.Get(e.srv.URL + "/api/auth/options")
	json.NewDecoder(r.Body).Decode(&o)
	r.Body.Close()
	if !o.PasswordLogin || o.SSO["label"] != "Sign in with Acme" || o.SSO["url"] != oidcLoginPath {
		t.Fatalf("options = %+v", o)
	}
	e.api.store.PutSetting(settingOIDC, OIDCSettings{})
	r, _ = http.Get(e.srv.URL + "/api/auth/options")
	body := bodyOf(r)
	if strings.Contains(body, "label") {
		t.Fatalf("SSO offered while disabled: %s", body)
	}
	// and the flow itself refuses to start
	if loc := e.get(oidcLoginPath).Header.Get("Location"); !strings.Contains(loc, "sso_error=config") {
		t.Fatalf("login while disabled = %s", loc)
	}
}

func TestSSODisablePasswordLoginCannotLockEveryoneOut(t *testing.T) {
	e := newSSOEnv(t, nil)
	admin := authz{cookie: mkSession(t, e.api, readyAdmin(t, e.api))}
	put := func(disable bool) *http.Response {
		set := LoadOIDCSettings(e.api.store)
		return do(t, e.srv, "PUT", "/api/settings/oidc", fmt.Sprintf(`{"enabled":true,"issuer":%q,"client_id":%q,"allowed_domains":["corp.test"],"allowed_groups":["staff","admins"],"role_map":{"admins":"admin"},"disable_password_login":%v}`,
			set.Issuer, set.ClientID, disable), admin)
	}
	// no admin has signed in with SSO yet
	if r := put(true); r.StatusCode != 409 {
		t.Fatalf("PUT = %d %s, want 409: nobody could sign in", r.StatusCode, bodyOf(r))
	}
	// a viewer who signed in with SSO is not enough
	e.wantOK(e.signIn())
	e.logout()
	if r := put(true); r.StatusCode != 409 {
		t.Fatalf("PUT with only a viewer on SSO = %d, want 409", r.StatusCode)
	}
	// an admin from the groups mapping is
	e.iss.set("groups", []string{"admins"})
	e.wantOK(e.signIn())
	e.logout()
	if r := put(true); r.StatusCode != 200 {
		t.Fatalf("PUT = %d %s", r.StatusCode, bodyOf(r))
	}
	if r := do(t, e.srv, "POST", "/api/login", `{"username":"admin","password":"admin-changed-1"}`, authz{}); r.StatusCode != 403 {
		t.Fatalf("password login while disabled = %d, want 403", r.StatusCode)
	}
	if opts := bodyOf(ssoGet(t, e.srv.URL+"/api/auth/options")); !strings.Contains(opts, `"password_login":false`) {
		t.Fatalf("options = %s", opts)
	}
	// the last SSO admin cannot be demoted, disabled or deleted meanwhile
	sso := e.user("alice@corp.test")
	if _, err := e.api.store.UpdateUser(sso.ID, ptr(roleViewer), nil); err != errLastSSOAdmin {
		t.Fatalf("demoting the last SSO admin: %v", err)
	}
	if _, err := e.api.store.UpdateUser(sso.ID, nil, ptr(true)); err != errLastSSOAdmin {
		t.Fatalf("disabling the last SSO admin: %v", err)
	}
	if err := e.api.store.DeleteUser(sso.ID); err != errLastSSOAdmin {
		t.Fatalf("deleting the last SSO admin: %v", err)
	}
	// switching SSO off turns the password switch off with it
	e.api.store.PutSetting(settingOIDC, OIDCSettings{Enabled: false, DisablePassword: true})
	if e.api.store.passwordLoginOff() {
		t.Fatal("password login stays off although SSO is disabled")
	}
	// reset-admin is the break glass: it works even if SSO is down and clears the switch
	set := LoadOIDCSettings(e.api.store)
	set.Enabled, set.DisablePassword = true, true
	e.api.store.PutSetting(settingOIDC, set)
	if err := e.api.store.ResetAdmin("break-glass-1"); err != nil {
		t.Fatal(err)
	}
	if e.api.store.passwordLoginOff() {
		t.Fatal("--reset-admin must switch password login back on")
	}
	if r := do(t, e.srv, "POST", "/api/login", `{"username":"admin","password":"break-glass-1"}`, authz{}); r.StatusCode != 200 {
		t.Fatalf("login with the reset password = %d", r.StatusCode)
	}
}

func ssoGet(t *testing.T, u string) *http.Response {
	t.Helper()
	r, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Body.Close() })
	return r
}

func TestSSOLoginIsRateLimited(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.api.sso().budget = limitClass{perMin: 30, burst: 10}
	limited := false
	for i := 0; i < 50 && !limited; i++ {
		limited = strings.Contains(e.get(oidcLoginPath).Header.Get("Location"), "sso_error=busy")
	}
	if !limited {
		t.Fatal("the login start is not rate limited")
	}
}

func TestSSOExistingAccountsAreLocal(t *testing.T) {
	_, api, _ := newAPI(t)
	if u := mkUser(t, api, "plain", roleViewer); u.Source != "local" {
		t.Fatalf("source = %q, want local", u.Source)
	}
}

// A switch that would do nothing is refused with a reason instead of being
// saved and silently cleared: password sign-in can only be disabled while SSO is on.
func TestDisablePasswordNeedsSSOEnabled(t *testing.T) {
	e := newSSOEnv(t, nil)
	admin := authz{cookie: mkSession(t, e.api, readyAdmin(t, e.api))}
	e.api.store.PutSetting(settingOIDC, OIDCSettings{Enabled: false})
	r := do(t, e.srv, "PUT", "/api/settings/oidc", `{"enabled":false,"disable_password_login":true}`, admin)
	if r.StatusCode != 400 {
		t.Fatalf("PUT = %d %s, want 400", r.StatusCode, bodyOf(r))
	}
	if body := bodyOf(r); !strings.Contains(body, "turn SSO on first") {
		t.Fatalf("the answer does not say what to do: %s", body)
	}
	if e.api.store.passwordLoginOff() {
		t.Fatal("password login must stay on")
	}
}
