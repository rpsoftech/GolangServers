package hub

import (
	"net/http"
	"strings"
	"testing"
)

// A non-Bearer Authorization header must not switch the CSRF check off: the
// request still authenticates through the session cookie.
func TestCSRFNotSkippedForNonBearerAuthorization(t *testing.T) {
	srv, api, _ := newAPI(t)
	cookie := mkSession(t, api, mkUser(t, api, "ad", roleAdmin))
	for _, authz := range []string{"x", "Basic eDp5", "bearer lower"} {
		req, err := http.NewRequest("PUT", srv.URL+"/api/backups/settings", strings.NewReader(`{"keep_hours":48}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authz)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("Authorization %q without csrf token = %d, want 403", authz, r.StatusCode)
		}
	}
}
