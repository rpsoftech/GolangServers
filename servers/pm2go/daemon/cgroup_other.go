//go:build !linux

package daemon

import (
	"errors"
	"os/exec"
	"runtime"
)

func defaultCgroupEnv() *cgroupEnv {
	return &cgroupEnv{reason: "memory_limit, cpu_limit and pids_limit need Linux cgroup v2 (not supported on " + runtime.GOOS + ")"}
}

func cgroupAttach(*exec.Cmd, string) (func(), error) {
	return func() {}, errors.New("cgroups are only supported on Linux")
}

func cgroupDetach(*exec.Cmd) {}
