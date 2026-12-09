package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// fakeEnv is a monitorEnv whose process list and services the test controls.
type fakeEnv struct {
	mu    sync.Mutex
	procs []procEntry
	svc   map[string]serviceInfo
	err   error
	pids  map[string]int
}

func (f *fakeEnv) env() *monitorEnv {
	return &monitorEnv{
		selfPID: 1,
		listProcs: func() ([]procEntry, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return append([]procEntry{}, f.procs...), f.err
		},
		queryService: func(name string) (serviceInfo, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if s, ok := f.svc[name]; ok {
				return s, nil
			}
			return serviceInfo{}, errors.New("service does not exist")
		},
		readPidFile: func(path string) (int, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if n, ok := f.pids[path]; ok {
				return n, nil
			}
			return 0, errors.New("no such file")
		},
	}
}

func (f *fakeEnv) set(procs ...procEntry) {
	f.mu.Lock()
	f.procs = procs
	f.mu.Unlock()
}

// monitorTestManager returns a manager with a fake environment and the events it emitted.
func monitorTestManager(t *testing.T) (*Manager, *fakeEnv, func() []common.Event) {
	t.Helper()
	t.Setenv("PMGO_HOME", t.TempDir())
	m := NewManager()
	fe := &fakeEnv{svc: map[string]serviceInfo{}, pids: map[string]int{}}
	m.mon = fe.env()
	var mu sync.Mutex
	var evs []common.Event
	m.SetHooks(func(e common.Event) { mu.Lock(); evs = append(evs, e); mu.Unlock() }, nil)
	t.Cleanup(m.StopAll)
	return m, fe, func() []common.Event { mu.Lock(); defer mu.Unlock(); return append([]common.Event{}, evs...) }
}

func monCfg(name string, match common.MonitorMatch) common.AppConfig {
	return common.AppConfig{Name: name, MonitorOnly: true, Match: &match}
}

// monCase upper-cases a name where matching ignores case (Windows, macOS).
func monCase(s string) string {
	if foldPaths {
		return strings.ToUpper(s)
	}
	return s
}

func monTick(m *Manager) {
	m.mu.Lock()
	ps := append([]*Proc{}, m.procs...)
	m.mu.Unlock()
	m.refreshMonitors(ps)
}

func monInfo(t *testing.T, m *Manager, name string) common.ProcessInfo {
	t.Helper()
	is, err := m.Describe(name)
	if err != nil {
		t.Fatal(err)
	}
	return is[0]
}

func monTypes(evs []common.Event) string {
	var s []string
	for _, e := range evs {
		s = append(s, e.Type+":"+e.Reason)
	}
	return strings.Join(s, " ")
}

func TestMonitorLifecycleAndRestartCount(t *testing.T) {
	m, fe, events := monitorTestManager(t)
	if _, err := m.Start(common.StartParams{Config: monCfg("web", common.MonitorMatch{Exe: "web.exe"})}); err != nil {
		t.Fatal(err)
	}
	monTick(m) // nothing runs yet
	i := monInfo(t, m, "web")
	if i.Status != common.StatusErrored || i.Monitor != "process" || i.PID != 0 || i.MonitorDetail == "" {
		t.Fatalf("offline entry = %+v", i)
	}
	started := time.Now().Add(-time.Hour)
	fe.set(procEntry{pid: 100, name: monCase("web.exe"), started: started})
	monTick(m)
	if i = monInfo(t, m, "web"); i.Status != common.StatusOnline || i.PID != 100 || i.Restarts != 0 || i.UptimeMs < 3500_000 {
		t.Fatalf("online entry = %+v", i)
	}
	monTick(m) // same pid again: no event, no restart
	fe.set(procEntry{pid: 200, name: "web.exe"})
	monTick(m) // replaced between two ticks
	if i = monInfo(t, m, "web"); i.Status != common.StatusOnline || i.PID != 200 || i.Restarts != 1 {
		t.Fatalf("after pid change = %+v", i)
	}
	fe.set()
	monTick(m)
	if i = monInfo(t, m, "web"); i.Status != common.StatusErrored || i.PID != 0 || i.Restarts != 1 {
		t.Fatalf("after exit = %+v", i)
	}
	monTick(m) // still gone: nothing new
	fe.set(procEntry{pid: 300, name: "web.exe"})
	monTick(m)
	if i = monInfo(t, m, "web"); i.Status != common.StatusOnline || i.Restarts != 2 {
		t.Fatalf("after return = %+v", i)
	}
	got := monTypes(events())
	want := "errored:not_found online:found exit:crash online:restart exit:crash errored:gone online:restart"
	if got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
	for _, e := range events() {
		if e.Type == "exit" && (e.Manual || e.Reason != "crash") { // the hub counts non-manual crash exits for restart_loop
			t.Fatalf("exit event %+v must be a crash", e)
		}
	}
}

