// Package levellog writes log lines with a level: DEBUG, INFO, WARN or ERROR.
// After Setup, errors go to stderr and everything else to stdout, so a process
// manager like pm2 shows only errors in its error log. The standard log package
// alone writes everything to stderr.
//
// The functions use the default slog logger. A program that does not call Setup
// still gets every line on stderr, with the level and without DEBUG.
package levellog

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/rpsoftech/golang-servers/utility/ops/jsonlog"
)

// LevelEnv is the environment variable with the lowest level to write: debug,
// info (default), warn or error.
const LevelEnv = "LOG_LEVEL"

// Setup makes the split logger the default. Call it once at startup, after the
// env file is loaded. Lines of the standard log package have no level and count
// as INFO from then on.
func Setup() {
	level, err := jsonlog.ParseLevel(os.Getenv(LevelEnv))
	if err != nil {
		level = slog.LevelInfo
	}
	slog.SetDefault(New(os.Stdout, os.Stderr, level))
	if err != nil {
		Warnf("[config] %s must be debug, info, warn or error, so it is info", LevelEnv)
	}
}

// New returns a logger that writes errors to errOut and the other lines from
// level on to out.
func New(out, errOut io.Writer, level slog.Level) *slog.Logger {
	return slog.New(split{
		out:    jsonlog.New(jsonlog.Options{Format: "text", Level: level, Out: out}).Handler(),
		errOut: jsonlog.New(jsonlog.Options{Format: "text", Level: level, Out: errOut}).Handler(),
	})
}

type split struct{ out, errOut slog.Handler }

func (s split) pick(level slog.Level) slog.Handler {
	if level >= slog.LevelError {
		return s.errOut
	}
	return s.out
}

func (s split) Enabled(ctx context.Context, level slog.Level) bool {
	return s.pick(level).Enabled(ctx, level)
}

func (s split) Handle(ctx context.Context, record slog.Record) error {
	return s.pick(record.Level).Handle(ctx, record)
}

func (s split) WithAttrs(attrs []slog.Attr) slog.Handler {
	return split{s.out.WithAttrs(attrs), s.errOut.WithAttrs(attrs)}
}

func (s split) WithGroup(name string) slog.Handler {
	return split{s.out.WithGroup(name), s.errOut.WithGroup(name)}
}

// DebugOn reports whether DEBUG lines are written, for a line that is costly to
// make.
func DebugOn() bool {
	return slog.Default().Enabled(context.Background(), slog.LevelDebug)
}

func logf(level slog.Level, format string, args []any) {
	ctx := context.Background()
	if logger := slog.Default(); logger.Enabled(ctx, level) {
		logger.Log(ctx, level, fmt.Sprintf(format, args...))
	}
}

// Debugf is for details that only help to find a fault.
func Debugf(format string, args ...any) { logf(slog.LevelDebug, format, args) }

// Infof is for what happens in normal work.
func Infof(format string, args ...any) { logf(slog.LevelInfo, format, args) }

// Warnf is for a problem that the program deals with itself, like a retry.
func Warnf(format string, args ...any) { logf(slog.LevelWarn, format, args) }

// Errorf is for a problem that loses something or that a person must solve.
func Errorf(format string, args ...any) { logf(slog.LevelError, format, args) }

// Fatalf is Errorf and then ends the program with exit code 1.
func Fatalf(format string, args ...any) {
	Errorf(format, args...)
	os.Exit(1)
}
