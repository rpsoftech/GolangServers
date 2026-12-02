// Package requestid carries a request id through an HTTP request: it accepts a
// sane inbound X-Request-Id header or generates one, stores it in the context
// and sets it on the response.
package requestid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
)

// Header is the name of the request id header.
const Header = "X-Request-Id"

type ctxKey struct{}

// New returns a fresh random id (16 hex characters).
func New() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Valid reports whether an inbound id is safe to reuse: 8 to 64 characters of
// letters, digits, dot, dash, underscore.
func Valid(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// WithID returns ctx carrying id.
func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the request id in ctx, or "".
func FromContext(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// FromRequest returns the request id of r, or "".
func FromRequest(r *http.Request) string { return FromContext(r.Context()) }

// FromResponse returns the request id already set on w, or "". Handlers that
// have no request at hand (error helpers) use it.
func FromResponse(w http.ResponseWriter) string { return w.Header().Get(Header) }

// Middleware makes sure every request has an id and every response carries it.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(Header)
		if !Valid(id) {
			id = New()
		}
		w.Header().Set(Header, id)
		next.ServeHTTP(w, r.WithContext(WithID(r.Context(), id)))
	})
}
