//go:build !windows

package daemon

import "os/exec"

// startCmd starts the child. Only Windows needs more than Start (job object).
func startCmd(cmd *exec.Cmd) error { return cmd.Start() }

func forgetJob(pid int)     {}
func attachAdopted(pid int) {}

// releaseJobs is for Windows: children outlive the daemon on other systems anyway.
func releaseJobs() {}

func isTransientFSError(error) bool { return false }

// scriptCommand runs a command line that holds spaces and no separate arguments.
func scriptCommand(line string) *exec.Cmd { return exec.Command("sh", "-c", line) }

// windowsCommand builds the command for a .bat, .cmd or .ps1 file; nil elsewhere.
func windowsCommand(script string, args []string) *exec.Cmd { return nil }
