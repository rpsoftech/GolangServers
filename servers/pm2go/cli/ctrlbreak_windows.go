//go:build windows

package cli

import (
	"errors"
	"strconv"

	"github.com/rpsoftech/golang-servers/servers/pm2go/daemon"
)

// cmdCtrlBreak is the hidden helper: `pm2go __ctrlbreak <pid>` sends
// CTRL_BREAK_EVENT to the process group of pid.
func cmdCtrlBreak(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: __ctrlbreak <pid>")
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil {
		return err
	}
	return daemon.RunCtrlBreak(pid)
}
