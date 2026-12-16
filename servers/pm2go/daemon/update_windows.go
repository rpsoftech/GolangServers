//go:build windows

package daemon

import (
	"os"
	"os/exec"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// freeBytes is the space the calling account can still use on the volume of dir.
func freeBytes(dir string) (uint64, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &total, &free); err != nil {
		return 0, err
	}
	return avail, nil
}

func supervised() bool { return false }

func checkUnitKillMode() error { return nil }

// runsAsService reports whether the Service Control Manager started this
// process. Tests replace it.
var runsAsService = func() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

// execSelf starts the new binary after a clean daemon shutdown. Windows has no
// exec in place. As a service the daemon ends with ErrServiceRestart (exit
// code 1) and the recovery action of the service restarts it 5 s later; the
// applications keep running because the shutdown cleared the job flag
// (releaseJobs). Without a service a detached copy of the command is started.
func execSelf(exe string) error {
	if runsAsService() {
		return ErrServiceRestart
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = os.Environ()
	cmd.SysProcAttr = DetachAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// installNew keeps the running binary as prev and puts next in its place by rename.
func installNew(exe, next, prev string) error { return swapByRename(exe, next, prev) }

// restoreBinary moves prev over the (running) binary.
func restoreBinary(exe, prev string) error { return restoreByRename(exe, prev) }

const stagedExt = true

func reapAdopted(pid int) { forgetJob(pid) }
