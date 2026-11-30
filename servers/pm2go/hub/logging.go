package hub

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/rpsoftech/golang-servers/utility/ops/jsonlog"
	"github.com/rpsoftech/golang-servers/utility/ops/requestid"
)

func parseLogLevel(s string) (slog.Level, error) { return jsonlog.ParseLevel(s) }

// SetupLogging installs the hub logger as the default slog logger. The standard
// log package is routed through it too, so every older log.Printf line comes out
// as a JSON line as well. format is "json" (default) or "text"; level is debug,
// info, warn or error. Empty values read PMGO_LOG_FORMAT and PMGO_LOG_LEVEL.
func SetupLogging(format, level string, out io.Writer) error {
	if format == "" {
		format = os.Getenv("PMGO_LOG_FORMAT")
	}
	if level == "" {
		level = os.Getenv("PMGO_LOG_LEVEL")
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format != "" && format != "json" && format != "text" {
		return &logOptionError{"log format " + format + " is not valid (use json or text)"}
	}
	lvl, err := parseLogLevel(level)
	if err != nil {
		return &logOptionError{"log level " + level + " is not valid (use debug, info, warn or error)"}
	}
	slog.SetDefault(jsonlog.New(jsonlog.Options{Format: format, Level: lvl, Out: out}))
	return nil
}

type logOptionError struct{ msg string }

func (e *logOptionError) Error() string { return e.msg }

// observe is the outer middleware chain: request id first, then the access log.
// The access log uses the same *http.Request the router sees, so it can name the
// matched route pattern.
func (a *API) observe(next http.Handler) http.Handler {
	trust := false
	if a.auth != nil {
		trust = a.auth.trust
	}
	opts := jsonlog.AccessOptions{ClientIP: func(r *http.Request) string { return clientIP(r, trust) }}
	return requestid.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the logger is resolved per request so SetupLogging after Handler() still applies
		jsonlog.AccessLog(slog.Default(), opts, next).ServeHTTP(w, r)
	}))
}
