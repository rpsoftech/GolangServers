package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"text/tabwriter"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// cmdSendSignal sends a signal to the process (not the group) of the target.
func cmdSendSignal(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: sendSignal <SIGNAL> <id|name|namespace|all>")
	}
	var res []common.SignalResult
	if err := call(common.MethodSignal, common.SignalParams{Target: args[1], Signal: args[0]}, &res); err != nil {
		return err
	}
	printSignalResults(os.Stdout, res)
	return nil
}

func printSignalResults(w io.Writer, res []common.SignalResult) {
	for _, r := range res {
		if r.Sent {
			fmt.Fprintf(w, "sent %s to %s (id %d, pid %d)\n", r.Signal, r.Name, r.ID, r.PID)
		} else {
			fmt.Fprintf(w, "skipped %s (id %d): %s\n", r.Name, r.ID, r.Skipped)
		}
	}
}

// cmdEnv prints the environment a process is started with.
func cmdEnv(args []string) error {
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	show := fs.Bool("show-secrets", false, "do not mask values of TOKEN, SECRET, PASSWORD and KEY variables")
	pos, _, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: env <id|name|namespace|all> [--show-secrets]")
	}
	var res []common.EnvResult
	if err := call(common.MethodEnv, common.EnvParams{Target: pos[0], ShowSecrets: *show}, &res); err != nil {
		return err
	}
	printEnv(os.Stdout, res)
	return nil
}

// printEnv writes KEY=VALUE lines; with more than one process each block gets
// a "# name (id N, instance M)" header and blocks are separated by a blank line.
func printEnv(w io.Writer, res []common.EnvResult) {
	for n, r := range res {
		if len(res) > 1 {
			if n > 0 {
				fmt.Fprintln(w)
			}
			fmt.Fprintf(w, "# %s (id %d, instance %d)\n", r.Name, r.ID, r.Instance)
		}
		for _, l := range r.Env {
			fmt.Fprintln(w, l)
		}
	}
}

// cmdTrigger calls an SDK action of an app through the daemon.
func cmdTrigger(args []string) error {
	fs := flag.NewFlagSet("trigger", flag.ContinueOnError)
	inst := fs.Int("instance", -1, "call this instance only")
	pos, _, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 || len(pos) > 3 {
		return errors.New("usage: trigger <app> <action> [json args] [--instance N]")
	}
	tp := common.TriggerParams{Target: pos[0], Action: pos[1]}
	if len(pos) == 3 {
		var obj map[string]any
		if err := json.Unmarshal([]byte(pos[2]), &obj); err != nil || obj == nil {
			return errors.New("args must be a JSON object, for example '{\"msg\":\"hi\"}'")
		}
		tp.Args = json.RawMessage(pos[2])
	}
	if *inst >= 0 {
		tp.Instance = inst
	}
	var res json.RawMessage
	if err := call(common.MethodTrigger, tp, &res); err != nil {
		return err
	}
	printTriggerResult(os.Stdout, res)
	return nil
}

// printTriggerResult prints the action result as indented JSON, or "ok" when
// the action returned nothing.
func printTriggerResult(w io.Writer, res json.RawMessage) {
	if len(res) == 0 || string(res) == "null" {
		fmt.Fprintln(w, "ok")
		return
	}
	var buf bytes.Buffer
	if json.Indent(&buf, res, "", "  ") != nil {
		fmt.Fprintln(w, string(res))
		return
	}
	fmt.Fprintln(w, buf.String())
}

// ---- report ----

// reportData is everything the report command prints.
type reportData struct {
	Version  versionInfo
	Kernel   string
	GoVer    string
	Home     string
	Daemon   *common.ReportInfo // nil when the daemon is not running
	Link     *common.LinkConfig // nil when not linked
	Procs    []common.ProcessInfo
	LogLines []string
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	lines := fs.Int("lines", 30, "lines of pm2go.log to include")
	if _, _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	d := reportData{Version: currentVersionInfo(), Kernel: kernelVersion(), GoVer: runtime.Version(), Home: common.Home()}
	// Ask the daemon without starting it: a report must not change anything.
	if conn, err := connect(false); err == nil {
		var info common.ReportInfo
		if err := roundTrip(conn, common.MethodReport, nil, &info); err == nil {
			d.Daemon = &info
		}
		conn.Close()
		if d.Daemon != nil {
			_ = call(common.MethodList, nil, &d.Procs)
		}
	}
	if l, err := common.LoadLink(); err == nil && l.HubURL != "" {
		d.Link = l
	}
	d.LogLines = tailLines(common.DaemonLogFile(), *lines)
	writeReport(os.Stdout, d)
	return nil
}