func TestMonitorNeverStartsAnything(t *testing.T) {
	m, _, _ := monitorTestManager(t)
	cfg := monCfg("ghost", common.MonitorMatch{Exe: "ghost.exe"})
	cfg.Script = "definitely-not-a-program"
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	for _, p := range m.procs {
		if p.Running() {
			t.Fatal("a monitor-only entry has a supervise loop")
		}
	}
}

func TestMatchFields(t *testing.T) {
	procs := []procEntry{
		{pid: 10, name: "app.exe", path: `C:\Apps\One\app.exe`, cmdline: `app.exe --port 1`},
		{pid: 20, name: "app.exe", path: `C:\Apps\Two\app.exe`, cmdline: `app.exe --port 2`},
		{pid: 30, name: "other.exe", path: `C:\Apps\other.exe`, cmdline: `other.exe`},
		{pid: 1, name: "pm2go", cmdline: "pm2go daemon app.exe"},
	}
	env := (&fakeEnv{pids: map[string]int{"a.pid": 20, "dead.pid": 99}}).env()
	cases := []struct {
		name string
		m    common.MonitorMatch
		last int
		want int // 0 = not found
	}{
		{"exe lowest pid", common.MonitorMatch{Exe: "app.exe"}, 0, 10},
		{"exe keeps last pid", common.MonitorMatch{Exe: "app.exe"}, 20, 20},
		{"cmdline regexp", common.MonitorMatch{Cmdline: `--port 2$`}, 0, 20},
		{"exe and cmdline", common.MonitorMatch{Exe: "app.exe", Cmdline: "--port 2"}, 0, 20},
		{"exe and cmdline conflict", common.MonitorMatch{Exe: "other.exe", Cmdline: "--port"}, 0, 0},
		{"no match", common.MonitorMatch{Exe: "none.exe"}, 0, 0},
		{"pid file", common.MonitorMatch{PidFile: "a.pid"}, 0, 20},
		{"pid file and exe agree", common.MonitorMatch{PidFile: "a.pid", Exe: "app.exe"}, 0, 20},
		{"pid file and exe disagree", common.MonitorMatch{PidFile: "a.pid", Exe: "other.exe"}, 0, 0},
		{"pid file with dead pid", common.MonitorMatch{PidFile: "dead.pid"}, 0, 0},
		{"missing pid file", common.MonitorMatch{PidFile: "missing.pid"}, 0, 0},
		{"own process never matches", common.MonitorMatch{Cmdline: "daemon"}, 0, 0},
	}
	for _, c := range cases {
		f, err := newMatchFilter(&c.m)
		if err != nil {
			t.Fatal(err)
		}
		res := env.findProcess(f, procs, c.last)
		if res.pid != c.want || res.found != (c.want != 0) {
			t.Errorf("%s: pid %d found %v (%s), want %d", c.name, res.pid, res.found, res.detail, c.want)
		}
	}
	f, _ := newMatchFilter(&common.MonitorMatch{Path: `c:\apps\two\APP.EXE`})
	res := env.findProcess(f, procs, 0)
	if foldPaths && res.pid != 20 {
		t.Errorf("path match is case-insensitive here, got pid %d", res.pid)
	}
	if !foldPaths && res.found {
		t.Errorf("path match is case-sensitive here")
	}
}

func TestMonitorPidFileOnDisk(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "app.pid")
	if err := os.WriteFile(f, []byte("4242\nsecond line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := readPidFile(f); err != nil || n != 4242 {
		t.Fatalf("readPidFile = %d, %v", n, err)
	}
	_ = os.WriteFile(f, []byte("abc"), 0o644)
	if _, err := readPidFile(f); err == nil {
		t.Fatal("a pid file without a number must be an error")
	}
}

