package daemon

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func withDeps(cfg common.AppConfig, deps ...common.Dependency) common.AppConfig {
	cfg.DependsOn = deps
	return cfg
}

func dep(name, cond string, timeoutMs int, onTimeout string) common.Dependency {
	return common.Dependency{Name: name, Condition: cond, TimeoutMs: timeoutMs, OnTimeout: onTimeout}
}

func start(t *testing.T, m *Manager, cfg common.AppConfig) {
	t.Helper()
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
}

func TestDependentWaitsForOnlineDependency(t *testing.T) {
	m := testManager(t)
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 0, "")))
	i := untilInfo(t, m, "web", "waiting note", func(i common.ProcessInfo) bool { return strings.Contains(i.Error, "waiting for db") })
	if i.Status != common.StatusLaunching || i.PID != 0 {
		t.Fatalf("while waiting: status=%s pid=%d", i.Status, i.PID)
	}
	start(t, m, shell(t, "db", "exec sleep 600"))
	i = untilInfo(t, m, "web", "web online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if i.Error != "" {
		t.Fatalf("error after start = %q", i.Error)
	}
}

func TestDependencyTimeoutFailsByDefault(t *testing.T) {
	m := testManager(t)
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 200, "")))
	i := untilInfo(t, m, "web", "errored", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if !strings.Contains(i.Error, "dependency db not online after 200ms") || i.PID != 0 {
		t.Fatalf("error = %q pid=%d", i.Error, i.PID)
	}
}

func TestDependencyTimeoutStartAnyway(t *testing.T) {
	m := testManager(t)
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 200, "start_anyway")))
	untilInfo(t, m, "web", "online anyway", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
}

func TestHealthyConditionWaitsForHealth(t *testing.T) {
	s := newStatusServer(t, 500)
	m := testManager(t)
	db := shell(t, "db", "exec sleep 600")
	hc := httpCheck(s.URL)
	db.HealthCheck = &hc
	start(t, m, db)
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", common.DepHealthy, 0, "")))
	untilInfo(t, m, "db", "db unhealthy", func(i common.ProcessInfo) bool { return i.Health == common.HealthUnhealthy })
	untilInfo(t, m, "web", "waits for health", func(i common.ProcessInfo) bool { return strings.Contains(i.Error, "health unhealthy") })
	if i := info(t, m, "web"); i.PID != 0 {
		t.Fatal("web started before db was healthy")
	}
	s.code.Store(200)
	untilInfo(t, m, "web", "web online after db healthy", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
}

func TestHealthyConditionWithoutHealthCheckFailsAtOnce(t *testing.T) {
	m := testManager(t)
	start(t, m, shell(t, "db", "exec sleep 600"))
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", common.DepHealthy, 600_000, "")))
	i := untilInfo(t, m, "web", "errored", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if !strings.Contains(i.Error, "no health_check") {
		t.Fatalf("error = %q", i.Error)
	}
}

func TestStopWhileWaitingEndsTheWait(t *testing.T) {
	m := testManager(t)
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 600_000, "")))
	untilInfo(t, m, "web", "waiting", func(i common.ProcessInfo) bool { return strings.Contains(i.Error, "waiting for db") })
	done := make(chan struct{})
	go func() { _, _ = m.Stop("web"); close(done) }()
	select {
	case <-done:
	case <-time.After(generous):
		t.Fatal("Stop blocked behind the dependency wait")
	}
	if i := info(t, m, "web"); i.Status != common.StatusStopped || i.Error != "" {
		t.Fatalf("status=%s error=%q", i.Status, i.Error)
	}
}

func TestStartRefusesACycleWithRunningApps(t *testing.T) {
	m := testManager(t)
	start(t, m, withDeps(shell(t, "a", "exec sleep 600"), dep("b", "", 200, "start_anyway")))
	_, err := m.Start(common.StartParams{Config: withDeps(shell(t, "b", "exec sleep 600"), dep("a", "", 0, ""))})
	if err == nil || !strings.Contains(err.Error(), "dependency cycle: b -> a -> b") {
		t.Fatalf("err = %v", err)
	}
	if len(m.byName("b")) != 0 {
		t.Fatal("the app that would close the cycle was added")
	}
}

func TestInvalidDependencyIsRejectedAtStart(t *testing.T) {
	m := testManager(t)
	_, err := m.Start(common.StartParams{Config: withDeps(shell(t, "web", "true"), dep("web", "", 0, ""))})
	if err == nil || !strings.Contains(err.Error(), "cannot depend on itself") {
		t.Fatalf("err = %v", err)
	}
	_, err = m.Start(common.StartParams{Config: withDeps(shell(t, "web", "true"), dep("db", "alive", 0, ""))})
	if err == nil || !strings.Contains(err.Error(), "condition") {
		t.Fatalf("err = %v", err)
	}
}

// orderRecorder records the start order of processes through the event hook.
type orderRecorder struct {
	mu    sync.Mutex
	order []string
}

func (r *orderRecorder) hook(e common.Event) {
	if e.Type == "online" {
		r.mu.Lock()
		r.order = append(r.order, e.Name)
		r.mu.Unlock()
	}
}

