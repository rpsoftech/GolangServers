package common

import (
	"fmt"
	"regexp"
	"strings"
)

// MonitorMatch says how pm2go finds the process of a monitor-only entry. At
// least one field is required; when several are set, all of them must match.
type MonitorMatch struct {
	Exe     string `json:"exe,omitempty"`      // executable file name, compared case-insensitively ("app.exe")
	Path    string `json:"path,omitempty"`     // full path of the executable, compared case-insensitively on Windows and macOS
	Cmdline string `json:"cmdline,omitempty"`  // regular expression searched in the command line
	PidFile string `json:"pid_file,omitempty"` // file holding the pid of the process
}

// Empty reports whether no field is set.
func (m *MonitorMatch) Empty() bool {
	return m == nil || (m.Exe == "" && m.Path == "" && m.Cmdline == "" && m.PidFile == "")
}

// IsMonitor reports whether the entry is only watched: pm2go never starts,
// stops, restarts or kills it.
func (c AppConfig) IsMonitor() bool { return c.MonitorOnly || c.MonitorService != "" }

// MonitorKind is "service", "process" or "" for a normal app.
func (c AppConfig) MonitorKind() string {
	switch {
	case c.MonitorService != "":
		return "service"
	case c.MonitorOnly:
		return "process"
	}
	return ""
}

// MonitorOnlyError is the error for a control action on a monitor-only entry.
func MonitorOnlyError(name, action string) error {
	return fmt.Errorf("%q is monitor-only: pm2go does not %s it. Remove the entry with `pm2go delete %s` to stop watching it", name, action, name)
}

// maxMonitorField bounds every match field.
const maxMonitorField = 1024

// checkMonitor validates the monitor fields. A normal app with monitor
// options set is refused so a typo cannot silently start nothing.
var checkMonitor = eachApp(func(a AppConfig) []Problem {
	var out []Problem
	if !a.IsMonitor() {
		if !a.Match.Empty() {
			out = append(out, bad("match", "match is only used with monitor_only: true")...)
		}
		return out
	}
	if a.MonitorOnly && a.MonitorService != "" {
		out = append(out, bad("monitor_service", "monitor_only and monitor_service are alternatives, set one")...)
	}
	if a.MonitorService != "" {
		if !a.Match.Empty() {
			out = append(out, bad("match", "match is not used with monitor_service")...)
		}
		if len(a.MonitorService) > 256 || strings.ContainsAny(a.MonitorService, "/\\\x00") {
			out = append(out, bad("monitor_service", "%q is not a valid service name", a.MonitorService)...)
		}
	} else {
		if a.Match.Empty() {
			out = append(out, bad("match", "monitor_only needs match with at least one of exe, path, cmdline, pid_file")...)
		} else {
			for k, v := range map[string]string{"exe": a.Match.Exe, "path": a.Match.Path, "cmdline": a.Match.Cmdline, "pid_file": a.Match.PidFile} {
				if len(v) > maxMonitorField {
					out = append(out, bad("match."+k, "is longer than %d characters", maxMonitorField)...)
				}
			}
			if a.Match.Exe != "" && strings.ContainsAny(a.Match.Exe, `/\`) {
				out = append(out, bad("match.exe", "%q is a file name, use match.path for a full path", a.Match.Exe)...)
			}
			if a.Match.Cmdline != "" {
				if _, err := regexp.Compile(a.Match.Cmdline); err != nil {
					out = append(out, bad("match.cmdline", "not a valid regular expression: %v", err)...)
				}
			}
		}
	}
	for _, k := range []struct {
		key string
		set bool
	}{
		{"instances", a.Instances > 1}, {"watch", a.Watch}, {"cron_restart", a.CronRestart != ""}, {"listen", a.Listen != ""},
		{"max_memory_restart", a.MaxMemoryRestartMB > 0}, {"wait_ready", a.WaitReady}, {"health_check", a.HealthCheck != nil},
		{"depends_on", len(a.DependsOn) > 0}, {"memory_limit", a.MemoryLimit != ""}, {"cpu_limit", a.CPULimit > 0}, {"pids_limit", a.PidsLimit > 0},
		{"uid", a.UID != ""}, {"gid", a.GID != ""}, {"interpreter", a.Interpreter != ""}, {"env_file", len(a.EnvFile) > 0},
	} {
		if k.set {
			out = append(out, bad(k.key, "is not used by a monitor-only entry (pm2go never starts it)")...)
		}
	}
	return out
})

func init() { RegisterValidator(checkMonitor) }
