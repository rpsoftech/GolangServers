package whatsapp_core

import (
	"log/slog"

	"github.com/rpsoftech/golang-servers/utility/ops/levellog"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// clientLog gives the log lines of whatsmeow from level min on to levellog. Its
// own logger writes all levels to stdout. In DEBUG whatsmeow writes everything it
// sends and gets, so keep min higher.
type clientLog struct {
	module string
	min    slog.Level
}

func (l clientLog) Sub(module string) waLog.Logger {
	return clientLog{l.module + "/" + module, l.min}
}

func (l clientLog) Debugf(msg string, args ...any) {
	l.write(slog.LevelDebug, levellog.Debugf, msg, args)
}
func (l clientLog) Infof(msg string, args ...any) { l.write(slog.LevelInfo, levellog.Infof, msg, args) }
func (l clientLog) Warnf(msg string, args ...any) { l.write(slog.LevelWarn, levellog.Warnf, msg, args) }
func (l clientLog) Errorf(msg string, args ...any) {
	l.write(slog.LevelError, levellog.Errorf, msg, args)
}

func (l clientLog) write(level slog.Level, logf func(string, ...any), msg string, args []any) {
	if level >= l.min {
		logf("["+l.module+"] "+msg, args...)
	}
}
