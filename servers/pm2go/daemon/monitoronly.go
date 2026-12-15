package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Monitor-only entries (issue #225, docs/knowledge-base/pm2go-windows.md).
// pm2go watches a process or Windows service that something else started: it
// never starts, stops, restarts or kills it. The Manager's sample tick calls
// refreshMonitors, which finds the process again each time, keeps status,
// pid, restarts and uptime up to date and emits the same events a supervised
// app does (so proc_status and restart_loop alerts apply unchanged).

// procEntry is one running process as seen by the process lister.
type procEntry struct {
	pid     int
	name    string    // executable file name ("app.exe")
	path    string    // full path of the executable, empty when it cannot be read
	cmdline string    // full command line, empty when it cannot be read
	started time.Time // zero when unknown
}

// serviceInfo is the state of a Windows service.
type serviceInfo struct {
	state     string // running, stopped, start pending, stop pending, paused, ...
	startType string // automatic, manual, disabled, ...
	pid       int    // process of a running service, 0 otherwise
}

// monitorEnv holds the OS access of the monitor, replaced in tests.
type monitorEnv struct {
	listProcs    func() ([]procEntry, error)
	queryService func(name string) (serviceInfo, error)
	readPidFile  func(path string) (int, error)
	selfPID      int
}

func newMonitorEnv() *monitorEnv {
	return &monitorEnv{listProcs: listProcesses, queryService: queryService, readPidFile: readPidFile, selfPID: os.Getpid()}
}

// foldPaths says whether file names compare without case (Windows and macOS file systems).
var foldPaths = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

func sameName(a, b string) bool {
	if foldPaths {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return sameName(filepath.Clean(a), filepath.Clean(b))
}

// readPidFile reads the first line of a pid file.
func readPidFile(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s does not hold a pid", path)
	}
	return n, nil
}

// matchFilter is a compiled common.MonitorMatch.
type matchFilter struct {
	m  common.MonitorMatch
	re *regexp.Regexp
}

func newMatchFilter(m *common.MonitorMatch) (matchFilter, error) {
	f := matchFilter{}
	if m != nil {
		f.m = *m
	}
	if f.m.Cmdline != "" {
		re, err := regexp.Compile(f.m.Cmdline)
		if err != nil {
			return f, fmt.Errorf("match.cmdline: %w", err)
		}
		f.re = re
	}
	return f, nil
}

// matches reports whether the process satisfies every set field except the pid file.
func (f matchFilter) matches(e procEntry) bool {
	if f.m.Exe != "" && !sameName(e.name, f.m.Exe) {
		return false
	}
	if f.m.Path != "" && !samePath(e.path, f.m.Path) {
		return false
	}
	if f.re != nil && !f.re.MatchString(e.cmdline) {
		return false
	}
	return true
}

// monitorResult is what one tick learned about one entry.
type monitorResult struct {
	found   bool
	pid     int
	started time.Time
	detail  string // why it is offline, or a note for an online service
}

// findProcess returns the process an entry watches. A pid file narrows the
// search to one pid; several candidates give the oldest pid that was seen
// last time, else the lowest.
func (e *monitorEnv) findProcess(f matchFilter, procs []procEntry, last int) monitorResult {
	var cands []procEntry
	if f.m.PidFile != "" {
		pid, err := e.readPidFile(f.m.PidFile)
		if err != nil {
			return monitorResult{detail: "pid file: " + err.Error()}
		}
		for _, p := range procs {
			if p.pid == pid {
				cands = append(cands, p)
			}
		}
		if len(cands) == 0 {
			return monitorResult{detail: fmt.Sprintf("pid %d from the pid file is not running", pid)}
		}
	} else {
		cands = procs
	}
	var hits []procEntry
	for _, p := range cands {
		if p.pid != e.selfPID && f.matches(p) {
			hits = append(hits, p)
		}
	}
	if len(hits) == 0 {
		return monitorResult{detail: "no process matches"}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].pid < hits[j].pid })
	pick := hits[0]
	for _, h := range hits {
		if h.pid == last {
			pick = h
		}
	}
	return monitorResult{found: true, pid: pick.pid, started: pick.started}
}

// monitorState is the per-Proc state of a monitor-only entry (guarded by Proc.mu).
type monitorState struct {
	last   int       // pid seen on the previous tick, 0 = none yet
	seen   bool      // a process was found at least once
	detail string    // why the entry is offline
	since  time.Time // first time the current pid was seen
}

