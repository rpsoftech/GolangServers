package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// ---- fake agents and clock ----

type updFleet struct {
	mu      sync.Mutex
	clk     *updClock
	hosts   map[string]*ServerState
	cmds    []string // "host action vN channel"
	cmdData []common.Command
	// onCommand may fail a command.
	onCommand func(host string, c common.Command) error
}

type updClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *updClock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *updClock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newUpdFleet(names ...string) *updFleet {
	f := &updFleet{clk: &updClock{t: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}, hosts: map[string]*ServerState{}}
	for _, n := range names {
		f.add(n, 1)
	}
	return f
}

func (f *updFleet) add(name string, version int) *ServerState {
	now := f.clk.Now().UnixMilli()
	s := &ServerState{Name: name, Online: true, ConnectedAt: now - 3600_000, LastSeen: now,
		Hello: common.Hello{Machine: name, OS: "linux", Arch: "amd64", Version: fmt.Sprint(version)},
		Update: &common.UpdateStatus{Version: fmt.Sprint(version), VersionNum: version, Channel: "STAGING", Published: true,
			Mode: common.UpdateModeNotify, State: common.UpdateIdle, OS: "linux", Arch: "amd64"}, UpdateAt: now - 3600_000}
	f.hosts[name] = s
	return s
}

func (f *updFleet) States() []ServerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []ServerState{}
	for _, s := range f.hosts {
		c := *s
		u := *s.Update
		c.Update = &u
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (f *updFleet) Command(server string, c common.Command) error {
	f.mu.Lock()
	f.cmds = append(f.cmds, fmt.Sprintf("%s %s v%d %s", server, c.Action, c.Version, c.Channel))
	f.cmdData = append(f.cmdData, c)
	h := f.onCommand
	f.mu.Unlock()
	if h != nil {
		return h(server, c)
	}
	return nil
}

func (f *updFleet) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.cmds...)
}

// finish simulates a host that installed the version, restarted, reconnected
// and passed its health gate.
func (f *updFleet) finish(name string, version int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.hosts[name]
	now := f.clk.Now().UnixMilli()
	s.Update.Version, s.Update.VersionNum, s.Update.State, s.Update.Pending = fmt.Sprint(version), version, common.UpdateIdle, false
	s.Hello.Version, s.UpdateAt, s.ConnectedAt, s.Online = fmt.Sprint(version), now, now, true
}

func (f *updFleet) fail(name, state, msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.hosts[name]
	s.Update.State, s.Update.Error, s.UpdateAt = state, msg, f.clk.Now().UnixMilli()
}

func (f *updFleet) mutate(name string, fn func(*ServerState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.hosts[name])
}

func newRolloutEnv(t *testing.T, names ...string) (*Rollouts, *updFleet, *Store) {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	f := newUpdFleet(names...)
	ro := newRollouts(store, f)
	ro.now = f.clk.Now
	return ro, f, store
}

func hostStates(t *testing.T, ro *Rollouts, id int64) map[string]string {
	t.Helper()
	r, err := ro.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, h := range r.Hosts {
		out[h.Host] = h.State
	}
	return out
}

// ---- rollout state machine ----

