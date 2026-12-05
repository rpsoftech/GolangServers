package hub

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Routes of single sign-on: the browser flow under /auth/oidc/ (public, the
// provider redirects here), the public sign-in options, and the admin settings.

func (a *API) oidcRoutes(mux *http.ServeMux, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET "+oidcLoginPath, a.oidcLogin)
	mux.HandleFunc("GET "+oidcCallbackPath, a.oidcCallback)
	mux.HandleFunc("GET /api/auth/options", a.authOptions)
	mux.HandleFunc("GET /api/settings/oidc", admin(a.getOIDC))
	mux.HandleFunc("PUT /api/settings/oidc", a.auth.requireSession(roleAdmin, a.putOIDC)) // holds a secret: no API tokens
}

// authOptions tells the login screen what to offer. Public.
func (a *API) authOptions(w http.ResponseWriter, r *http.Request) {
	o := LoadOIDCSettings(a.store)
	out := map[string]any{"password_login": !a.store.passwordLoginOff(), "sso": nil}
	if o.Enabled && a.cfg.PublicURL != "" {
		out["sso"] = map[string]any{"label": o.effectiveLabel(), "url": oidcLoginPath}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
}

// ---- browser flow ----

// ssoFail audits a refused sign-in and sends the browser back to the dashboard
// with a short code the login screen turns into a message. Details never hold
// tokens or the code.
func (a *API) ssoFail(w http.ResponseWriter, r *http.Request, code, user, detail string) {
	a.store.Audit(AuditEntry{User: orUnknown(user), IP: clientIP(r, a.auth.trust), Action: "login", Target: orUnknown(user), Detail: "sso: " + detail, Success: false})
	a.ssoClearBind(w, r)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/?sso_error="+url.QueryEscape(code), http.StatusFound)
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func (a *API) ssoClearBind(w http.ResponseWriter, r *http.Request) {
	c := a.ssoBindCookie(r, "")
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// ssoBindCookie ties a login attempt to the browser that started it. It must
// survive the cross-site redirect back from the provider, so it is Lax, not Strict.
func (a *API) ssoBindCookie(r *http.Request, value string) *http.Cookie {
	return &http.Cookie{Name: oidcBindCookie, Value: value, Path: "/auth/oidc", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r, a.auth.trust), MaxAge: int(oidcStateTTL.Seconds())}
}

// ssoReady loads the settings and checks that SSO can run.
func (a *API) ssoReady() (OIDCSettings, bool) {
	o := LoadOIDCSettings(a.store)
	if !o.Enabled || o.Issuer == "" || o.ClientID == "" || a.cfg.PublicURL == "" {
		return o, false
	}
	if _, err := secureURL(a.cfg.PublicURL); err != nil {
		return o, false
	}
	return o, true
}

func (a *API) ssoLimited(r *http.Request) bool {
	ok, _ := a.sso().lim.allow("ip:"+clientIP(r, a.auth.trust), a.sso().budget)
	return !ok
}

// oidcLogin starts the flow: state, nonce and PKCE verifier are kept here, the
// browser only gets the state and a binding cookie.
func (a *API) oidcLogin(w http.ResponseWriter, r *http.Request) {
	set, ok := a.ssoReady()
	if !ok {
		a.ssoFail(w, r, "config", "", "single sign-on is not configured")
		return
	}
	if a.ssoLimited(r) {
		a.ssoFail(w, r, "busy", "", "too many sign-in attempts from this address")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	svc := a.sso()
	doc, err := svc.discover(ctx, set)
	if err != nil {
		a.ssoFail(w, r, "provider", "", err.Error())
		return
	}
	bind := randToken(24)
	st := &oidcState{nonce: randToken(24), verifier: randToken(32), next: safeNext(r.URL.Query().Get("next")), bind: bindHash(bind)}
	key, ok := svc.putState(st)
	if !ok {
		a.ssoFail(w, r, "busy", "", "too many sign-ins in progress")
		return
	}
	au, err := url.Parse(doc.AuthorizationEndpoint)
	if err != nil {
		a.ssoFail(w, r, "provider", "", "bad authorization endpoint")
		return
	}
	q := au.Query()
	q.Set("response_type", "code")
	q.Set("client_id", set.ClientID)
	q.Set("redirect_uri", redirectURI(a.cfg.PublicURL))
	q.Set("scope", set.effectiveScopes())
	q.Set("state", key)
	q.Set("nonce", st.nonce)
	q.Set("code_challenge", pkceChallenge(st.verifier))
	q.Set("code_challenge_method", "S256")
	au.RawQuery = q.Encode()
	http.SetCookie(w, a.ssoBindCookie(r, bind))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, au.String(), http.StatusFound)
}

// oidcCallback finishes the flow and starts the same session as a password login.
func (a *API) oidcCallback(w http.ResponseWriter, r *http.Request) {
	set, ok := a.ssoReady()
	if !ok {
		a.ssoFail(w, r, "config", "", "single sign-on is not configured")
		return
	}
	if a.ssoLimited(r) {
		a.ssoFail(w, r, "busy", "", "too many sign-in attempts from this address")
		return
	}
	svc := a.sso()
	q := r.URL.Query()
	st, ok := svc.takeState(q.Get("state")) // single use, also when the attempt fails below
	if !ok {
		a.ssoFail(w, r, "state", "", "unknown, expired or already used state")
		return
	}
	if c, err := r.Cookie(oidcBindCookie); err != nil || !eq(bindHash(c.Value), st.bind) {
		a.ssoFail(w, r, "state", "", "state does not belong to this browser")
		return
	}
	if e := q.Get("error"); e != "" {
		a.ssoFail(w, r, "denied", "", "provider refused: "+sanitizeCode(e))
		return
	}
	if iss := q.Get("iss"); iss != "" && iss != set.Issuer { // RFC 9207 issuer identification
		a.ssoFail(w, r, "provider", "", "callback names a different issuer")
		return
	}
	code := q.Get("code")
	if code == "" || len(code) > 2048 {
		a.ssoFail(w, r, "token", "", "no authorization code")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	doc, err := svc.discover(ctx, set)
	if err != nil {
		a.ssoFail(w, r, "provider", "", err.Error())
		return
	}
	idt, err := svc.exchange(ctx, set, doc, code, st.verifier, redirectURI(a.cfg.PublicURL))
	if err != nil {
		a.ssoFail(w, r, "token", "", err.Error())
		return
	}
	c, err := svc.verifyIDToken(ctx, set, doc, idt, st.nonce)
	if err != nil {
		a.ssoFail(w, r, "token", "", "id token refused: "+err.Error())
		return
	}
	email := strings.ToLower(strings.TrimSpace(c.Email))
	if email == "" || len(email) > 200 || strings.Count(email, "@") != 1 || strings.ContainsAny(email, " \t\r\n") || strings.HasPrefix(email, "@") || strings.HasSuffix(email, "@") {
		a.ssoFail(w, r, "email", "", "id token has no usable email")
		return
	}
	if !c.emailVerified() {
		a.ssoFail(w, r, "unverified", "", "email is not verified at the provider")
		return
	}
	groups := claimStrings(c.Raw[set.effectiveGroupsClaim()])
	if why := set.allowed(email, groups); why != "" {
		a.ssoFail(w, r, "not_allowed", "", why)
		return
	}
	u, note, err := a.store.ssoLogin(set, set.Issuer+" "+c.Sub, email, set.roleFor(groups))
	switch err {
	case nil:
	case errSSODisabled:
		a.ssoFail(w, r, "disabled", u.Username, "account disabled")
		return
	case errSSOConflict:
		a.ssoFail(w, r, "conflict", "", "a local account already uses this name and linking is off")
		return
	default:
		a.ssoFail(w, r, "internal", "", "could not provision the account")
		return
	}
	ip := clientIP(r, a.auth.trust)
	raw, exp, err := a.store.CreateSession(u.ID, ip, r.UserAgent())
	if err != nil {
		a.ssoFail(w, r, "internal", u.Username, "could not start session")
		return
	}
	a.store.TouchLogin(u.ID)
	http.SetCookie(w, a.auth.sessionCookie(r, raw, exp))
	a.ssoClearBind(w, r)
	detail := "sso"
	if note != "" {
		detail += ": " + note
	}
	a.store.Audit(AuditEntry{User: u.Username, IP: ip, Action: "login", Target: u.Username, Detail: detail, Success: true})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, st.next, http.StatusFound)
}

// sanitizeCode keeps an error code from the provider only when it is a plain
// identifier, so nothing it controls ends up in the audit log.
func sanitizeCode(s string) string {
	if len(s) > 40 {
		return "other"
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c == '_') {
			return "other"
		}
	}
	return s
}

// ---- settings ----

// oidcView is the settings as the admin sees them: no client secret.
type oidcView struct {
	OIDCSettings
	ClientSecretSet bool   `json:"client_secret_set"`
	RedirectURI     string `json:"redirect_uri"`
	PublicURLSet    bool   `json:"public_url_set"`
	SSOAdmins       int    `json:"sso_admins"`
}

func (a *API) oidcView() oidcView {
	o := LoadOIDCSettings(a.store)
	v := oidcView{ClientSecretSet: o.ClientSecret != "", PublicURLSet: a.cfg.PublicURL != "", SSOAdmins: a.store.ssoAdminsExcept(0)}
	o.ClientSecret = ""
	if o.AllowedDomains == nil {
		o.AllowedDomains = []string{}
	}
	if o.AllowedGroups == nil {
		o.AllowedGroups = []string{}
	}
	if o.RoleMap == nil {
		o.RoleMap = map[string]string{}
	}
	v.OIDCSettings = o
	if a.cfg.PublicURL != "" {
		v.RedirectURI = redirectURI(a.cfg.PublicURL)
	}
	return v
}

func (a *API) getOIDC(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.oidcView()) }

// putOIDC replaces the settings. The client secret is kept when the request
// leaves it empty; clear_client_secret removes it.
func (a *API) putOIDC(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OIDCSettings
		ClearClientSecret bool `json:"clear_client_secret"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	old := LoadOIDCSettings(a.store)
	n := in.OIDCSettings
	// A request that asks to switch password sign-in off while SSO is off would be
	// ignored (normalize clears it so nobody is locked out). Say so, do not save a
	// switch that looks on and does nothing. Turning SSO off with the switch still
	// on is allowed and clears it.
	if !n.Enabled && n.DisablePassword && !old.Enabled {
		httpErr(w, 400, "password sign-in can only be disabled while single sign-on is enabled: turn SSO on first (the switch has no effect while SSO is off)")
		return
	}
	switch {
	case in.ClearClientSecret:
		n.ClientSecret = ""
	case n.ClientSecret == "":
		n.ClientSecret = old.ClientSecret
	}
	if err := n.normalize(a.cfg.PublicURL); err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	if n.Enabled {
		// Fail early with the provider's own error instead of at the first login.
		svc := a.sso()
		svc.reset()
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if _, err := svc.discover(ctx, n); err != nil {
			httpErr(w, 400, "cannot use this issuer: "+err.Error())
			return
		}
	}
	if n.Enabled && n.DisablePassword && !old.DisablePassword && a.store.ssoAdminsExcept(0) == 0 {
		httpErr(w, 409, "cannot disable password sign-in yet: no admin has signed in with SSO. Sign in with SSO as an admin first (map a group to admin or link your account by email)")
		return
	}
	if err := a.store.PutSetting(settingOIDC, n); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.sso().reset()
	a.audit(r, "settings.oidc", "oidc", changedOIDC(old, n), true) // names only, never values
	writeJSON(w, a.oidcView())
}

func changedOIDC(o, n OIDCSettings) string {
	var c []string
	add := func(cond bool, name string) {
		if cond {
			c = append(c, name)
		}
	}
	add(o.Enabled != n.Enabled, "enabled="+boolStr(n.Enabled))
	add(o.Issuer != n.Issuer, "issuer")
	add(o.ClientID != n.ClientID, "client_id")
	add(o.ClientSecret != n.ClientSecret, "client_secret")
	add(o.Scopes != n.Scopes, "scopes")
	add(o.GroupsClaim != n.GroupsClaim, "groups_claim")
	add(strings.Join(o.AllowedDomains, ",") != strings.Join(n.AllowedDomains, ","), "allowed_domains")
	add(strings.Join(o.AllowedGroups, ",") != strings.Join(n.AllowedGroups, ","), "allowed_groups")
	add(o.DefaultRole != n.DefaultRole, "default_role")
	add(len(o.RoleMap) != len(n.RoleMap) || !sameMap(o.RoleMap, n.RoleMap), "role_map")
	add(o.LinkByEmail != n.LinkByEmail, "link_by_email="+boolStr(n.LinkByEmail))
	add(o.ButtonLabel != n.ButtonLabel, "button_label")
	add(o.DisablePassword != n.DisablePassword, "disable_password_login="+boolStr(n.DisablePassword))
	return strings.Join(c, ", ")
}

func sameMap(a, b map[string]string) bool {
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
