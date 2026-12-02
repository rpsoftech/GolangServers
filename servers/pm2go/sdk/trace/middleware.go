package trace

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"time"
)

// Middleware traces every request: one root span per request with the method,
// the route label (the ServeMux pattern, SetRoute, or the normalised path),
// status, duration and bytes written. Wrap the whole router with it so the
// route pattern is known after the handler ran:
//
//	http.ListenAndServe(addr, trace.Middleware(mux))
//
// A panic in the handler is recorded as an error and then raised again, so the
// server's own recovery (or sdk.RecoverMiddleware outside this one) still sees it.
func Middleware(next http.Handler) http.Handler { return def.middleware(next) }

func (c *collector) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.ensure() {
			next.ServeHTTP(w, r)
			return
		}
		cfg := c.cfg.Load()
		start := time.Now()
		ts := acquire(c, start, cfg.maxSpans, cfg.sampleRate >= 1 || (cfg.sampleRate > 0 && rand.Float64() < cfg.sampleRate))
		r2 := r.WithContext(context.WithValue(r.Context(), ctxKey{}, ts.rootSpan))
		rw := &ts.rw
		rw.ResponseWriter = w
		var rec any
		func() {
			defer func() { rec = recover() }()
			next.ServeHTTP(rw, r2)
		}()
		fi := finishInfo{method: r.Method, status: rw.statusCode(), end: time.Now()}
		if rec != nil && !errors.Is(asError(rec), http.ErrAbortHandler) {
			fi.panicked, fi.panicMsg = true, fmt.Sprint(rec)
			if !rw.wrote {
				fi.status = 500
			}
		}
		ts.mu.Lock()
		route := ts.route
		ts.mu.Unlock()
		if route == "" {
			route = patternPath(r2.Pattern)
		}
		if route == "" {
			if fi.status == http.StatusNotFound {
				route = unmatchedRoute
			} else {
				route = normalizePath(r.URL.Path)
			}
		}
		fi.route = route
		c.finish(ts, fi)
		ts.release()
		if rec != nil {
			panic(rec)
		}
	})
}

func asError(v any) error {
	if e, ok := v.(error); ok {
		return e
	}
	return nil
}

// respWriter records the status and the bytes written. It passes Flush,
// Hijack and ReadFrom through and exposes the original writer for
// http.ResponseController.
type respWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (w *respWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *respWriter) WriteHeader(code int) {
	if !w.wrote {
		// 1xx informational responses do not end the handler's response
		if code >= 200 || code == http.StatusSwitchingProtocols {
			w.status, w.wrote = code, true
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *respWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *respWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	var n int64
	var err error
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
	}
	w.bytes += n
	return n, err
}

func (w *respWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		if !w.wrote {
			w.status, w.wrote = http.StatusOK, true
		}
		f.Flush()
	}
}

func (w *respWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("trace: the underlying ResponseWriter does not support hijacking")
	}
	if !w.wrote {
		w.status, w.wrote = http.StatusSwitchingProtocols, true
	}
	return h.Hijack()
}

func (w *respWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
