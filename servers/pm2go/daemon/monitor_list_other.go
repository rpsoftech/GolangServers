//go:build !linux && !windows

package daemon

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// listProcesses uses ps (development targets such as macOS). The executable is
// the first word of the command line, so a path with spaces is cut there;
// match by command line for such programs.
func listProcesses() ([]procEntry, error) {
	b, err := exec.Command("ps", "-axo", "pid=,command=").Output()
	if err != nil && len(b) == 0 {
		return nil, err
	}
	var out []procEntry
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		pidS, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidS)
		if err != nil {
			continue
		}
		rest = strings.TrimSpace(rest)
		exe, _, _ := strings.Cut(rest, " ")
		e := procEntry{pid: pid, name: filepath.Base(exe), cmdline: rest}
		if filepath.IsAbs(exe) {
			e.path = exe
		}
		out = append(out, e)
	}
	return out, nil
}