func TestRolloutCanaryThenBatches(t *testing.T) {
	ro, f, store := newRolloutEnv(t, "h1", "h2", "h3", "h4", "h5")
	r, err := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", BatchPct: 40, SoakS: 60}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if r.Canary != "h1" || r.Phase != phaseCanary {
		t.Fatalf("rollout = %+v", r)
	}
	batches := map[string]int{}
	for _, h := range r.Hosts {
		batches[h.Host] = h.Batch
	}
	if batches["h1"] != 0 || batches["h2"] != 1 || batches["h3"] != 1 || batches["h4"] != 2 || batches["h5"] != 2 {
		t.Fatalf("batches = %v", batches)
	}

	ro.Step()
	if got := f.sent(); len(got) != 1 || got[0] != "h1 update_apply v2 STAGING" {
		t.Fatalf("commands after start: %v", got)
	}
	ro.Step() // canary still installing: nothing new is sent
	if len(f.sent()) != 1 {
		t.Fatal("sent more before the canary finished")
	}
	f.clk.Advance(30 * time.Second)
	f.finish("h1", 2)
	ro.Step() // canary done, soak starts
	if r, _ := ro.Get(r.ID); r.Phase != phaseSoak {
		t.Fatalf("phase = %s", r.Phase)
	}
	f.clk.Advance(59 * time.Second)
	ro.Step()
	if len(f.sent()) != 1 {
		t.Fatal("the batch started during the soak period")
	}
	f.clk.Advance(2 * time.Second)
	ro.Step()
	if got := f.sent(); len(got) != 3 || got[1] != "h2 update_apply v2 STAGING" || got[2] != "h3 update_apply v2 STAGING" {
		t.Fatalf("commands after soak: %v", got)
	}
	f.finish("h2", 2)
	ro.Step()
	if len(f.sent()) != 3 {
		t.Fatal("next batch started before the first batch finished")
	}
	f.finish("h3", 2)
	ro.Step()
	if got := f.sent(); len(got) != 5 {
		t.Fatalf("commands after batch 1: %v", got)
	}
	f.finish("h4", 2)
	f.finish("h5", 2)
	ro.Step()
	final, _ := ro.Get(r.ID)
	if final.State != rolloutDone || final.FinishedAt == 0 {
		t.Fatalf("final = %+v", final)
	}
	if ro.Active() != nil {
		t.Fatal("still active")
	}
	// the command carries nothing but a version and a channel
	for _, c := range f.cmdData {
		if c.Action != common.ActionUpdateApply || c.Version != 2 || c.Channel != "STAGING" || c.Force || c.Target != "" || c.Config != nil || c.Policy != nil {
			t.Fatalf("unexpected command %+v", c)
		}
	}
	rows, _ := store.ListAudit(AuditFilter{Action: "update.rollout.*"})
	if len(rows) != 2 {
		t.Fatalf("audit rows: %+v", rows)
	}
}

func TestRolloutAbortsOnCanaryFailureAndTouchesNoOtherHost(t *testing.T) {
	for _, state := range []string{common.UpdateFailed, common.UpdateRolledBack} {
		t.Run(state, func(t *testing.T) {
			ro, f, store := newRolloutEnv(t, "h1", "h2", "h3")
			r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", SoakS: 1}, "admin")
			ro.Step()
			f.clk.Advance(time.Second)
			f.fail("h1", state, "self-test of the new binary failed")
			ro.Step()
			final, _ := ro.Get(r.ID)
			if final.State != rolloutAborted || !strings.Contains(final.Error, "h1") {
				t.Fatalf("final = %+v", final)
			}
			hs := hostStates(t, ro, r.ID)
			if hs["h1"] != hostFailed || hs["h2"] != hostWaiting || hs["h3"] != hostWaiting {
				t.Fatalf("hosts = %v", hs)
			}
			f.clk.Advance(time.Hour)
			ro.Step()
			if len(f.sent()) != 1 {
				t.Fatalf("commands after the abort: %v", f.sent())
			}
			rows, _ := store.ListAudit(AuditFilter{Action: "update.rollout.abort"})
			if len(rows) != 1 || rows[0].Success {
				t.Fatalf("audit = %+v", rows)
			}
		})
	}
}

func TestRolloutAbortsOnBatchFailure(t *testing.T) {
	ro, f, _ := newRolloutEnv(t, "h1", "h2", "h3", "h4")
	r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", BatchPct: 50, SoakS: 1}, "admin") // canary + batches of 2
	ro.Step()
	f.finish("h1", 2)
	ro.Step()
	f.clk.Advance(2 * time.Second)
	ro.Step() // batch 1: h2, h3 sent
	if len(f.sent()) != 3 {
		t.Fatalf("sent %v", f.sent())
	}
	f.finish("h2", 2)
	f.fail("h3", common.UpdateRolledBack, "did not become healthy")
	ro.Step()
	final, _ := ro.Get(r.ID)
	if final.State != rolloutAborted {
		t.Fatalf("final = %+v", final)
	}
	hs := hostStates(t, ro, r.ID)
	if hs["h2"] != hostUpdated || hs["h3"] != hostFailed || hs["h4"] != hostWaiting {
		t.Fatalf("hosts = %v", hs)
	}
}

