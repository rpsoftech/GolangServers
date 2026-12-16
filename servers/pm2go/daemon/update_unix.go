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

// supervised reports whether the operator asked for "exit and let the
// supervisor start the new binary" instead of the default exec in place
// (PMGO_SUPERVISED=1). The default also works under systemd: the process
// keeps its pid, so the unit never sees the service stop. Detecting systemd
// through INVOCATION_ID is not reliable (a daemon spawned by a CLI that itself
// ran inside a service inherits it), so nothing is guessed.
func supervised() bool { return os.Getenv("PMGO_SUPERVISED") == "1" }

// unitPath is where `pm2go startup` writes the daemon unit.
var unitPath = "/etc/systemd/system/pm2go-daemon.service"

// checkUnitKillMode refuses an exit-and-restart update under a unit that
// kills the whole control group: that would stop every application. Units
// written before issue #99 look like that. With the default exec in place
// nothing is stopped, so nothing is checked.
func checkUnitKillMode() error {
	if !supervised() {
		return nil
	}
	b, err := os.ReadFile(unitPath)
	if err != nil {
		return nil
	}
	if strings.Contains(string(b), "KillMode=control-group") {
		return fmt.Errorf("%s uses KillMode=control-group: a restart would stop every application; run `pm2go startup` (as root) to regenerate it, then retry", unitPath)
	}
	return nil
}

// execSelf starts the (new) binary in place of this process: same pid, so the
// children stay children and the new daemon adopts them, and a service
// manager sees no restart. With PMGO_SUPERVISED=1 the daemon returns and exits
// instead, and the supervisor starts the binary at the install path.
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

// installNew keeps the current binary as prev and puts next in its place. A
// hard link leaves the running inode alone, then the rename is atomic.
func installNew(exe, next, prev string) error {
	os.Remove(prev)
	if err := os.Link(exe, prev); err != nil {
		if err := copyFile(exe, prev); err != nil {
			return fmt.Errorf("keep the old binary: %w", err)
		}
	}
	if err := os.Rename(next, exe); err != nil {
		return fmt.Errorf("install the new binary: %w", err)
	}
	return nil
}

// restoreBinary moves prev over the binary (atomic rename).
func restoreBinary(exe, prev string) error { return os.Rename(prev, exe) }

const stagedExt = false
