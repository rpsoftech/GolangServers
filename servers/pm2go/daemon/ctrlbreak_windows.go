//go:build windows

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// Graceful stop on Windows is CTRL_BREAK_EVENT sent to the process group of the
// child (it is started with CREATE_NEW_PROCESS_GROUP, so the group id is its
// pid). A console event can only be sent from a process attached to the
// child's console, and the daemon (often a service) has none, so a short
// helper process attaches to the child's console and sends the event:
// `pm2go __ctrlbreak <pid>`. The child runs with CREATE_NO_WINDOW, which gives
// it a console without a window. A program without a console handler is
// ended by the event; a program that handles it (Go os.Interrupt, Node
// SIGBREAK, Python signal.SIGBREAK) can shut down cleanly. If it does not exit within
// kill_timeout, the job is terminated.

var (
	procAttachConsole = kernel32.NewProc("AttachConsole")
	procFreeConsole   = kernel32.NewProc("FreeConsole")
	procSetCtrlHdl    = kernel32.NewProc("SetConsoleCtrlHandler")
)

// CtrlBreakCommand is the hidden CLI subcommand that runs RunCtrlBreak.
const CtrlBreakCommand = "__ctrlbreak"

// ctrlBreakHelper builds the helper process. Tests replace it with their own
// binary.
var ctrlBreakHelper = defaultCtrlBreakHelper

// defaultCtrlBreakHelper runs this executable as `__ctrlbreak <pid>`. It
// returns nil inside a Go test binary: that binary would run its whole test
// suite as the "helper".
func defaultCtrlBreakHelper(ctx context.Context, pid int) *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	if strings.HasSuffix(strings.ToLower(exe), ".test.exe") {
		return nil
	}
	return exec.CommandContext(ctx, exe, CtrlBreakCommand, fmt.Sprint(pid))
}

// RunCtrlBreak is the helper's work: attach to the console of pid and send
// CTRL_BREAK_EVENT to its process group.
func RunCtrlBreak(pid int) error {
	if pid <= 0 {
		return errors.New("a pid is required")
	}
	procFreeConsole.Call()
	if r, _, err := procAttachConsole.Call(uintptr(pid)); r == 0 {
		return fmt.Errorf("attach to the console of pid %d: %w", pid, err)
	}
	defer procFreeConsole.Call()
	procSetCtrlHdl.Call(0, 1) // ignore Ctrl+C in this helper
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)); err != nil {
		return fmt.Errorf("send CTRL_BREAK_EVENT to group %d: %w", pid, err)
	}
	time.Sleep(100 * time.Millisecond) // let the event reach the group before the console goes away
	return nil
}

// sendCtrlBreak asks the process group of pid to stop. It reports whether the
// event was sent.
func sendCtrlBreak(pid int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := ctrlBreakHelper(ctx, pid)
	if cmd == nil {
		return false
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	// An app with user_session has its console in the user's session.
	if handled, err := runInSessionOf(ctx, pid, cmd); handled {
		if err != nil {
			fmt.Fprintf(os.Stderr, "pm2go: graceful stop of pid %d in the user's session: %v\n", pid, err)
		}
		return err == nil
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pm2go: graceful stop of pid %d: %v %s\n", pid, err, out)
		return false
	}
	return true
}