// refreshMonitors updates every monitor-only entry in ps. It lists the
// processes once per tick and only when an entry needs it.
func (m *Manager) refreshMonitors(ps []*Proc) {
	var mons []*Proc
	needProcs := false
	for _, p := range ps {
		p.mu.Lock()
		c := p.cfg
		p.mu.Unlock()
		if c.IsMonitor() {
			mons = append(mons, p)
			if c.MonitorService == "" {
				needProcs = true
			}
		}
	}
	if len(mons) == 0 {
		return
	}
	env := m.mon
	var procs []procEntry
	var listErr error
	if needProcs {
		procs, listErr = env.listProcs()
	}
	for _, p := range mons {
		p.mu.Lock()
		c, last := p.cfg, p.mon.last
		p.mu.Unlock()
		var res monitorResult
		switch {
		case c.MonitorService != "":
			res = serviceResult(env, c.MonitorService)
		case listErr != nil:
			res = monitorResult{detail: "cannot list processes: " + listErr.Error()}
			if p.currentlyOnline() { // a failed listing is not proof the process is gone
				continue
			}
		default:
			f, err := newMatchFilter(c.Match)
			if err != nil {
				res = monitorResult{detail: err.Error()}
			} else {
				res = env.findProcess(f, procs, last)
			}
		}
		p.applyMonitor(res)
	}
}

func serviceResult(env *monitorEnv, name string) monitorResult {
	si, err := env.queryService(name)
	if err != nil {
		return monitorResult{detail: fmt.Sprintf("service %s: %v", name, err)}
	}
	if si.state == "running" && si.pid > 0 {
		return monitorResult{found: true, pid: si.pid, detail: "start type " + si.startType}
	}
	return monitorResult{detail: fmt.Sprintf("service %s is %s (start type %s)", name, si.state, si.startType)}
}

func (p *Proc) currentlyOnline() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status == common.StatusOnline
}

// applyMonitor records a tick result and emits the state change events.
func (p *Proc) applyMonitor(res monitorResult) {
	var events [][2]string // type, reason
	p.mu.Lock()
	switch {
	case res.found:
		if p.status == common.StatusOnline && p.pid == res.pid {
			p.mon.detail = res.detail
			p.mu.Unlock()
			return
		}
		reason := "found"
		if p.status == common.StatusOnline && p.pid != res.pid {
			// Replaced between two ticks: the old process ended and a new one runs.
			events = append(events, [2]string{"exit", "crash"})
			p.restarts++
			reason = "restart"
		} else if p.mon.seen && p.mon.last != 0 && p.mon.last != res.pid {
			p.restarts++ // came back with another pid after a gap
			reason = "restart"
		} else if p.mon.seen {
			reason = "restart" // the same pid cannot reappear, but a service may be started again
		}
		p.mon.seen, p.mon.last, p.mon.detail = true, res.pid, res.detail
		p.pid = res.pid
		p.startedAt = res.started
		if p.startedAt.IsZero() {
			p.startedAt = time.Now()
		}
		p.status, p.lastErr = common.StatusOnline, ""
		events = append(events, [2]string{"online", reason})
	default:
		p.mon.detail = res.detail
		p.lastErr = res.detail
		switch p.status {
		case common.StatusOnline:
			p.pid, p.use = 0, usage{}
			p.status = common.StatusErrored
			events = append(events, [2]string{"exit", "crash"}, [2]string{"errored", "gone"})
		case common.StatusErrored:
			// still offline, nothing new to report
		default: // launching or stopped: first tick, never seen
			p.pid, p.use = 0, usage{}
			p.status = common.StatusErrored
			events = append(events, [2]string{"errored", "not_found"})
		}
	}
	p.mu.Unlock()
	for _, e := range events {
		p.emit(e[0], e[1])
	}
}

// validateMonitor checks a monitor-only config in the daemon.
func validateMonitor(cfg *common.AppConfig) error {
	if cfg.Name == "" {
		return fmt.Errorf("name is required")
	}
	if cfg.MonitorOnly && cfg.MonitorService != "" {
		return fmt.Errorf("monitor_only and monitor_service are alternatives, set one")
	}
	if cfg.MonitorService != "" {
		if !servicesSupported {
			return fmt.Errorf("monitor_service needs Windows (this is %s)", runtime.GOOS)
		}
		return nil
	}
	if cfg.Match.Empty() {
		return fmt.Errorf("monitor_only needs match with at least one of exe, path, cmdline, pid_file")
	}
	if cfg.InstancesOrDefault() > 1 {
		return fmt.Errorf("a monitor-only entry has one instance")
	}
	_, err := newMatchFilter(cfg.Match)
	return err
}

// controllable resolves a control target and drops monitor-only entries. A
// target that names only monitor-only entries is an error; "all" and
// namespaces skip them and act on the rest.
func (m *Manager) controllable(target, action string) ([]*Proc, error) {
	ps, err := m.resolve(target)
	if err != nil {
		return nil, err
	}
	var out []*Proc
	var first string
	for _, p := range ps {
		c, _ := p.config()
		if c.IsMonitor() {
			if first == "" {
				first = c.Name
			}
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 && first != "" && target != "all" {
		return nil, common.MonitorOnlyError(first, action)
	}
	return out, nil
}