func TestRolloutFailsWhenACommandFailsOrAHostNeverComesBack(t *testing.T) {
	t.Run("command error", func(t *testing.T) {
		ro, f, _ := newRolloutEnv(t, "h1", "h2")
		f.onCommand = func(string, common.Command) error {
			return fmt.Errorf("updates are turned off on this host (https://x.example/?token=s3cret)")
		}
		r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING"}, "admin")
		ro.Step()
		final, _ := ro.Get(r.ID)
		if final.State != rolloutAborted || strings.Contains(final.Error, "s3cret") {
			t.Fatalf("final = %+v", final)
		}
	})
	t.Run("host does not come back", func(t *testing.T) {
		ro, f, _ := newRolloutEnv(t, "h1", "h2")
		r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING"}, "admin")
		ro.Step()
		f.mutate("h1", func(s *ServerState) { s.Online = false })
		f.clk.Advance(9 * time.Minute)
		ro.Step()
		if a := ro.Active(); a == nil {
			t.Fatal("gave up too early")
		}
		f.clk.Advance(2 * time.Minute)
		ro.Step()
		final, _ := ro.Get(r.ID)
		if final.State != rolloutAborted || !strings.Contains(final.Error, "did not come back") {
			t.Fatalf("final = %+v", final)
		}
	})
	t.Run("host comes back with the old version", func(t *testing.T) {
		ro, f, _ := newRolloutEnv(t, "h1", "h2")
		r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING"}, "admin")
		ro.Step()
		f.clk.Advance(11 * time.Minute)
		f.mutate("h1", func(s *ServerState) { s.UpdateAt = f.clk.Now().UnixMilli() })
		ro.Step()
		if final, _ := ro.Get(r.ID); final.State != rolloutAborted {
			t.Fatalf("final = %+v", final)
		}
	})
	t.Run("pending is not done", func(t *testing.T) {
		ro, f, _ := newRolloutEnv(t, "h1", "h2")
		ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", SoakS: 1}, "admin")
		ro.Step()
		f.finish("h1", 2)
		f.mutate("h1", func(s *ServerState) { s.Update.Pending = true }) // not committed yet
		ro.Step()
		if a := ro.Active(); a == nil || a.Phase != phaseCanary {
			t.Fatalf("active = %+v", a)
		}
	})
}

func TestRolloutSoakNeedsAStableCanary(t *testing.T) {
	cases := map[string]func(f *updFleet){
		"offline": func(f *updFleet) { f.mutate("h1", func(s *ServerState) { s.Online = false }) },
		"reconnect": func(f *updFleet) {
			f.mutate("h1", func(s *ServerState) { s.ConnectedAt = f.clk.Now().UnixMilli() + 1 })
		},
		"failed": func(f *updFleet) { f.fail("h1", common.UpdateFailed, "x") },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			ro, f, _ := newRolloutEnv(t, "h1", "h2")
			r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", SoakS: 300}, "admin")
			ro.Step()
			f.finish("h1", 2)
			ro.Step()
			f.clk.Advance(2 * time.Minute)
			breakIt(f)
			ro.Step()
			if final, _ := ro.Get(r.ID); final.State != rolloutAborted {
				t.Fatalf("final = %+v", final)
			}
			if len(f.sent()) != 1 {
				t.Fatalf("a batch started: %v", f.sent())
			}
		})
	}
}

func TestRolloutSurvivesAHubRestart(t *testing.T) {
	ro, f, store := newRolloutEnv(t, "h1", "h2", "h3")
	r, _ := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", BatchPct: 100, SoakS: 60}, "admin")
	ro.Step()
	// the hub restarts while the canary is installing
	ro = newRollouts(store, f)
	ro.now = f.clk.Now
	f.finish("h1", 2)
	ro.Step()
	if a := ro.Active(); a == nil || a.Phase != phaseSoak {
		t.Fatalf("after restart: %+v", a)
	}
	// restarts again during the soak
	f.clk.Advance(61 * time.Second)
	ro = newRollouts(store, f)
	ro.now = f.clk.Now
	ro.Step()
	if got := f.sent(); len(got) != 3 {
		t.Fatalf("commands %v", got)
	}
	// and while the last batch installs; a command that was lost is not sent twice
	ro = newRollouts(store, f)
	ro.now = f.clk.Now
	ro.Step()
	if len(f.sent()) != 3 {
		t.Fatalf("sent again after restart: %v", f.sent())
	}
	f.finish("h2", 2)
	f.finish("h3", 2)
	ro.Step()
	if final, _ := ro.Get(r.ID); final.State != rolloutDone {
		t.Fatalf("final = %+v", final)
	}
}

