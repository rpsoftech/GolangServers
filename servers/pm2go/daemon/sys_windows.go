//go:build windows

package daemon

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Each child gets its own process group (the target of CTRL_BREAK_EVENT) and a
// console without a window (so the event can be delivered, and no window
// opens when the daemon is a service). It also runs in a Job Object, see
// job_windows.go.
func setProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	cmd.SysProcAttr.HideWindow = true
}

// signalGroup is the Windows stop: graceful sends CTRL_BREAK_EVENT to the
// group (or, when that cannot be delivered, ends the tree at once), kill ends
// the whole tree through the job object.
func signalGroup(pid int, kill bool) {
	if kill {
		killTree(pid)
		return
	}
	if !sendCtrlBreak(pid) {
		// The event cannot be delivered (no console, helper failed): waiting
		// for kill_timeout would only delay the inevitable.
		killTree(pid)
	}
}

// DetachAttr starts the daemon detached from the console
// (CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS).
func DetachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: 0x00000200 | 0x00000008}
}
