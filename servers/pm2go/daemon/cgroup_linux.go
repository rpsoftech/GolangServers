//go:build linux

package daemon

import (
	"os"
	"os/exec"
	"syscall"
)

func defaultCgroupEnv() *cgroupEnv {
	return &cgroupEnv{supported: true, mount: "/sys/fs/cgroup", self: "/proc/self/cgroup", useFD: true, moveSelf: true}
}

// cgroupAttach makes cmd start inside dir with CLONE_INTO_CGROUP, so the
// child is never outside the limits, not even between fork and exec. The
// returned func closes the descriptor after Start.
func cgroupAttach(cmd *exec.Cmd, dir string) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return func() {}, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = int(f.Fd())
	return func() { f.Close() }, nil
}

// cgroupDetach undoes cgroupAttach for a retry that moves the pid afterwards.
func cgroupDetach(cmd *exec.Cmd) {
	if cmd.SysProcAttr != nil {
		cmd.SysProcAttr.UseCgroupFD = false
		cmd.SysProcAttr.CgroupFD = 0
	}
}
