package trace

import (
	"context"
	"net/http"
	"strings"
)

// Route labels must stay few: they are the key of every statistic and chart.
// A label comes from the ServeMux pattern when there is one, from SetRoute,
// or from normalising the URL path. A hard cap (maxRoutes) catches whatever
// still slips through, such as free-form slugs.

const overflowRoute = "(other)"
const unmatchedRoute = "(unmatched)"

// patternPath returns the path part of a ServeMux pattern ("GET /users/{id}"
// and "example.com/users/{id}" both give "/users/{id}").
func patternPath(p string) string {
	if i := strings.IndexByte(p, ' '); i >= 0 {
		p = p[i+1:]
	}
	if p != "" && p[0] != '/' {
		if i := strings.IndexByte(p, '/'); i >= 0 {
			p = p[i:]
		} else {
			return ""
		}
	}
	return p
}

// normalizePath replaces id-like segments by :id: all digits, UUIDs and hex
// strings of 16 or more characters.
func normalizePath(p string) string {
	if p == "" {
		return "/"
	}
	if len(p) > 256 {
		p = p[:256]
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if idLike(s) {
			segs[i] = ":id"
		}
	}
	return strings.Join(segs, "/")
}

func idLike(s string) bool {
	if s == "" {
		return false
	}
	digits, hex := true, true
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'):
			digits = false
		case c == '-':
			digits, hex = false, hex && len(s) == 36 // only the UUID form may have dashes
		default:
			return false
		}
	}
	if digits {
		return true
	}
	return hex && (len(s) >= 16)
}

func cleanMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return m
	}
	return "OTHER"
}

// SetRoute sets the route label of the request in ctx, for routers that do
// not set http.Request.Pattern (chi, gorilla/mux, ...). Call it from the
// handler with the route template, never with the raw path.
func SetRoute(ctx context.Context, route string) {
	if sp, ok := fromContext(ctx); ok {
		sp.ts.mu.Lock()
		if sp.ts.gen == sp.gen && !sp.ts.finished {
			sp.ts.route = clip(route, 200)
		}
		sp.ts.mu.Unlock()
	}
}
