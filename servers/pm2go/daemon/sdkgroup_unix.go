//go:build !windows

package daemon

import "syscall"

// groupOf returns the process group of pid. Managed children are group leaders.
func groupOf(pid int) (int, error) { return syscall.Getpgid(pid) }
