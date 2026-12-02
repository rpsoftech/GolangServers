//go:build darwin

package daemon

import (
	"net"

	"golang.org/x/sys/unix"
)

const peerPIDSupported = true

// peerPID returns the pid of the process that connected (LOCAL_PEERPID).
func peerPID(c *net.UnixConn) (int, bool) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, false
	}
	var pid int
	var serr error
	if err := raw.Control(func(fd uintptr) {
		pid, serr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil || serr != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}
