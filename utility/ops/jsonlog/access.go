package jsonlog

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/utility/ops/requestid"
)

// AccessOptions configures AccessLog.
type AccessOptions struct {
	// ClientIP names the client of a request (default: the host of RemoteAddr).
	ClientIP func(*http.Request) string
	// QuietPatterns are route patterns logged at debug level (default: "GET /healthz").
	QuietPatterns []string
}

type statusWriter struct {
	http.ResponseWriter
	status   int
	bytes    int64
	hijacked bool
	onHijack func()
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("jsonlog: response writer does not support hijacking")
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		w.hijacked = true
		w.status = http.StatusSwitchingProtocols
		if w.onHijack != nil {
			w.onHijack()
		}
	}
	return conn, rw, err
}

// AccessLog logs one line per request after it ends: method, route pattern
// (never the raw path), status, duration, bytes, request id, client ip and the
// user when known. It never logs bodies, query strings or headers. A connection
// upgraded to a WebSocket is logged once, at the upgrade. Put it inside
// requestid.Middleware and hand the same *http.Request to the router (do not
// copy it with WithContext between this middleware and the mux) so the matched
// pattern can be read.
func AccessLog(l *slog.Logger, o AccessOptions, next http.Handler) http.Handler {
	quiet := map[string]bool{"GET /healthz": true}
	if o.QuietPatterns != nil {
		quiet = map[string]bool{}
		for _, p := range o.QuietPatterns {
			quiet[p] = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		holder := &userHolder{}
		r = r.WithContext(context.WithValue(r.Context(), userKey{}, holder))
		sw := &statusWriter{ResponseWriter: w}
		emit := func(msg string) {
			route := r.Pattern
			if route == "" {
				route = "unmatched"
			}
			lvl := slog.LevelInfo
			if quiet[route] {
				lvl = slog.LevelDebug
			}
			ip := ""
			if o.ClientIP != nil {
				ip = o.ClientIP(r)
			} else if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				ip = h
			} else {
				ip = r.RemoteAddr
			}
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			attrs := []slog.Attr{
				slog.String("method", r.Method),
				slog.String("route", route),
				slog.Int("status", status),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
				slog.Int64("bytes", sw.bytes),
				slog.String("request_id", requestid.FromRequest(r)),
				slog.String("client_ip", ip),
			}
			if holder.id != "" {
				attrs = append(attrs, slog.String("user", holder.id))
			}
			l.LogAttrs(context.Background(), lvl, msg, attrs...)
		}
		sw.onHijack = func() { emit("websocket upgrade") }
		next.ServeHTTP(sw, r)
		if !sw.hijacked {
			emit("request")
		}
	})
}

// PathForLog is a helper for code that must mention a path: it drops the query.
func PathForLog(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		return p[:i]
	}
	return p
}
