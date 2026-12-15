//go:build windows

package daemon

import (
	"errors"
	"strconv"

	"golang.org/x/sys/windows"
)

// Adoption identifies a process by pid plus creation time (GetProcessTimes):
// a pid that Windows hands out again later has another creation time, so it is
// never mistaken for the recorded process. The values are read with
// PROCESS_QUERY_LIMITED_INFORMATION, which works for other accounts' processes.

var errNoProcInfo = errors.New("process not found")

const procQuery = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE

// procStartTime is the creation time as the FILETIME number in decimal.
func procStartTime(pid int) (string, error) {
	h, err := windows.OpenProcess(procQuery, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return creationOf(h)
}

func creationOf(h windows.Handle) (string, error) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return "", err
	}
	return strconv.FormatUint(ftUint64(creation), 10), nil
}

func procCmdline(pid int) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return commandLine(h), nil
}

// processAlive is true while the process has not ended. A handle that someone
// else still holds keeps a dead process visible, so the wait state decides.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(procQuery, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}
