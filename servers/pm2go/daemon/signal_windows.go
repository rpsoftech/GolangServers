//go:build windows

package daemon

import (
	"errors"
	"os"
	"syscall"
)

// namedSignals is the allow-list of signal names. Windows has no signal
// delivery to other processes; only KILL does something.
var namedSignals = map[string]syscall.Signal{
	"HUP": syscall.SIGHUP, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT,
	"TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL,
}

func sendSignal(pid int, sig syscall.Signal) error {
	if sig != syscall.SIGKILL {
		return errors.New("only KILL can be sent on windows")
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
