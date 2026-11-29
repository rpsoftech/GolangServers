//go:build linux

package daemon

import (
	"os/exec"
	"syscall"
)

// credPlatform reports whether the platform can start a child as another user.
const credPlatform = true

// applyCred makes the child start with the credential. setProcAttr has
// already created cmd.SysProcAttr.
var applyCred = func(cmd *exec.Cmd, c *credential) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Credential = &syscall.Credential{Uid: c.uid, Gid: c.gid, Groups: c.groups}
	return nil
}
