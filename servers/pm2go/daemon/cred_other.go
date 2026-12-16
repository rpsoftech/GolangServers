//go:build !linux && !windows

package daemon

import (
	"errors"
	"os/exec"
)

// credPlatform reports whether the platform can start a child as another user.
const credPlatform = false

var applyCred = func(*exec.Cmd, *credential) error {
	return errors.New("uid and gid are only supported on Linux")
}