func TestRolloutStartRules(t *testing.T) {
	ro, f, _ := newRolloutEnv(t, "a", "b", "c", "d", "e", "f", "g")
	f.mutate("b", func(s *ServerState) { s.Online = false })
	f.mutate("c", func(s *ServerState) { s.Update.Mode = common.UpdateModeOff })
	f.mutate("d", func(s *ServerState) { s.Update.Published = false })
	f.mutate("e", func(s *ServerState) { s.Update.Pending = true })
	f.mutate("f", func(s *ServerState) { s.Update.Channel = "PRODUCTION" })
	f.mutate("g", func(s *ServerState) { s.Update.VersionNum = 2 })
	for _, bad := range []RolloutRequest{
		{Version: 0, Channel: "STAGING"}, {Version: 2, Channel: "prod"}, {Version: 2, Channel: "https://x"},
		{Version: 2, Channel: "STAGING", BatchPct: 101}, {Version: 2, Channel: "STAGING", SoakS: -1}, {Version: 2, Channel: "STAGING", Canary: "b"},
		{Version: 2, Channel: "STAGING", Canary: "nope"},
	} {
		if _, err := ro.Start(bad, "admin"); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	r, err := ro.Start(RolloutRequest{Version: 2, Channel: "STAGING", Canary: "a"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	hs := hostStates(t, ro, r.ID)
	for h, want := range map[string]string{"a": hostWaiting, "b": hostSkipped, "c": hostSkipped, "d": hostSkipped, "e": hostSkipped, "f": hostSkipped, "g": hostSkipped} {
		if hs[h] != want {
			t.Fatalf("host %s = %s, want %s (%v)", h, hs[h], want, hs)
		}
	}
	if _, err := ro.Start(RolloutRequest{Version: 3, Channel: "STAGING"}, "admin"); err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("second rollout: %v", err)
	}
	if err := ro.Abort(r.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := ro.Abort(r.ID, "admin"); err == nil {
		t.Fatal("aborted twice")
	}
	if _, err := ro.Start(RolloutRequest{Version: 3, Channel: "STAGING"}, "admin"); err == nil || strings.Contains(err.Error(), "running") {
		// nothing eligible for v3? a is at v1, so it is eligible: this must work
		if err != nil {
			t.Fatalf("after the abort: %v", err)
		}
	}
}

func TestOneRunningRolloutIsEnforcedByTheDatabase(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ins := `INSERT INTO rollouts(version,channel,state,phase,canary,batch_pct,soak_s,phase_since,created_by,created_at) VALUES(2,'STAGING','running','canary','a',25,300,1,'x',1)`
	if _, err := store.db.Exec(ins); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(ins); err == nil {
		t.Fatal("two running rollouts")
	}
	var v int
	if err := store.db.QueryRow(`SELECT version FROM schema_migrations WHERE version=9`).Scan(&v); err != nil {
		t.Fatalf("migration 9 not recorded: %v", err)
	}
}

// ---- alerts ----

func TestAgentOutdatedAndUpdateFailedAlerts(t *testing.T) {
	e := setup(t)
	e.reg.upd.now = func() time.Time { return e.clock }
	e.setSnapshot("s1", 5)
	e.reg.mu.Lock()
	e.reg.servers["s1"].Hello = common.Hello{Machine: "s1", OS: "linux", Arch: "amd64", Version: "3"}
	e.reg.servers["s1"].Update = &common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true, State: common.UpdateIdle}
	e.reg.mu.Unlock()
	e.reg.upd.record("STAGING", "linux", "amd64", 5, nil)

	if _, err := e.eng.AddRule(Rule{Name: "old agent", Enabled: true, Level: "warning", Type: TypeAgentOutdated, Threshold: 3, NotifyResolved: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.eng.AddRule(Rule{Name: "update failed", Enabled: true, Level: "critical", Type: TypeUpdateFailed, NotifyResolved: true}); err != nil {
		t.Fatal(err)
	}
	e.eng.Evaluate()
	if len(e.eng.Active()) != 0 {
		t.Fatalf("fired too early: %+v", e.eng.Active())
	}
	e.advance(2 * 24 * time.Hour)
	if len(e.eng.Active()) != 0 {
		t.Fatalf("fired before the threshold: %+v", e.eng.Active())
	}
	e.reg.upd.record("STAGING", "linux", "amd64", 5, nil) // same version: first-seen time is kept
	e.advance(25 * time.Hour)
	e.setSnapshot("s1", 5) // keep the host online and fresh
	e.reg.mu.Lock()
	e.reg.servers["s1"].Hello = common.Hello{Machine: "s1", OS: "linux", Arch: "amd64", Version: "3"}
	e.reg.servers["s1"].Update = &common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true, State: common.UpdateIdle}
	e.reg.mu.Unlock()
	e.eng.Evaluate()
	e.advance(time.Second)
	a := e.eng.Active()
	if len(a) != 1 || a[0].Type != TypeAgentOutdated || a[0].State != "firing" || !strings.Contains(a[0].Detail, "v5") {
		t.Fatalf("active = %+v", a)
	}
	e.idle(t)
	if e.tg.count() == 0 {
		t.Fatal("no notification for agent_outdated")
	}
	before := e.tg.count()

	// a failed update arrives from the agent
	e.reg.OnUpdateStatus("s1", common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true,
		State: common.UpdateRolledBack, Error: "v4 did not become healthy", FinishedAt: 1})
	e.advance(time.Second)
	e.idle(t)
	var failed bool
	for _, x := range e.eng.Active() {
		if x.Type == TypeUpdateFailed && x.State == "firing" {
			failed = true
		}
	}
	if !failed || e.tg.count() <= before {
		t.Fatalf("update_failed did not fire/notify: %+v", e.eng.Active())
	}
	msgs := fmt.Sprint(e.tg.msgs)
	if !strings.Contains(msgs, "did not become healthy") {
		t.Fatalf("message lacks the reason: %s", msgs)
	}
	// and the alert ends after its window
	e.advance(25 * time.Hour)
	e.setSnapshot("s1", 5)
	e.reg.mu.Lock()
	e.reg.servers["s1"].Update = &common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true, State: common.UpdateRolledBack}
	e.reg.servers["s1"].updateFailedAt = e.clock.Add(-26 * time.Hour).UnixMilli()
	e.reg.mu.Unlock()
	e.advance(20 * time.Second)
	for _, x := range e.eng.Active() {
		if x.Type == TypeUpdateFailed {
			t.Fatalf("update_failed still active after its window: %+v", x)
		}
	}
}

func TestUpdateRuleValidation(t *testing.T) {
	r := Rule{Name: "x", Level: "info", Type: TypeAgentOutdated, Threshold: -1}
	if r.Validate() == nil {
		t.Fatal("negative days accepted")
	}
	r = Rule{Name: "x", Level: "info", Type: TypeUpdateFailed, WindowS: -5}
	if r.Validate() == nil {
		t.Fatal("negative window accepted")
	}
	for _, ok := range []Rule{{Name: "x", Level: "info", Type: TypeAgentOutdated, Threshold: 0}, {Name: "x", Level: "info", Type: TypeUpdateFailed}} {
		if err := ok.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}

// ---- status intake ----

func TestUpdateStatusFromAgentIsBoundedAndScrubbed(t *testing.T) {
	e := setup(t)
	e.setSnapshot("s1", 1)
	long := strings.Repeat("x", 5000)
	hist := make([]common.UpdateHistory, 50)
	for i := range hist {
		hist[i] = common.UpdateHistory{Action: "apply", Error: long}
	}
	e.reg.OnUpdateStatus("s1", common.UpdateStatus{Version: long, Error: "Get https://user:pw@files.example/x?token=abc failed " + long, History: hist})
	st, _ := e.reg.State("s1")
	if len(st.Update.Version) > 40 || len(st.Update.Error) > 300 || len(st.Update.History) != 10 || len(st.Update.History[0].Error) > 300 {
		t.Fatalf("not bounded: %d %d %d", len(st.Update.Version), len(st.Update.Error), len(st.Update.History))
	}
	b, _ := json.Marshal(st)
	if strings.Contains(string(b), "token=abc") || strings.Contains(string(b), "user:pw") {
		t.Fatalf("URL leaked: %s", b)
	}
	// a status for an unknown host is ignored
	e.reg.OnUpdateStatus("ghost", common.UpdateStatus{})
}

func TestLatestCache(t *testing.T) {
	e := setup(t)
	e.reg.upd.now = func() time.Time { return e.clock }
	calls := 0
	e.reg.upd.fetch = func(_ context.Context, ch, osName, arch string) (int, error) {
		calls++
		if ch != "STAGING" || osName != "linux" || arch != "arm64" {
			t.Errorf("asked for %s %s %s", ch, osName, arch)
		}
		return 7, nil
	}
	e.setSnapshot("s1", 1)
	e.setSnapshot("s2", 1)
	for _, n := range []string{"s1", "s2"} {
		e.reg.mu.Lock()
		e.reg.servers[n].Hello = common.Hello{Machine: n, OS: "linux", Arch: "arm64", Version: "3"}
		e.reg.servers[n].Update = &common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true}
		e.reg.mu.Unlock()
	}
	e.setSnapshot("dev", 1) // no update status: not asked about
	if n := e.reg.RefreshLatest(context.Background()); n != 1 || calls != 1 {
		t.Fatalf("lookups = %d calls = %d", n, calls)
	}
	st, _ := e.reg.State("s1")
	if v := e.reg.updateViewOf(st); v.Latest != 7 || !v.Available {
		t.Fatalf("view = %+v", v)
	}
	// a failing source keeps the last known version and records the error
	e.reg.upd.fetch = func(context.Context, string, string, string) (int, error) {
		return 0, fmt.Errorf("KV server unreachable")
	}
	e.reg.RefreshLatest(context.Background())
	if l := e.reg.LatestAll(); len(l) != 1 || l[0].Version != 7 || l[0].Error == "" {
		t.Fatalf("latest = %+v", l)
	}
}

// A Windows host is asked about, and offered, the windows/amd64 release only.
func TestLatestCacheAsksEachPlatformOnce(t *testing.T) {
	e := setup(t)
	e.reg.upd.now = func() time.Time { return e.clock }
	asked := map[string]int{}
	e.reg.upd.fetch = func(_ context.Context, ch, osName, arch string) (int, error) {
		asked[osName+"/"+arch]++
		if osName == "windows" {
			return 5, nil
		}
		return 9, nil
	}
	for n, osName := range map[string]string{"lin": "linux", "win1": "windows", "win2": "windows"} {
		e.setSnapshot(n, 1)
		e.reg.mu.Lock()
		e.reg.servers[n].Hello = common.Hello{Machine: n, OS: osName, Arch: "amd64", Version: "3"}
		e.reg.servers[n].Update = &common.UpdateStatus{Version: "3", VersionNum: 3, Channel: "STAGING", Published: true, OS: osName, Arch: "amd64"}
		e.reg.mu.Unlock()
	}
	e.reg.RefreshLatest(context.Background())
	if asked["windows/amd64"] != 1 || asked["linux/amd64"] != 1 || len(asked) != 2 {
		t.Fatalf("lookups = %v", asked)
	}
	st, _ := e.reg.State("win1")
	if v := e.reg.updateViewOf(st); v.Latest != 5 {
		t.Fatalf("windows host sees latest %d, want its own platform's 5", v.Latest)
	}
	// A rollout to v9 skips the Windows host: its platform stops at v5.
	ro, f, _ := newRolloutEnv(t, "lin", "win")
	f.mutate("win", func(s *ServerState) { s.Hello.OS, s.Update.OS = "windows", "windows" })
	r, err := ro.Start(RolloutRequest{Version: 9, Channel: "STAGING"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if hs := hostStates(t, ro, r.ID); hs["win"] != hostWaiting || hs["lin"] != hostWaiting {
		t.Fatalf("without platform knowledge both stay eligible: %v", hs)
	}
	ro2, f2, _ := newRolloutEnv(t, "lin", "win")
	f2.mutate("win", func(s *ServerState) { s.Hello.OS, s.Update.OS = "windows", "windows" })
	ro2.fleet = platformFleet{f2, map[string]int{"windows": 5, "linux": 9}}
	r2, err := ro2.Start(RolloutRequest{Version: 9, Channel: "STAGING"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if hs := hostStates(t, ro2, r2.ID); hs["win"] != hostSkipped || hs["lin"] != hostWaiting {
		t.Fatalf("windows host must be skipped: %v", hs)
	}
}

// platformFleet adds the per-platform release knowledge the registry has.
type platformFleet struct {
	*updFleet
	latest map[string]int
}

func (p platformFleet) latestFor(s ServerState) (latestInfo, bool) {
	v, ok := p.latest[s.Hello.OS]
	return latestInfo{Version: v, OS: s.Hello.OS, Arch: s.Hello.Arch}, ok
}