func TestMonitorServiceStates(t *testing.T) {
	if !servicesSupported {
		m, _, _ := monitorTestManager(t)
		_, err := m.Start(common.StartParams{Config: common.AppConfig{Name: "svc", MonitorService: "Spooler"}})
		if err == nil || !strings.Contains(err.Error(), "Windows") {
			t.Fatalf("monitor_service off Windows must be refused, got %v", err)
		}
		return
	}
	m, fe, events := monitorTestManager(t)
	if _, err := m.Start(common.StartParams{Config: common.AppConfig{Name: "svc", MonitorService: "Spooler"}}); err != nil {
		t.Fatal(err)
	}
	fe.svc["Spooler"] = serviceInfo{state: "running", startType: "automatic", pid: 555}
	monTick(m)
	if i := monInfo(t, m, "svc"); i.Status != common.StatusOnline || i.PID != 555 || i.Monitor != "service" {
		t.Fatalf("running service = %+v", i)
	}
	fe.svc["Spooler"] = serviceInfo{state: "stopped", startType: "automatic"}
	monTick(m)
	i := monInfo(t, m, "svc")
	if i.Status != common.StatusErrored || !strings.Contains(i.MonitorDetail, "stopped") {
		t.Fatalf("stopped service = %+v", i)
	}
	delete(fe.svc, "Spooler")
	monTick(m)
	if i = monInfo(t, m, "svc"); i.Status != common.StatusErrored || !strings.Contains(i.MonitorDetail, "does not exist") {
		t.Fatalf("missing service = %+v", i)
	}
	fe.svc["Spooler"] = serviceInfo{state: "running", startType: "automatic", pid: 777}
	monTick(m)
	if i = monInfo(t, m, "svc"); i.Status != common.StatusOnline || i.Restarts != 1 {
		t.Fatalf("restarted service = %+v", i)
	}
	if got := monTypes(events()); !strings.Contains(got, "errored:gone") {
		t.Fatalf("events %s", got)
	}
}

func TestMonitorListFailureKeepsOnline(t *testing.T) {
	m, fe, _ := monitorTestManager(t)
	_, _ = m.Start(common.StartParams{Config: monCfg("web", common.MonitorMatch{Exe: "web.exe"})})
	fe.set(procEntry{pid: 5, name: "web.exe"})
	monTick(m)
	fe.mu.Lock()
	fe.err, fe.procs = errors.New("snapshot failed"), nil
	fe.mu.Unlock()
	monTick(m)
	if i := monInfo(t, m, "web"); i.Status != common.StatusOnline {
		t.Fatalf("a failed listing must not mark the process gone: %+v", i)
	}
}

func TestMonitorControlRefused(t *testing.T) {
	m, fe, _ := monitorTestManager(t)
	fe.set(procEntry{pid: 9, name: "web.exe"})
	_, _ = m.Start(common.StartParams{Config: monCfg("web", common.MonitorMatch{Exe: "web.exe"})})
	monTick(m)
	for name, f := range map[string]func() error{
		"stop":    func() error { _, err := m.Stop("web"); return err },
		"restart": func() error { _, err := m.Restart("web"); return err },
		"reload":  func() error { _, err := m.Reload("web"); return err },
		"scale":   func() error { _, err := m.Scale("web", 2); return err },
	} {
		err := f()
		if err == nil || !strings.Contains(err.Error(), "monitor-only") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: error %v", name, err)
		}
	}
	if i := monInfo(t, m, "web"); i.Status != common.StatusOnline {
		t.Fatalf("a refused action changed the entry: %+v", i)
	}
	if _, err := m.Stop("all"); err != nil { // "all" skips monitor-only entries
		t.Fatalf("stop all: %v", err)
	}
	if _, err := m.Delete("web"); err != nil { // removing the entry only stops watching
		t.Fatal(err)
	}
	if len(m.List()) != 0 {
		t.Fatal("entry not removed")
	}
}

func TestMonitorValidation(t *testing.T) {
	m, _, _ := monitorTestManager(t)
	for name, c := range map[string]common.AppConfig{
		"no match":   {Name: "a", MonitorOnly: true},
		"bad regexp": monCfg("b", common.MonitorMatch{Cmdline: "("}),
		"two kinds":  {Name: "c", MonitorOnly: true, MonitorService: "x", Match: &common.MonitorMatch{Exe: "x"}},
		"instances":  {Name: "d", MonitorOnly: true, Match: &common.MonitorMatch{Exe: "x"}, Instances: 2},
		"no name":    {MonitorOnly: true, Match: &common.MonitorMatch{Exe: "x"}},
	} {
		if _, err := m.Start(common.StartParams{Config: c}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestMonitorAdoptRestoresEntry(t *testing.T) {
	m, fe, _ := monitorTestManager(t)
	_, _ = m.Start(common.StartParams{Config: monCfg("web", common.MonitorMatch{Exe: "web.exe"})})
	fe.set(procEntry{pid: 9, name: "web.exe"})
	monTick(m)
	m.stateOn.Store(true)
	m.persistNow()
	m2 := NewManager()
	fe2 := &fakeEnv{svc: map[string]serviceInfo{}, pids: map[string]int{}}
	m2.mon = fe2.env()
	if n := m2.Adopt(); n != 0 {
		t.Fatalf("adopted %d, a monitor-only entry is never adopted", n)
	}
	fe2.set(procEntry{pid: 9, name: "web.exe"})
	monTick(m2)
	if i := monInfo(t, m2, "web"); i.Status != common.StatusOnline || i.PID != 9 || i.Restarts != 0 {
		t.Fatalf("restored entry = %+v", i)
	}
}
