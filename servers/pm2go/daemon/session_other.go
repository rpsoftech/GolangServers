//go:build !windows

package daemon

import "os/exec"

// startPrepared starts cmd; only Windows has a second way (session_windows.go).
func startPrepared(cmd *exec.Cmd) error { return cmd.Start() }
