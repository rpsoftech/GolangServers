package sdk

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
)

// Error report levels.
const (
	LevelError   = "error"
	LevelWarning = "warning"
	LevelFatal   = "fatal"
)

const (
	maxErrMessage = 8 << 10
	maxErrStack   = 32 << 10
)

type errorReport struct {
	Message     string
	Stack       string
	Fingerprint string
	Level       string
}

// ReportOption changes one error report.
type ReportOption func(*errorReport)

// WithLevel sets the report level: LevelError (default), LevelWarning or LevelFatal.
func WithLevel(l string) ReportOption { return func(r *errorReport) { r.Level = l } }

// WithFingerprint groups reports by key instead of by message shape.
func WithFingerprint(key string) ReportOption { return func(r *errorReport) { r.Fingerprint = key } }

// NotifyError reports err to pm2go, where it shows up under Issues with the
// stack of this call. It never blocks, and does nothing when the app does not
// run under pm2go or err is nil.
func NotifyError(err error, opts ...ReportOption) {
	if err == nil {
		return
	}
	c := current()
	if c == nil {
		return
	}
	r := errorReport{Message: err.Error(), Stack: stack(2), Level: LevelError}
	var pe *panicError
	if errors.As(err, &pe) {
		r.Stack = pe.stack
	}
	for _, o := range opts {
		o(&r)
	}
	c.enqueueError(r)
}

// NotifyPanic reports a recovered panic value with the stack of the panic.
// Call it from a deferred function: defer func(){ if v := recover(); v != nil { sdk.NotifyPanic(v); panic(v) } }().
func NotifyPanic(v any) {
	if current() == nil {
		return
	}
	NotifyError(&panicError{v: v, stack: stack(3)}, WithLevel(LevelFatal))
}

type panicError struct {
	v     any
	stack string
}

func (p *panicError) Error() string { return fmt.Sprintf("panic: %v", p.v) }

// RecoverMiddleware reports panics in handlers and answers 500. A panic with
// http.ErrAbortHandler is passed on unchanged, like net/http does.
func RecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				NotifyError(&panicError{v: v, stack: stack(3)}, WithLevel(LevelFatal))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// stack formats the call stack, skipping skip frames above the caller.
func stack(skip int) string {
	pcs := make([]uintptr, 32)
	n := runtime.Callers(skip+1, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	for {
		f, more := frames.Next()
		fmt.Fprintf(&b, "%s\n\t%s:%d\n", f.Function, f.File, f.Line)
		if !more {
			break
		}
	}
	return b.String()
}
