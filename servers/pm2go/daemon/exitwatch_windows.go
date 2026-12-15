//go:build windows

package daemon

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// watchExit returns a channel closed when the process is gone: it waits on the
// process handle, which is signalled at exit. A pid that now has another
// creation time is a different process and counts as gone.
func watchExit(pid int, start string) <-chan struct{} {
	ch := make(chan struct{})
	h, err := windows.OpenProcess(procQuery, false, uint32(pid))
	if err != nil {
		if processAlive(pid) { // exists but cannot be opened for waiting: poll
			return pollExit(pid, start)
		}
		close(ch)
		return ch
	}
	if st, err := creationOf(h); err != nil || st != start {
		windows.CloseHandle(h)
		close(ch)
		return ch
	}
	go func() {
		defer close(ch)
		defer windows.CloseHandle(h)
		_, _ = windows.WaitForSingleObject(h, windows.INFINITE)
	}()
	return ch
}

func recoverListenerFD(pid, fd int) (*os.File, error) {
	return nil, errors.New("a shared socket is not supported on windows")
}
