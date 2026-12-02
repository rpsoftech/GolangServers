package hub

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Single sign-on with OpenID Connect (authorization code flow with PKCE),
// standard library only. Behaviour, security notes and setup per provider are
// in docs/knowledge-base/pm2go-sso.md.

// settingOIDC is the settings-table key of the SSO settings. The whole value is
// encrypted at rest (it holds the client secret, see secretbox.go).
const settingOIDC = "oidc"

// OIDCSettings are edited by an admin under Settings. The client secret is
// write-only: the API says whether it is set, never what it is.
type OIDCSettings struct {
	Enabled         bool              `json:"enabled"`
	Issuer          string            `json:"issuer"`
	ClientID        string            `json:"client_id"`
	ClientSecret    string            `json:"client_secret,omitempty"`
	Scopes          string            `json:"scopes"`
	GroupsClaim     string            `json:"groups_claim"`
	AllowedDomains  []string          `json:"allowed_domains"`
	AllowedGroups   []string          `json:"allowed_groups"`
	DefaultRole     string            `json:"default_role"`
	RoleMap         map[string]string `json:"role_map"` // groups claim value -> role
	LinkByEmail     bool              `json:"link_by_email"`
	ButtonLabel     string            `json:"button_label"`
	DisablePassword bool              `json:"disable_password_login"`
}

const (
	defaultOIDCScopes = "openid email profile"
	defaultOIDCLabel  = "Sign in with SSO"
	oidcCallbackPath  = "/auth/oidc/callback"
	oidcLoginPath     = "/auth/oidc/login"
	oidcBindCookie    = "pm2go_oidc"
	oidcStateTTL      = 10 * time.Minute
	oidcMaxStates     = 2000
	oidcDiscoveryTTL  = time.Hour
	oidcJWKSTTL       = time.Hour
	oidcJWKSMinGap    = 10 * time.Second // refetch for an unknown key id at most this often
	oidcBodyLimit     = 1 << 20
)

func (s *OIDCSettings) effectiveScopes() string {
	if s.Scopes == "" {
		return defaultOIDCScopes
	}
	return s.Scopes
}

func (s *OIDCSettings) effectiveGroupsClaim() string {
	if s.GroupsClaim == "" {
		return "groups"
	}
	return s.GroupsClaim
}

func (s *OIDCSettings) effectiveLabel() string {
	if s.ButtonLabel == "" {
		return defaultOIDCLabel
	}
	return s.ButtonLabel
}

func (s *OIDCSettings) effectiveDefaultRole() string {
	if s.DefaultRole == "" {
		return roleViewer
	}
	return s.DefaultRole
}

// LoadOIDCSettings reads the stored settings (zero value when never saved).
func LoadOIDCSettings(s *Store) OIDCSettings {
	var o OIDCSettings
	_, _ = s.GetSetting(settingOIDC, &o)
	return o
}

// passwordLoginOff reports whether password sign-in is switched off. It is
// only ever true while SSO is enabled.
func (s *Store) passwordLoginOff() bool {
	o := LoadOIDCSettings(s)
	return o.Enabled && o.DisablePassword
}