// await waits for n starts, then returns the names in the order in which the
// processes started. The event of a start is recorded just after the status
// changes to online, which already lets a dependent start, so the order of the
// events is not proof: the start times are.
func (r *orderRecorder) await(t *testing.T, m *Manager, n int) string {
	t.Helper()
	eventually(t, generous, "start events recorded", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.order) >= n
	})
	names := r.take()
	sort.SliceStable(names, func(i, j int) bool { return startedAt(m, names[i]).Before(startedAt(m, names[j])) })
	return strings.Join(names, ",")
}

func startedAt(m *Manager, name string) time.Time {
	m.mu.Lock()
	p := m.byName(name)[0]
	m.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startedAt
}

func (r *orderRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := r.order
	r.order = nil
	return names
}

func TestRestartAllStopsInReverseAndStartsInOrder(t *testing.T) {
	m := testManager(t)
	rec := &orderRecorder{}
	var stops struct {
		sync.Mutex
		names []string
	}
	m.SetHooks(func(e common.Event) {
		rec.hook(e)
		if e.Type == "exit" && e.Reason == "manual" {
			stops.Lock()
			stops.names = append(stops.names, e.Name)
			stops.Unlock()
		}
	}, nil)
	start(t, m, shell(t, "db", "exec sleep 600"))
	start(t, m, withDeps(shell(t, "api", "exec sleep 600"), dep("db", "", 0, "")))
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("api", "", 0, "")))
	for _, n := range []string{"db", "api", "web"} {
		untilInfo(t, m, n, n+" online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	}
	rec.await(t, m, 3)
	if _, err := m.Restart("all"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"db", "api", "web"} {
		untilInfo(t, m, n, n+" online again", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline && i.Restarts == 1 })
	}
	stops.Lock()
	got := strings.Join(stops.names, ",")
	stops.Unlock()
	if got != "web,api,db" {
		t.Fatalf("stop order = %s, want dependents first", got)
	}
	if o := rec.await(t, m, 3); o != "db,api,web" {
		t.Fatalf("start order = %s", o)
	}
}

func TestReloadAllFollowsStartOrder(t *testing.T) {
	m := testManager(t)
	rec := &orderRecorder{}
	m.SetHooks(rec.hook, nil)
	start(t, m, shell(t, "db", "exec sleep 600"))
	start(t, m, withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 0, "")))
	for _, n := range []string{"db", "web"} {
		untilInfo(t, m, n, n+" online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	}
	rec.await(t, m, 2)
	if _, err := m.Reload("all"); err != nil {
		t.Fatal(err)
	}
	if o := rec.await(t, m, 2); o != "db,web" {
		t.Fatalf("reload order = %s, want db before web", o)
	}
}

func TestResurrectOrdersByDependency(t *testing.T) {
	m := testManager(t)
	rec := &orderRecorder{}
	m.SetHooks(rec.hook, nil)
	// the dump lists the dependent first
	cfgs := []common.AppConfig{
		withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 0, "")),
		shell(t, "db", "exec sleep 600"),
	}
	b, _ := json.Marshal(cfgs)
	if err := os.MkdirAll(common.Home(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(common.DumpFile(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resurrect(); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"db", "web"} {
		untilInfo(t, m, n, n+" online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	}
	if o := rec.await(t, m, 2); o != "db,web" {
		t.Fatalf("online order = %s", o)
	}
	if infos := m.List(); infos[0].Name != "db" {
		t.Fatalf("db should have the lower id: %+v", infos[0].Name)
	}
}

func TestAdoptedDependentIsNotHeldBack(t *testing.T) {
	m := testManager(t)
	// web depends on db, db is not there at all (a daemon restart where db is gone)
	rec, _ := orphan(t, "web", "sleep 600")
	rec.Config.DependsOn = []common.Dependency{dep("db", "", 600_000, "")}
	writeState(t, 9, rec)
	if n := m.Adopt(); n != 1 {
		t.Fatalf("adopted %d", n)
	}
	i := untilInfo(t, m, "web", "adopted online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if i.PID != rec.PID || i.Restarts != rec.Restarts {
		t.Fatalf("adopted process touched: pid %d (was %d) restarts %d", i.PID, rec.PID, i.Restarts)
	}
}

func TestResurrectAfterDaemonRestartOnlyStartsMissingApps(t *testing.T) {
	m := testManager(t)
	rec, _ := orphan(t, "db", "sleep 600") // survived the daemon restart
	writeState(t, 9, rec)
	if n := m.Adopt(); n != 1 {
		t.Fatalf("adopted %d", n)
	}
	cfgs := []common.AppConfig{rec.Config, withDeps(shell(t, "web", "exec sleep 600"), dep("db", "", 0, ""))}
	b, _ := json.Marshal(cfgs)
	if err := os.WriteFile(common.DumpFile(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	infos, err := m.Resurrect()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Name != "web" {
		t.Fatalf("resurrect started %+v, want only web", infos)
	}
	untilInfo(t, m, "web", "web online", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if d := info(t, m, "db"); d.PID != rec.PID || d.Restarts != rec.Restarts {
		t.Fatalf("running db was touched: pid %d restarts %d", d.PID, d.Restarts)
	}
}
