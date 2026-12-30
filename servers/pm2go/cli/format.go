package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func humanDuration(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func humanBytes(b int64) string {
	switch {
	case b <= 0:
		return "0b"
	case b < 1<<10:
		return fmt.Sprintf("%db", b)
	case b < 1<<20:
		return fmt.Sprintf("%.1fkb", float64(b)/(1<<10))
	case b < 1<<30:
		return fmt.Sprintf("%.1fmb", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%.1fgb", float64(b)/(1<<30))
}

func printTable(w io.Writer, infos []common.ProcessInfo) {
	if len(infos) == 0 {
		fmt.Fprintln(w, "no processes")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	health := false // the column shows only when an app has a health_check
	for _, i := range infos {
		health = health || i.Health != ""
	}
	head := "ID\tNAME\tNAMESPACE\tPID\tUPTIME\tRESTARTS\tSTATUS\tCPU\tMEM"
	if health {
		head += "\tHEALTH"
	}
	fmt.Fprintln(tw, head)
	for _, i := range infos {
		ns := i.Namespace
		if ns == "" {
			ns = "default"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\t%d\t%s\t%.1f%%\t%s",
			i.ID, i.Name, ns, i.PID, humanDuration(i.UptimeMs), i.Restarts, statusLabel(i), i.CPU, humanBytes(i.MemoryB))
		if health {
			h := i.Health
			if h == "" {
				h = "-"
			}
			fmt.Fprint(tw, "\t"+h)
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
}

// statusLabel is the status column: a monitor-only entry that is not running
// is "offline" (its status is errored, so alerts fire), and an online one is
// marked so nobody expects a restart from pm2go.
func statusLabel(i common.ProcessInfo) string {
	if i.Monitor == "" {
		return i.Status
	}
	if i.Status == common.StatusOnline {
		return "online (monitor)"
	}
	return "offline (monitor)"
}

func printDescribe(w io.Writer, i common.ProcessInfo) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	row := func(k string, v any) { fmt.Fprintf(tw, "%s\t%v\n", k, v) }
	row("name", i.Name)
	row("id", i.ID)
	row("namespace", i.Namespace)
	row("status", statusLabel(i))
	if i.Monitor != "" {
		row("monitor", i.Monitor+" (pm2go never starts, stops or kills it)")
		if i.MonitorDetail != "" {
			row("monitor detail", i.MonitorDetail)
		}
		if m := i.Config.Match; m != nil {
			row("match", fmt.Sprintf("exe=%q path=%q cmdline=%q pid_file=%q", m.Exe, m.Path, m.Cmdline, m.PidFile))
		}
		if i.Config.MonitorService != "" {
			row("service", i.Config.MonitorService)
		}
	}
	if i.Health != "" {
		if i.HealthDetail != "" {
			row("health", i.Health+" ("+i.HealthDetail+")")
		} else {
			row("health", i.Health)
		}
	}
	row("pid", i.PID)
	if l := i.Limits; l != nil {
		var parts []string
		if i.Config.MemoryLimit != "" {
			parts = append(parts, "memory "+string(i.Config.MemoryLimit))
		}
		if i.Config.CPULimit > 0 {
			parts = append(parts, fmt.Sprintf("cpu %g cores", i.Config.CPULimit))
		}
		if i.Config.PidsLimit > 0 {
			parts = append(parts, fmt.Sprintf("pids %d", i.Config.PidsLimit))
		}
		row("limits", strings.Join(parts, ", "))
		row("limit hits", fmt.Sprintf("oom kills %d, cpu throttled %dx (%d ms)", l.OOMKills, l.Throttled, l.ThrottledMs))
	}
	row("restarts", i.Restarts)
	row("unstable restarts", i.Unstable)
	row("uptime", humanDuration(i.UptimeMs))
	row("cpu", fmt.Sprintf("%.1f%%", i.CPU))
	row("memory", humanBytes(i.MemoryB))
	if i.ExitCode != nil {
		row("last exit code", *i.ExitCode)
	}
	if i.ExitSignal != "" {
		row("last exit", "killed by signal: "+i.ExitSignal)
	}
	if i.ExitNote != "" {
		row("last exit note", i.ExitNote)
	}
	row("script", i.Config.Script)
	row("args", strings.Join(i.Config.Args, " "))
	row("interpreter", i.Config.Interpreter)
	row("exec cwd", i.Config.Cwd)
	row("autorestart", i.Config.AutorestartEnabled())
	row("max restarts", i.Config.MaxRestartsOrDefault())
	row("min uptime", fmt.Sprintf("%dms", i.Config.MinUptimeOrDefault()))
	row("kill timeout", fmt.Sprintf("%dms", i.Config.KillTimeoutOrDefault()))
	if i.Config.StopCommand != "" {
		row("stop command", i.Config.StopCommand)
	}
	if i.Config.UserSession != "" {
		row("user session", i.Config.UserSession)
	}
	if i.Config.RunAs != "" {
		row("run as", i.Config.RunAs) // the account name only; the password is never part of the config
	}
	row("out log", i.OutLog)
	row("error log", i.ErrLog)
	row("created", time.UnixMilli(i.CreatedAt).Format(time.RFC3339))
	tw.Flush()
}