// ssoAdminsExcept counts enabled admins other than id who signed in through SSO
// (they carry an issuer-bound subject).
func (s *Store) ssoAdminsExcept(id int64) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0 AND oidc_sub<>'' AND id<>?`, id).Scan(&n)
	return n
}

var errLastSSOAdmin = errors.New("password sign-in is disabled: this is the last admin who can sign in with SSO")

// ---- settings validation ----

var (
	oidcScopeRe  = regexp.MustCompile(`^[A-Za-z0-9:/._-]{1,100}$`)
	oidcClaimRe  = regexp.MustCompile(`^[A-Za-z0-9_:./-]{1,100}$`)
	oidcDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
)

// isLoopbackHost reports whether host (without port) is localhost or a loopback address.
func isLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// secureURL checks that raw is an absolute https URL, or http on a loopback host.
func secureURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("not a valid URL")
	}
	if u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return u, nil
	}
	return nil, errors.New("must be https (http only for localhost)")
}

func cleanList(in []string, lower bool, max int, what string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if lower {
			v = strings.ToLower(strings.TrimPrefix(v, "@"))
		}
		if v == "" || seen[v] {
			continue
		}
		if len(v) > 100 || strings.ContainsAny(v, "\r\n\x00") {
			return nil, fmt.Errorf("%s: entry too long or not one line", what)
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) > max {
		return nil, fmt.Errorf("%s: at most %d entries", what, max)
	}
	return out, nil
}

// normalize validates and cleans the settings in place. publicURL is the hub's
// public address (config.json), needed to build the redirect URI.
func (s *OIDCSettings) normalize(publicURL string) error {
	s.Issuer = strings.TrimSpace(s.Issuer)
	s.ClientID = strings.TrimSpace(s.ClientID)
	s.ButtonLabel = strings.TrimSpace(s.ButtonLabel)
	s.GroupsClaim = strings.TrimSpace(s.GroupsClaim)
	if s.Issuer != "" {
		u, err := secureURL(s.Issuer)
		if err != nil {
			return fmt.Errorf("issuer: %w", err)
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return errors.New("issuer: no query or fragment")
		}
	}
	if len(s.ClientID) > 255 || len(s.ClientSecret) > 1024 || strings.ContainsAny(s.ClientID+s.ClientSecret, "\r\n\x00") {
		return errors.New("client id or secret too long or not one line")
	}
	if len([]rune(s.ButtonLabel)) > 40 || strings.ContainsAny(s.ButtonLabel, "\r\n") {
		return errors.New("button_label: one line, at most 40 characters")
	}
	if s.GroupsClaim != "" && !oidcClaimRe.MatchString(s.GroupsClaim) {
		return errors.New("groups_claim: letters, digits and _ : . / - only")
	}
	scopes := strings.Fields(s.Scopes)
	for _, sc := range scopes {
		if !oidcScopeRe.MatchString(sc) {
			return fmt.Errorf("scope %q is not valid", clip(sc, 30))
		}
	}
	if len(scopes) > 0 {
		has := false
		for _, sc := range scopes {
			has = has || sc == "openid"
		}
		if !has {
			scopes = append([]string{"openid"}, scopes...)
		}
		s.Scopes = strings.Join(scopes, " ")
	} else {
		s.Scopes = ""
	}
	var err error
	if s.AllowedDomains, err = cleanList(s.AllowedDomains, true, 50, "allowed_domains"); err != nil {
		return err
	}
	for _, d := range s.AllowedDomains {
		if !oidcDomainRe.MatchString(d) {
			return fmt.Errorf("allowed_domains: %q is not a domain", clip(d, 40))
		}
	}
	if s.AllowedGroups, err = cleanList(s.AllowedGroups, false, 50, "allowed_groups"); err != nil {
		return err
	}
	if s.DefaultRole != "" && s.DefaultRole != roleViewer && s.DefaultRole != roleOperator {
		return errors.New("default_role must be viewer or operator (admins come from the role map or are made by an admin)")
	}
	if len(s.RoleMap) > 50 {
		return errors.New("role_map: at most 50 entries")
	}
	rm := map[string]string{}
	for g, r := range s.RoleMap {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if len(g) > 100 || strings.ContainsAny(g, "\r\n\x00") {
			return errors.New("role_map: group name too long or not one line")
		}
		if !validRole(r) {
			return fmt.Errorf("role_map: %q needs the role viewer, operator or admin", clip(g, 40))
		}
		rm[g] = r
	}
	s.RoleMap = rm
	if !s.Enabled {
		s.DisablePassword = false // never lock out while SSO is off
		return nil
	}
	if s.Issuer == "" || s.ClientID == "" {
		return errors.New("issuer and client_id are required")
	}
	if publicURL == "" {
		return errors.New("set public_url in the hub config.json first: the redirect URI is built from it")
	}
	if _, err := secureURL(publicURL); err != nil {
		return fmt.Errorf("public_url: %w", err)
	}
	if len(s.AllowedDomains) == 0 && len(s.AllowedGroups) == 0 {
		return errors.New("set allowed_domains and/or allowed_groups: without a rule anybody with an account at the provider could sign in")
	}
	return nil
}

// redirectURI is where the provider sends the browser back to.
func redirectURI(publicURL string) string {
	return strings.TrimRight(publicURL, "/") + oidcCallbackPath
}

// ---- service: discovery, JWKS, one-time state ----

type oidcDoc struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	AuthMethods           []string `json:"token_endpoint_auth_methods_supported"`
}

type oidcState struct {
	nonce, verifier, next, bind string
	exp                         time.Time
}

type oidcService struct {
	now    func() time.Time // tests set a fake clock
	client *http.Client     // tests may replace it
	lim    *rateLimiter
	budget limitClass // sign-in starts and callbacks per address

	mu       sync.Mutex
	states   map[string]*oidcState
	docFor   string // issuer the cached discovery document belongs to
	doc      oidcDoc
	docAt    time.Time
	keys     []jwtKey
	keysURI  string
	keysAt   time.Time
	keysTry  time.Time
	keysLock sync.Mutex // one JWKS fetch at a time
}

func newOIDCService() *oidcService {
	s := &oidcService{now: time.Now, states: map[string]*oidcState{}}
	s.client = &http.Client{Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if _, err := secureURL(req.URL.String()); err != nil {
				return errors.New("redirect to an insecure address")
			}
			return nil
		}}
	s.budget = limitClass{perMin: 30, burst: 10}
	s.lim = newRateLimiter(func() time.Time { return s.now() })
	return s
}

// sso returns the API's SSO service, created on first use.
func (a *API) sso() *oidcService {
	a.oidcOnce.Do(func() {
		if a.oidcSvc == nil {
			a.oidcSvc = newOIDCService()
		}
	})
	return a.oidcSvc
}

// reset drops cached discovery and keys (after the settings changed).
func (s *oidcService) reset() {
	s.mu.Lock()
	s.docFor, s.keys, s.keysURI = "", nil, ""
	s.mu.Unlock()
}

func (s *oidcService) getJSON(ctx context.Context, rawURL string, out any) error {
	if _, err := secureURL(rawURL); err != nil {
		return fmt.Errorf("%s: %w", clip(rawURL, 80), err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answered %d", clip(rawURL, 80), resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, oidcBodyLimit+1))
	if err != nil || len(b) > oidcBodyLimit {
		return errors.New("answer unreadable or too large")
	}
	return json.Unmarshal(b, out)
}

// discover returns the provider's discovery document, cached for an hour. The
// issuer inside it must equal the configured one (issuer mix-up protection).
func (s *oidcService) discover(ctx context.Context, set OIDCSettings) (oidcDoc, error) {
	s.mu.Lock()
	if s.docFor == set.Issuer && s.now().Sub(s.docAt) < oidcDiscoveryTTL {
		d := s.doc
		s.mu.Unlock()
		return d, nil
	}
	s.mu.Unlock()
	var d oidcDoc
	if err := s.getJSON(ctx, strings.TrimRight(set.Issuer, "/")+"/.well-known/openid-configuration", &d); err != nil {
		return d, fmt.Errorf("discovery: %w", err)
	}
	if d.Issuer != set.Issuer {
		return d, errors.New("discovery: the provider reports a different issuer")
	}
	for _, e := range []string{d.AuthorizationEndpoint, d.TokenEndpoint, d.JWKSURI} {
		if _, err := secureURL(e); err != nil {
			return d, fmt.Errorf("discovery: endpoint %s: %w", clip(e, 60), err)
		}
	}
	s.mu.Lock()
	s.docFor, s.doc, s.docAt = set.Issuer, d, s.now()
	s.keys, s.keysURI = nil, ""
	s.mu.Unlock()
	return d, nil
}

// signingKeys returns candidate keys for a token header. A key id the cache
// does not know triggers one refetch (rotation), at most every 10 seconds.
func (s *oidcService) signingKeys(ctx context.Context, d oidcDoc, h jwtHeader) ([]jwtKey, error) {
	s.keysLock.Lock()
	defer s.keysLock.Unlock()
	s.mu.Lock()
	cached, uri, at, try := s.keys, s.keysURI, s.keysAt, s.keysTry
	s.mu.Unlock()
	now := s.now()
	fresh := uri == d.JWKSURI && len(cached) > 0 && now.Sub(at) < oidcJWKSTTL
	if fresh {
		if c := pickKeys(cached, h); len(c) > 0 {
			return c, nil
		}
		if now.Sub(try) < oidcJWKSMinGap {
			return nil, nil
		}
	}
	var raw json.RawMessage
	err := s.getJSON(ctx, d.JWKSURI, &raw)
	s.mu.Lock()
	s.keysTry = now
	s.mu.Unlock()
	if err != nil {
		if fresh {
			return nil, nil // keep the cache, the token simply fails
		}
		return nil, fmt.Errorf("jwks: %w", err)
	}
	keys, err := parseJWKS(raw)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.keys, s.keysURI, s.keysAt = keys, d.JWKSURI, now
	s.mu.Unlock()
	return pickKeys(keys, h), nil
}

// verifyIDToken checks signature and claims and returns the claims.
func (s *oidcService) verifyIDToken(ctx context.Context, set OIDCSettings, d oidcDoc, tok, nonce string) (idClaims, error) {
	h, parts, err := splitJWT(tok)
	if err != nil {
		return idClaims{}, err
	}
	keys, err := s.signingKeys(ctx, d, h)
	if err != nil {
		return idClaims{}, err
	}
	ok := false
	for _, k := range keys {
		if verifySignature(h, parts, k.pub) {
			ok = true
			break
		}
	}
	if !ok {
		return idClaims{}, errors.New("bad signature or unknown signing key")
	}
	c, err := decodeClaims(parts[1])
	if err != nil {
		return c, err
	}
	return c, checkClaims(c, set.Issuer, set.ClientID, nonce, s.now())
}

// exchange swaps the authorization code for the ID token.
func (s *oidcService) exchange(ctx context.Context, set OIDCSettings, d oidcDoc, code, verifier, redirect string) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	post := false
	if set.ClientSecret == "" {
		form.Set("client_id", set.ClientID) // public client: PKCE only
	} else if len(d.AuthMethods) > 0 && !contains(d.AuthMethods, "client_secret_basic") && contains(d.AuthMethods, "client_secret_post") {
		form.Set("client_id", set.ClientID)
		form.Set("client_secret", set.ClientSecret)
		post = true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if set.ClientSecret != "" && !post {
		cred := url.QueryEscape(set.ClientID) + ":" + url.QueryEscape(set.ClientSecret)
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cred)))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", errors.New("token endpoint unreachable")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, oidcBodyLimit+1))
	if err != nil || len(b) > oidcBodyLimit {
		return "", errors.New("token answer unreadable or too large")
	}
	var tr struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(b, &tr)
	if resp.StatusCode != 200 {
		if regexp.MustCompile(`^[a-z_]{1,40}$`).MatchString(tr.Error) {
			return "", fmt.Errorf("token endpoint refused: %s", tr.Error)
		}
		return "", fmt.Errorf("token endpoint answered %d", resp.StatusCode)
	}
	if tr.IDToken == "" {
		return "", errors.New("token answer has no id_token")
	}
	return tr.IDToken, nil
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// ---- one-time state ----

// putState stores a new login attempt and returns its state value.
func (s *oidcService) putState(st *oidcState) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if len(s.states) >= oidcMaxStates {
		for k, v := range s.states {
			if now.After(v.exp) {
				delete(s.states, k)
			}
		}
		if len(s.states) >= oidcMaxStates {
			return "", false
		}
	}
	key := randToken(32)
	st.exp = now.Add(oidcStateTTL)
	s.states[key] = st
	return key, true
}

// takeState returns and removes a state: it works once, whatever the outcome.
func (s *oidcService) takeState(key string) (*oidcState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[key]
	if !ok {
		return nil, false
	}
	delete(s.states, key)
	if s.now().After(st.exp) {
		return nil, false
	}
	return st, true
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func bindHash(v string) string { return sha256Hex("pm2go-oidc-bind\x00" + v) }

// safeNext allows only a path on this hub (no scheme, no host, no //).
func safeNext(next string) string {
	if next == "" || len(next) > 200 || next[0] != '/' || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n\x00") {
		return "/"
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f {
			return "/"
		}
	}
	return next
}

// ---- claims to account ----

// claimStrings reads a claim that is a list of strings, or one string with
// space or comma separated values.
func claimStrings(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return strings.FieldsFunc(one, func(r rune) bool { return r == ' ' || r == ',' })
	}
	return nil
}

// roleFor is the highest role any of the user's groups maps to, else the default.
func (s *OIDCSettings) roleFor(groups []string) string {
	best := ""
	for _, g := range groups {
		if r, ok := s.RoleMap[g]; ok && roleRank[r] > roleRank[best] {
			best = r
		}
	}
	if best == "" {
		return s.effectiveDefaultRole()
	}
	return best
}

// allowed applies the domain and group rules (both must pass when both are set).
func (s *OIDCSettings) allowed(email string, groups []string) string {
	if len(s.AllowedDomains) > 0 {
		dom := email[strings.LastIndex(email, "@")+1:]
		if !contains(s.AllowedDomains, dom) {
			return "email domain not allowed"
		}
	}
	if len(s.AllowedGroups) > 0 {
		ok := false
		for _, g := range groups {
			ok = ok || contains(s.AllowedGroups, g)
		}
		if !ok {
			return "no allowed group"
		}
	}
	return ""
}

var (
	errSSODisabled = errors.New("account disabled")
	errSSOConflict = errors.New("username taken by another account")
)

// ssoUsername turns an email into a valid, unique-looking username.
func ssoUsername(email string) string {
	b := []byte(email)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '@' || c == '-') {
			b[i] = '_'
		}
	}
	return clip(string(b), 64)
}

// ssoLogin finds, links or creates the account for a verified identity and
// returns it with what happened ("created", "linked" or "").
func (s *Store) ssoLogin(set OIDCSettings, subject, email, role string) (User, string, error) {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	var id int64
	var source string
	err := s.db.QueryRow(`SELECT id, source FROM users WHERE oidc_sub=?`, subject).Scan(&id, &source)
	note := ""
	switch {
	case err == nil:
	case err != sql.ErrNoRows:
		return User{}, "", err
	default:
		id = 0
		if set.LinkByEmail {
			e := s.db.QueryRow(`SELECT id FROM users WHERE oidc_sub='' AND (lower(username)=? OR (email<>'' AND lower(email)=?))`, email, email).Scan(&id)
			if e != nil && e != sql.ErrNoRows {
				return User{}, "", e
			}
			if e == nil {
				if _, err := s.db.Exec(`UPDATE users SET oidc_sub=?, email=? WHERE id=?`, subject, email, id); err != nil {
					return User{}, "", err
				}
				note = "linked"
				source = "local"
			}
		}
		if id == 0 {
			res, err := s.db.Exec(`INSERT INTO users(username,password_hash,role,created_at,source,oidc_sub,email) VALUES(?,?,?,?,'oidc',?,?)`,
				ssoUsername(email), "!", role, time.Now().UnixMilli(), subject, email)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE") {
					return User{}, "", errSSOConflict
				}
				return User{}, "", err
			}
			id, _ = res.LastInsertId()
			note, source = "created", "oidc"
		}
	}
	u, err := s.GetUser(id)
	if err != nil {
		return u, note, err
	}
	if u.Disabled {
		return u, note, errSSODisabled
	}
	if source == "oidc" && u.Role != role { // the groups decide the role at every login
		if u.Role == roleAdmin {
			if n, err := s.otherAdmins(id); err == nil && n == 0 {
				return u, note + " role kept: last admin", nil // never demote the last admin by a groups change
			}
		}
		if _, err := s.db.Exec(`UPDATE users SET role=? WHERE id=?`, role, id); err != nil {
			return u, note, err
		}
		u.Role = role
		note = strings.TrimSpace(note + " role=" + role)
	}
	if email != "" {
		_, _ = s.db.Exec(`UPDATE users SET email=? WHERE id=? AND email<>?`, email, id, email)
	}
	return u, strings.TrimSpace(note), nil
}

// clearPasswordLoginOff switches "disable password login" off (pm2go hub --reset-admin).
func (s *Store) clearPasswordLoginOff() {
	o := LoadOIDCSettings(s)
	if o.DisablePassword {
		o.DisablePassword = false
		_ = s.PutSetting(settingOIDC, o)
	}
}
