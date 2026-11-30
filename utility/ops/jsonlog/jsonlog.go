// Package jsonlog is a thin layer over log/slog: a JSON (or text) handler that
// redacts secret-looking attribute keys, a level taken from the environment,
// and a one-line access log middleware that never records bodies or query
// strings.
package jsonlog

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Redacted replaces the value of a secret attribute.
const Redacted = "[redacted]"

// secretKeys are attribute names (compared lower case, with "-" read as "_")
// whose values are never logged. A name ending in "_" plus one of these is
// secret too (api_key, admin_password, ...).
var secretKeys = []string{"password", "token", "secret", "key", "authorization", "cookie"}

// IsSecretKey reports whether an attribute with this name must be redacted.
func IsSecretKey(k string) bool {
	k = strings.ToLower(strings.ReplaceAll(k, "-", "_"))
	for _, s := range secretKeys {
		if k == s || strings.HasSuffix(k, "_"+s) {
			return true
		}
	}
	return false
}

// Options configures New.
type Options struct {
	Format string     // "json" (default) or "text"
	Level  slog.Level // minimum level
	Out    io.Writer  // default os.Stderr
}

// ParseLevel reads debug, info, warn, error (case-insensitive). "" means info.
func ParseLevel(s string) (slog.Level, error) {
	var l slog.Level
	if strings.TrimSpace(s) == "" {
		return slog.LevelInfo, nil
	}
	err := l.UnmarshalText([]byte(strings.TrimSpace(s)))
	return l, err
}

// LevelFromEnv reads the level from the environment variable name (default info;
// an invalid value also gives info).
func LevelFromEnv(name string) slog.Level {
	l, err := ParseLevel(os.Getenv(name))
	if err != nil {
		return slog.LevelInfo
	}
	return l
}

// New builds a logger. Secret keys are redacted by every handler it makes.
func New(o Options) *slog.Logger {
	out := o.Out
	if out == nil {
		out = os.Stderr
	}
	ho := &slog.HandlerOptions{Level: o.Level, ReplaceAttr: replaceAttr}
	if strings.EqualFold(o.Format, "text") {
		return slog.New(slog.NewTextHandler(out, ho))
	}
	return slog.New(slog.NewJSONHandler(out, ho))
}

func replaceAttr(_ []string, a slog.Attr) slog.Attr {
	if IsSecretKey(a.Key) && a.Value.Kind() != slog.KindGroup {
		return slog.String(a.Key, Redacted)
	}
	return a
}

// userHolder is a mutable slot the access log puts into the request context so
// code deeper in the chain (authentication) can name the user afterwards.
type userHolder struct{ id string }

type userKey struct{}

// SetUser records the authenticated user id for the access log line of the
// current request. It does nothing outside the access log middleware.
func SetUser(ctx context.Context, id string) {
	if h, ok := ctx.Value(userKey{}).(*userHolder); ok {
		h.id = id
	}
}
