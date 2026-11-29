//go:build !windows

package daemon

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

// freeBytes is the space a normal user can still use in dir.
func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// supervised reports whether a service manager restarts the daemon when it
// exits (systemd sets INVOCATION_ID; PMGO_SUPERVISED=1 is for other
// supervisors that restart a daemon that exits).
func supervised() bool {
	return os.Getenv("INVOCATION_ID") != "" || os.Getenv("PMGO_SUPERVISED") == "1"
}

// unitPath is where `pm2go startup` writes the daemon unit.
var unitPath = "/etc/systemd/system/pm2go-daemon.service"

// checkUnitKillMode refuses a restart under a unit that kills the whole
// control group: that would stop every application on update. Units written
// before issue #99 look like that.
func checkUnitKillMode() error {
	if os.Getenv("INVOCATION_ID") == "" {
		return nil
	}
	b, err := os.ReadFile(unitPath)
	if err != nil {
		return nil
	}
	if strings.Contains(string(b), "KillMode=control-group") {
		return fmt.Errorf("%s uses KillMode=control-group: an update would restart every application; run `pm2go startup` (as root) to regenerate it, then retry", unitPath)
	}
	return nil
}

// execSelf starts the (new) binary in place of this process. Under a
// supervisor the daemon simply returns and exits, and the supervisor starts
// the binary that is now at the install path. Without one the process image
// is replaced: same pid, so the children stay children and the new daemon
// adopts them.
func execSelf(exe string) error {
	if supervised() {
		return nil
	}
	return syscall.Exec(exe, os.Args, os.Environ())
}

// reapAdopted collects an exited adopted child that is still our child (after
// exec the daemon keeps its pid and with it its children). ECHILD for a
// process that is not ours is ignored.
func reapAdopted(pid int) {
	var ws syscall.WaitStatus
	_, _ = syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
}
