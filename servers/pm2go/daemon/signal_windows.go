//go:build windows

package daemon

import (
	"errors"
	"syscall"
)

// namedSignals is the allow-list of signal names. Windows has no signal
// delivery to other processes: KILL ends the process tree, and INT, TERM,
// HUP and QUIT all map to the graceful stop (CTRL_BREAK_EVENT).
var namedSignals = map[string]syscall.Signal{
	"HUP": syscall.SIGHUP, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT,
	"TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL,
}

func sendSignal(pid int, sig syscall.Signal) error {
	if sig == syscall.SIGKILL {
		killTree(pid)
		return nil
	}
	if !sendCtrlBreak(pid) {
		return errors.New("could not send CTRL_BREAK_EVENT (the process has no console, or it is gone)")
	}
	return nil
}
