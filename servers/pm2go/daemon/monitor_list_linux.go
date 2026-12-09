//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// listProcesses reads /proc. exe and the command line of other users' processes
// are unreadable without root; the name then falls back to the kernel's comm
// (15 characters), so match by command line or run the daemon as root for those.
func listProcesses() ([]procEntry, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	boot := bootTime()
	var out []procEntry
	for _, d := range ents {
		pid, err := strconv.Atoi(d.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join("/proc", d.Name())
		e := procEntry{pid: pid}
		if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
			e.path = strings.TrimSuffix(exe, " (deleted)")
			e.name = filepath.Base(e.path)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
			e.cmdline = strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
		}
		if f, err := procStatFields(pid); err == nil {
			if t, err := strconv.ParseFloat(f[19], 64); err == nil && !boot.IsZero() {
				e.started = boot.Add(time.Duration(t / clkTck * float64(time.Second)))
			}
		}
		if e.name == "" {
			if b, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
				e.name = strings.TrimSpace(string(b))
			}
		}
		if e.name == "" {
			continue // the process ended while listing
		}
		out = append(out, e)
	}
	return out, nil
}

// bootTime is the boot time from /proc/stat (btime), zero when unreadable.
func bootTime() time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "btime "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return time.Unix(n, 0)
			}
		}
	}
	return time.Time{}
}