func writeReport(w io.Writer, d reportData) {
	ch := d.Version.Channel
	if ch == "" {
		ch = "none (development build)"
	}
	fmt.Fprintln(w, "pm2go report")
	fmt.Fprintf(w, "version:   %s\n", d.Version.Version)
	fmt.Fprintf(w, "channel:   %s\n", ch)
	if d.Version.Commit != "" {
		fmt.Fprintf(w, "commit:    %s\n", d.Version.Commit)
	}
	fmt.Fprintf(w, "os/arch:   %s/%s\n", d.Version.OS, d.Version.Arch)
	if d.Kernel != "" {
		fmt.Fprintf(w, "kernel:    %s\n", d.Kernel)
	}
	fmt.Fprintf(w, "go:        %s\n", d.GoVer)
	fmt.Fprintf(w, "home:      %s\n", d.Home)
	if d.Daemon != nil {
		fmt.Fprintf(w, "daemon:    pid %d, up %s\n", d.Daemon.PID, humanDuration(d.Daemon.UptimeMs))
	} else {
		fmt.Fprintln(w, "daemon:    not running")
	}
	if d.Link != nil {
		m := d.Link.Machine
		if m == "" {
			m = "(hostname)"
		}
		fmt.Fprintf(w, "hub:       %s, machine %s\n", redactURL(d.Link.HubURL), m)
	} else {
		fmt.Fprintln(w, "hub:       not linked")
	}
	counts := map[string]int{}
	for _, p := range d.Procs {
		counts[p.Status]++
	}
	var parts []string
	for _, s := range []string{common.StatusOnline, common.StatusLaunching, common.StatusWaitingRestart, common.StatusErrored, common.StatusStopped, common.StatusStopping} {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[s], s))
		}
	}
	fmt.Fprintf(w, "processes: %d", len(d.Procs))
	if len(parts) > 0 {
		fmt.Fprintf(w, " (%s)", strings.Join(parts, ", "))
	}
	fmt.Fprintln(w)
	if len(d.Procs) > 0 {
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  id\tname\tstatus\trestarts\tunstable")
		for _, p := range d.Procs {
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%d\t%d\n", p.ID, p.Name, p.Status, p.Restarts, p.Unstable)
		}
		tw.Flush()
	}
	fmt.Fprintf(w, "\nlast %d line(s) of pm2go.log:\n", len(d.LogLines))
	for _, l := range d.LogLines {
		fmt.Fprintln(w, "  "+redactLine(l))
	}
}

// redactURL drops credentials and the query from a URL.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(unparsable url)"
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u.String()
}

var (
	secretAssign = regexp.MustCompile(`(?i)([\w.-]*(?:token|secret|password|passwd|key)[\w.-]*)(["']?\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	bearerToken  = regexp.MustCompile(`(?i)(bearer\s+)[^\s"']+`)
)

// redactLine hides values that follow secret looking names, so a report can
// be pasted into a bug report.
func redactLine(l string) string {
	l = secretAssign.ReplaceAllString(l, "${1}${2}"+common.MaskedValue)
	return bearerToken.ReplaceAllString(l, "${1}"+common.MaskedValue)
}

// tailLines returns the last n lines of a file (reading at most its last 64 KiB).
func tailLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil || n <= 0 {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	const window = 64 << 10
	off := int64(0)
	if st.Size() > window {
		off = st.Size() - window
	}
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return nil
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
	if off > 0 && len(lines) > 0 {
		lines = lines[1:] // the first line is probably cut
	}
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func kernelVersion() string {
	switch runtime.GOOS {
	case "windows":
		return ""
	case "linux":
		if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	if out, err := exec.Command("uname", "-sr").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}
