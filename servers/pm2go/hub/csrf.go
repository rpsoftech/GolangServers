package hub

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
)

// CSRF protection for cookie-authenticated state-changing routes
// (docs/knowledge-base/pm2go-security.md).
//
// The token is HMAC-SHA256(session_secret, session cookie value). The cookie is
// HttpOnly, so a page on another site can neither read it nor compute the token.
// The UI fetches the token from GET /api/csrf and sends it as X-CSRF-Token.
// Requests with an Authorization header (API tokens) are exempt: a browser never
// adds that header on its own. Requests without a session cookie are left to the
// normal authentication, which answers 401.

const csrfHeader = "X-CSRF-Token"

func csrfToken(secret, cookieValue string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("pm2go-csrf\x00"))
	m.Write([]byte(cookieValue))
	return hex.EncodeToString(m.Sum(nil))
}

// csrfExempt lists the state-changing routes that need no token: the sign-in
// itself (there is no session yet) and sign-out (a forged logout changes nothing
// that matters and the UI clears its own state).
func csrfExempt(r *http.Request) bool {
	return r.URL.Path == "/api/login" || r.URL.Path == "/api/logout"
}

func csrfNeeded(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/") || !isWriteMethod(r.Method) || csrfExempt(r) {
		return false
	}
	// Only a Bearer token skips the check: authenticate ignores any other
	// Authorization value and falls back to the session cookie.
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return false
	}
	_, err := r.Cookie(cookieName)
	return err == nil
}

// csrfProtect rejects a needed request whose X-CSRF-Token does not match.
func csrfProtect(secret string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if csrfNeeded(r) {
			c, _ := r.Cookie(cookieName)
			got := r.Header.Get(csrfHeader)
			if !eq(got, csrfToken(secret, c.Value)) {
				httpErr(w, http.StatusForbidden, "csrf token missing or wrong: reload the page")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// csrfHandler answers GET /api/csrf with the token of the caller's session.
func (a *API) csrfHandler(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		httpErr(w, http.StatusBadRequest, "csrf tokens exist for browser sessions only")
		return
	}
	writeJSON(w, map[string]string{"token": csrfToken(a.cfg.SessionSecret, c.Value)})
}
