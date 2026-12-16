//go:build !windows

package daemon

import (
	"os/exec"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// run_as is Windows only: no sealer, no logon (see runas.go).

func platformSealer() credSealer { return nil }

func platformSecureDir(string) error { return nil }

func verifyLogon(common.Account, []byte) error { return errRunAsPlatform }

func releaseCredPlatform(*exec.Cmd) {}

// startHint explains the error of a start that used a token: nothing to add.
func startHint(_ *exec.Cmd, err error) error { return err }
