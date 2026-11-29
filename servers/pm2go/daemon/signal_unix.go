//go:build !windows

package daemon

import "syscall"

// namedSignals is the allow-list of signal names (without the SIG prefix).
var namedSignals = map[string]syscall.Signal{
	"HUP": syscall.SIGHUP, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT,
	"USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2, "TERM": syscall.SIGTERM,
	"KILL": syscall.SIGKILL, "CONT": syscall.SIGCONT, "STOP": syscall.SIGSTOP,
	"WINCH": syscall.SIGWINCH,
}

// sendSignal signals the process itself, not its group.
func sendSignal(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }
