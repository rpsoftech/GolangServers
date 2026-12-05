//go:build !windows

package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/utility/updater"
	"github.com/rpsoftech/golang-servers/utility/updater/updatertest"
)

// ---- helper binaries ----

var (
	otaBuildMu  sync.Mutex
	otaBuildDir string
	otaBuilt    = map[string]string{}
)

// helperBinary builds testdata/otahelper once per (version, mode) and returns
// its path.
func helperBinary(t *testing.T, version, mode string) string {
	t.Helper()
	otaBuildMu.Lock()
	defer otaBuildMu.Unlock()
	if otaBuildDir == "" {
		d, err := os.MkdirTemp("", "pgota-build")
		if err != nil {
			t.Fatal(err)
		}
		otaBuildDir = d
	}
	key := version + "-" + mode
	if p, ok := otaBuilt[key]; ok {
		return p
	}
	out := filepath.Join(otaBuildDir, "helper-"+key)
	cmd := exec.Command("go", "build", "-o", out, "-ldflags", "-X main.version="+version+" -X main.mode="+mode, "./testdata/otahelper")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, b)
	}
	otaBuilt[key] = out
	return out
}

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ---- fixture ----

type otaFix struct {
	t        *testing.T
	home     string
	dir      string
	exe      string
	old      []byte // content of the installed binary
	src      *updatertest.Server
	u        *Updater
	restarts atomic.Int32
	clock    *fakeClock
	deps     UpdaterDeps
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newOTA(t *testing.T, tweak func(*UpdaterDeps)) *otaFix {
	t.Helper()
	old := otaSupported
	otaSupported = true
	t.Cleanup(func() { otaSupported = old })
	home, err := os.MkdirTemp("/tmp", "pgota")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("PMGO_HOME", home)
	t.Setenv("PMGO_SUPERVISED", "1") // a helper that must restart itself just exits, like under systemd
	f := &otaFix{t: t, home: home, dir: t.TempDir(), clock: &fakeClock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.Local)}}
	f.exe = filepath.Join(f.dir, "pm2go")
	f.old = readFile(t, helperBinary(t, "1", "ok"))
	if err := os.WriteFile(f.exe, f.old, 0o755); err != nil {
		t.Fatal(err)
	}
	f.src = updatertest.New(t, updater.PM2GoProjectName)
	f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeNotify}, KVBaseURL: f.src.KVBaseURL()})
	f.deps = UpdaterDeps{Version: "1", BuildEnv: "STAGING", ExePath: f.exe, Client: f.src.Client(), Now: f.clock.Now,
		Restart: func() { f.restarts.Add(1) }, CheckUnit: func() error { return nil }}
	if tweak != nil {
		tweak(&f.deps)
	}
	f.u = NewUpdater(f.deps)
	return f
}

func (f *otaFix) writeConfig(c common.UpdateConfig) {
	f.t.Helper()
	if err := writeJSONAtomic(common.UpdateConfigFile(), c, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *otaFix) publish(version int, bin []byte, mut ...func(*updatertest.Release)) {
	r := updatertest.Release{Version: version, Binary: bin}
	for _, m := range mut {
		m(&r)
	}
	f.src.Publish(r)
}

func (f *otaFix) publishHelper(version int, mode string, mut ...func(*updatertest.Release)) []byte {
	b := readFile(f.t, helperBinary(f.t, strconv.Itoa(version), mode))
	f.publish(version, b, mut...)
	return b
}

// untouched asserts that a failed update changed nothing on disk.
func (f *otaFix) untouched() {
	f.t.Helper()
	if !bytes.Equal(readFile(f.t, f.exe), f.old) {
		f.t.Fatal("the installed binary changed")
	}
	for _, s := range []string{".new", ".new.gz.tmp"} {
		if _, err := os.Stat(f.exe + s); err == nil {
			f.t.Fatalf("%s was left behind", s)
		}
	}
	if _, err := os.Stat(common.UpdatePendingFile()); err == nil {
		f.t.Fatal("update-pending.json exists")
	}
	if f.restarts.Load() != 0 {
		f.t.Fatal("a restart was requested")
	}
}

// supervise starts the installed binary n times in a row, like a service
// manager with Restart=always, and returns the exit codes.
func (f *otaFix) supervise(n int) []int {
	f.t.Helper()
	var codes []int
	for range n {
		cmd := exec.Command(f.exe, "daemon")
		cmd.Env = os.Environ()
		err := cmd.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			f.t.Fatal(err)
		}
		codes = append(codes, code)
	}
	return codes
}

// ---- tests ----

func TestApplyInstallsAndGateCommits(t *testing.T) {
	f := newOTA(t, nil)
	newBin := f.publishHelper(2, "ok")
	st, err := f.u.Check(context.Background(), "")
	if err != nil || !st.Available || st.Latest != 2 {
		t.Fatalf("check: %+v %v", st, err)
	}
	if err := f.u.Apply(context.Background(), common.UpdateParams{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readFile(t, f.exe), newBin) {
		t.Fatal("the new binary is not installed")
	}
	if !bytes.Equal(readFile(t, f.exe+".prev"), f.old) {
		t.Fatal("the previous binary was not kept")
	}
	if f.restarts.Load() != 1 {
		t.Fatalf("restarts = %d", f.restarts.Load())
	}
	p := readPending()
	if p == nil || p.From != "1" || p.To != "2" || p.Attempts != 0 {
		t.Fatalf("pending = %+v", p)
	}
	if st := f.u.Status(); st.State != common.UpdateRestarting || !st.Pending || !st.CanRollback {
		t.Fatalf("status = %+v", st)
	}
	// The service manager starts the new binary; it passes the gate and commits.
	if codes := f.supervise(1); len(codes) != 1 || codes[0] != 0 {
		t.Fatalf("exit codes %v", codes)
	}
	if _, err := os.Stat(common.UpdatePendingFile()); err == nil {
		t.Fatal("pending file still there after a healthy start")
	}
	var s updateState
	_ = readJSON(common.UpdateStateFile(), &s)
	if len(s.History) == 0 || !s.History[len(s.History)-1].OK || s.History[len(s.History)-1].To != "2" {
		t.Fatalf("history = %+v", s.History)
	}
}

func TestBadReleasesLeaveTheOldBinary(t *testing.T) {
	cases := []struct {
		name string
		rel  func(*updatertest.Release)
		want string
	}{
		{"bad signature", func(r *updatertest.Release) { r.BadSignature = true }, "signature"},
		{"unsigned", func(r *updatertest.Release) { r.Unsigned = true }, "signature"},
		{"bad hash", func(r *updatertest.Release) { r.BadHash = true }, "hash"},
		{"truncated", func(r *updatertest.Release) { r.Truncate = true }, ""},
		{"signed for another platform", func(r *updatertest.Release) { r.OtherKey = "STAGING_pm2go_plan9_mips" }, "signature"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newOTA(t, nil)
			f.publishHelper(2, "ok", c.rel)
			err := f.u.Apply(context.Background(), common.UpdateParams{})
			if err == nil {
				t.Fatal("update accepted")
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
			f.untouched()
			st := f.u.Status()
			if st.State != common.UpdateFailed || st.Error == "" {
				t.Fatalf("status = %+v", st)
			}
			if strings.Contains(st.Error, "https://") || strings.Contains(st.Error, "127.0.0.1") {
				t.Fatalf("error leaks the source URL: %q", st.Error)
			}
		})
	}
}

func TestSelfTestFailureNeverSwaps(t *testing.T) {
	for _, mode := range []string{"selftestfail", "badversion"} {
		t.Run(mode, func(t *testing.T) {
			f := newOTA(t, nil)
			f.publishHelper(2, mode)
			err := f.u.Apply(context.Background(), common.UpdateParams{})
			if err == nil || !strings.Contains(err.Error(), "self-test") {
				t.Fatalf("err = %v", err)
			}
			f.untouched()
			if _, err := os.Stat(f.exe + ".prev"); err == nil {
				t.Fatal("pm2go.prev created for an update that never happened")
			}
		})
	}
}

func TestSelfTestRunsOnlyAfterVerification(t *testing.T) {
	var ran atomic.Bool
	f := newOTA(t, func(d *UpdaterDeps) {
		d.SelfTest = func(context.Context, string, int) error { ran.Store(true); return nil }
	})
	f.publishHelper(2, "ok", func(r *updatertest.Release) { r.BadSignature = true })
	if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil {
		t.Fatal("accepted")
	}
	f.publishHelper(3, "ok", func(r *updatertest.Release) { r.BadHash = true })
	if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil {
		t.Fatal("accepted")
	}
	if ran.Load() {
		t.Fatal("the downloaded file was executed although it did not verify")
	}
}

func TestRefusals(t *testing.T) {
	t.Run("not newer, and lower version without force", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.Version = "5" })
		f.old = readFile(t, f.exe)
		f.publishHelper(3, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil || !strings.Contains(err.Error(), "up to date") {
			t.Fatalf("err = %v", err)
		}
		f.untouched()
	})
	t.Run("force installs a lower version", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.Version = "5" })
		f.publishHelper(3, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{Force: true}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("unknown channel", func(t *testing.T) {
		f := newOTA(t, nil)
		f.publishHelper(2, "ok")
		for _, ch := range []string{"prod", "https://evil.example/x", "../x", "staging "} {
			if err := f.u.Apply(context.Background(), common.UpdateParams{Channel: ch}); err == nil {
				t.Fatalf("channel %q accepted", ch)
			}
			if _, err := f.u.Check(context.Background(), ch); err == nil {
				t.Fatalf("check on channel %q accepted", ch)
			}
		}
		f.untouched()
	})
	t.Run("version other than the newest", func(t *testing.T) {
		f := newOTA(t, nil)
		f.publishHelper(2, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{Version: 7}); err == nil {
			t.Fatal("accepted")
		}
		f.untouched()
	})
	t.Run("development build", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.BuildEnv = "-" })
		f.u.d.BuildEnv = ""
		f.publishHelper(2, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil || !strings.Contains(err.Error(), "development build") {
			t.Fatalf("err = %v", err)
		}
		if err := f.u.ApplyAsync(common.UpdateParams{Remote: true, Force: true, Channel: "STAGING"}); err == nil {
			t.Fatal("the hub moved a development build onto a channel")
		}
		f.untouched()
		if st := f.u.Status(); st.Published || st.Available {
			t.Fatalf("status = %+v", st)
		}
	})
	t.Run("mode off refuses the hub but not the person", func(t *testing.T) {
		f := newOTA(t, nil)
		f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeOff}, KVBaseURL: f.src.KVBaseURL()})
		f.publishHelper(2, "ok")
		if err := f.u.ApplyAsync(common.UpdateParams{Remote: true}); err == nil {
			t.Fatal("hub apply accepted in mode off")
		}
		f.untouched()
	})
	t.Run("another channel needs force", func(t *testing.T) {
		f := newOTA(t, nil)
		f.src.Publish(updatertest.Release{Env: "PRODUCTION", Version: 2, Binary: readFile(t, helperBinary(t, "2", "ok"))})
		if err := f.u.Apply(context.Background(), common.UpdateParams{Channel: "PRODUCTION"}); err == nil {
			t.Fatal("accepted without force")
		}
		f.untouched()
	})
	t.Run("update still pending", func(t *testing.T) {
		f := newOTA(t, nil)
		f.publishHelper(2, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err != nil {
			t.Fatal(err)
		}
		f.publishHelper(3, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil || !strings.Contains(err.Error(), "not been confirmed") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("not enough disk", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.FreeBytes = func(string) (uint64, error) { return 1 << 20, nil } })
		f.publishHelper(2, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil || !strings.Contains(err.Error(), "disk space") {
			t.Fatalf("err = %v", err)
		}
		f.untouched()
	})
	t.Run("systemd unit would stop the applications", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.CheckUnit = func() error { return errors.New("KillMode=control-group") } })
		f.publishHelper(2, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil {
			t.Fatal("accepted")
		}
		f.untouched()
	})
	t.Run("not linux", func(t *testing.T) {
		f := newOTA(t, nil)
		otaSupported = false
		f.publishHelper(2, "ok")
		if err := f.u.Apply(context.Background(), common.UpdateParams{}); err == nil || !strings.Contains(err.Error(), "Linux only") {
			t.Fatalf("err = %v", err)
		}
		f.untouched()
	})
}

func TestUnwritableDirectory(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("directory permissions do not bind root")
	}
	f := newOTA(t, nil)
	f.publishHelper(2, "ok")
	if err := os.Chmod(f.dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(f.dir, 0o755) })
	err := f.u.Apply(context.Background(), common.UpdateParams{})
	if err == nil || !strings.Contains(err.Error(), "cannot write to") || !strings.Contains(err.Error(), "chown") {
		t.Fatalf("err = %v", err)
	}
	if f.src.Hits("/kv/STAGING_pm2go_"+runtime.GOOS+"_"+runtime.GOARCH) != 0 {
		t.Fatal("asked the release source although the install cannot work")
	}
	if f.u.Status().Writable {
		t.Fatal("status says writable")
	}
}

func TestCrashAfterSwapRollsBackAutomatically(t *testing.T) {
	f := newOTA(t, nil)
	f.publishHelper(2, "crash")
	if err := f.u.Apply(context.Background(), common.UpdateParams{}); err != nil {
		t.Fatal(err)
	}
	// Starts 1 and 2 crash and count; start 3 restores the old binary and
	// exits so the supervisor starts it; start 4 is the old binary, healthy.
	codes := f.supervise(4)
	if len(codes) != 4 || codes[0] != 2 || codes[1] != 2 || codes[2] != 0 || codes[3] != 0 {
		t.Fatalf("exit codes %v", codes)
	}
	if !bytes.Equal(readFile(t, f.exe), f.old) {
		t.Fatal("the old binary was not restored")
	}
	if _, err := os.Stat(common.UpdatePendingFile()); err == nil {
		t.Fatal("pending file left")
	}
	st := NewUpdater(f.deps).Status()
	if st.State != common.UpdateRolledBack || !strings.Contains(st.Error, "rolled back") || st.Blocked != 2 {
		t.Fatalf("status = %+v", st)
	}
	// auto mode must not install the release that just failed
	f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeAuto}, KVBaseURL: f.src.KVBaseURL()})
	f.u.AutoTick(context.Background())
	if f.restarts.Load() != 1 { // only the first apply
		t.Fatalf("auto mode installed the blocked version again (restarts %d)", f.restarts.Load())
	}
	if st := f.u.Status(); st.Available {
		t.Fatal("blocked version reported as available")
	}
	// a person can still force it
	if err := f.u.Apply(context.Background(), common.UpdateParams{Force: true}); err != nil {
		t.Fatal(err)
	}
}

func TestStalePendingFileIsDropped(t *testing.T) {
	f := newOTA(t, nil)
	if err := writeJSONAtomic(common.UpdatePendingFile(), pendingUpdate{From: "1", To: "2"}, 0o600); err != nil {
		t.Fatal(err)
	}
	restart, err := f.u.Recover() // running version 1 = the swap never happened
	if err != nil || restart {
		t.Fatalf("restart=%v err=%v", restart, err)
	}
	if readPending() != nil {
		t.Fatal("stale pending file kept")
	}
}

func TestNoPreviousBinaryToRestore(t *testing.T) {
	f := newOTA(t, func(d *UpdaterDeps) { d.Version = "2" })
	if err := writeJSONAtomic(common.UpdatePendingFile(), pendingUpdate{From: "1", To: "2", Attempts: 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	restart, err := f.u.Recover()
	if err == nil || restart {
		t.Fatalf("restart=%v err=%v", restart, err)
	}
	if st := f.u.Status(); st.State != common.UpdateFailed || st.Error == "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestManualRollback(t *testing.T) {
	f := newOTA(t, nil)
	if err := f.u.Rollback(context.Background(), false); err == nil {
		t.Fatal("rolled back with nothing to roll back to")
	}
	f.publishHelper(2, "ok")
	if err := f.u.Apply(context.Background(), common.UpdateParams{}); err != nil {
		t.Fatal(err)
	}
	f.supervise(1) // commit
	if err := f.u.Rollback(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readFile(t, f.exe), f.old) {
		t.Fatal("not restored")
	}
	if f.restarts.Load() != 2 {
		t.Fatalf("restarts %d", f.restarts.Load())
	}
	if st := NewUpdater(f.deps).Status(); st.State != common.UpdateRolledBack || st.CanRollback {
		t.Fatalf("status = %+v", st)
	}
}

func TestHealthGate(t *testing.T) {
	write := func() {
		if err := writeJSONAtomic(common.UpdatePendingFile(), pendingUpdate{From: "1", To: "2"}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("no hub: waits for the commit delay", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.Version = "2"; d.CommitDelay = 20 * time.Second })
		write()
		f.u.MarkLoaded()
		if f.u.EvaluateGate() {
			t.Fatal("committed at once")
		}
		f.clock.Advance(19 * time.Second)
		if f.u.EvaluateGate() {
			t.Fatal("committed early")
		}
		f.clock.Advance(2 * time.Second)
		if !f.u.EvaluateGate() || readPending() != nil {
			t.Fatal("did not commit")
		}
	})
	t.Run("not before the state is loaded", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.Version = "2" })
		write()
		f.clock.Advance(time.Hour)
		if f.u.EvaluateGate() {
			t.Fatal("committed before MarkLoaded")
		}
	})
	t.Run("linked: waits for the hub", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.Version = "2"; d.HubWait = 10 * time.Minute })
		if err := common.SaveLink(common.LinkConfig{HubURL: "https://hub.example", Key: "k"}); err != nil {
			t.Fatal(err)
		}
		f.u = NewUpdater(f.deps2("2"))
		write()
		f.u.MarkLoaded()
		f.clock.Advance(5 * time.Minute)
		if f.u.EvaluateGate() {
			t.Fatal("committed without the hub")
		}
		f.u.NoteHubConnected()
		if !f.u.EvaluateGate() {
			t.Fatal("did not commit after the hub connected")
		}
	})
	t.Run("linked, hub never reachable: commits after the hub wait", func(t *testing.T) {
		f := newOTA(t, func(d *UpdaterDeps) { d.Version = "2"; d.HubWait = 10 * time.Minute })
		if err := common.SaveLink(common.LinkConfig{HubURL: "https://hub.example", Key: "k"}); err != nil {
			t.Fatal(err)
		}
		f.u = NewUpdater(f.deps2("2"))
		write()
		f.u.MarkLoaded()
		f.clock.Advance(11 * time.Minute)
		if !f.u.EvaluateGate() {
			t.Fatal("kept waiting for a hub that is down")
		}
	})
}

func (f *otaFix) deps2(version string) UpdaterDeps {
	d := f.deps
	d.Version = version
	return d
}

func TestAutoPolicy(t *testing.T) {
	at := func(f *otaFix, h, m int) { f.clock.t = time.Date(2026, 11, 29, h, m, 0, 0, time.Local) }
	setup := func(t *testing.T, p common.UpdatePolicy) *otaFix {
		f := newOTA(t, nil)
		f.writeConfig(common.UpdateConfig{UpdatePolicy: p, KVBaseURL: f.src.KVBaseURL()})
		f.publishHelper(2, "ok")
		return f
	}
	key := "/kv/STAGING_pm2go_" + runtime.GOOS + "_" + runtime.GOARCH
	t.Run("default is notify: checks, never installs", func(t *testing.T) {
		f := setup(t, common.UpdatePolicy{})
		if got := f.u.AutoTick(context.Background()); got != "checked" {
			t.Fatalf("tick = %q", got)
		}
		if f.restarts.Load() != 0 || !f.u.Status().Available {
			t.Fatal("notify mode installed or did not report")
		}
		if c, _ := LoadUpdateConfig(); c.Mode != common.UpdateModeNotify {
			t.Fatalf("default mode = %q", c.Mode)
		}
	})
	t.Run("off does nothing", func(t *testing.T) {
		f := setup(t, common.UpdatePolicy{Mode: common.UpdateModeOff})
		if got := f.u.AutoTick(context.Background()); got != "" || f.src.Hits(key) != 0 {
			t.Fatalf("tick = %q hits %d", got, f.src.Hits(key))
		}
	})
	t.Run("auto only inside the window", func(t *testing.T) {
		f := setup(t, common.UpdatePolicy{Mode: common.UpdateModeAuto, Window: "02:00-05:00", MinInterval: "5m"})
		at(f, 12, 0)
		if got := f.u.AutoTick(context.Background()); got != "checked" || f.restarts.Load() != 0 {
			t.Fatalf("outside the window: %q restarts %d", got, f.restarts.Load())
		}
		at(f, 12, 3) // inside min_interval: no new check, still outside the window
		if got := f.u.AutoTick(context.Background()); got != "" {
			t.Fatalf("min_interval ignored: %q", got)
		}
		at(f, 4, 59)
		f.clock.t = f.clock.t.Add(24 * time.Hour)
		if got := f.u.AutoTick(context.Background()); got != "applied" || f.restarts.Load() != 1 {
			t.Fatalf("inside the window: %q restarts %d", got, f.restarts.Load())
		}
	})
	t.Run("window wrapping midnight", func(t *testing.T) {
		f := setup(t, common.UpdatePolicy{Mode: common.UpdateModeAuto, Window: "22:00-02:00"})
		at(f, 23, 30)
		if got := f.u.AutoTick(context.Background()); got != "applied" {
			t.Fatalf("tick = %q", got)
		}
	})
	t.Run("a broken window never applies", func(t *testing.T) {
		f := newOTA(t, nil)
		f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeAuto, Window: "25:00-99:00"}, KVBaseURL: f.src.KVBaseURL()})
		f.publishHelper(2, "ok")
		f.u.AutoTick(context.Background())
		if f.restarts.Load() != 0 {
			t.Fatal("applied with an invalid policy")
		}
	})
}

func TestPolicyKeepsHostOnlyFields(t *testing.T) {
	f := newOTA(t, nil)
	ca := filepath.Join(f.home, "mirror-ca.pem")
	f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeNotify}, KVBaseURL: f.src.KVBaseURL(), CAFile: ca})
	st, err := f.u.SetPolicy(common.UpdatePolicy{Mode: common.UpdateModeAuto, Channel: "STAGING", Window: "01:00-03:00", MinInterval: "30m"})
	if err != nil || st.Mode != common.UpdateModeAuto || st.Window != "01:00-03:00" {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	c, _ := LoadUpdateConfig()
	if c.KVBaseURL != f.src.KVBaseURL() || c.CAFile != ca {
		t.Fatalf("host-only fields lost: %+v", c)
	}
	for _, bad := range []common.UpdatePolicy{
		{Mode: "yolo"}, {Channel: "prod"}, {Window: "2-5"}, {Window: "02:00-02:00"}, {MinInterval: "1s"}, {MinInterval: "soon"},
	} {
		if _, err := f.u.SetPolicy(bad); err == nil {
			t.Fatalf("policy %+v accepted", bad)
		}
	}
	if fi, _ := os.Stat(common.UpdateConfigFile()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestMirrorWithPrivateCA(t *testing.T) {
	f := newOTA(t, func(d *UpdaterDeps) { d.Client = nil })
	ca := filepath.Join(f.home, "ca.pem")
	if err := os.WriteFile(ca, f.src.CertPEM(), 0o644); err != nil {
		t.Fatal(err)
	}
	f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeNotify}, KVBaseURL: f.src.KVBaseURL(), CAFile: ca})
	f.publishHelper(2, "ok")
	if st, err := f.u.Check(context.Background(), ""); err != nil || !st.Available {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	// a plain-http mirror is refused
	f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeNotify},
		KVBaseURL: strings.Replace(f.src.KVBaseURL(), "https://", "http://", 1)})
	if _, err := f.u.Check(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckFailureIsNotAnUpdateFailure(t *testing.T) {
	f := newOTA(t, nil) // nothing published
	if _, err := f.u.Check(context.Background(), ""); err == nil {
		t.Fatal("expected an error")
	}
	st := f.u.Status()
	if st.State != common.UpdateIdle || st.CheckError == "" || st.Available {
		t.Fatalf("status = %+v", st)
	}
}

func TestScrubRemovesURLs(t *testing.T) {
	got := scrub(errors.New(`Get "https://user:secret@files.example/x.gz?token=abc": dial tcp: lookup failed ` + strings.Repeat("x", 500)))
	if strings.Contains(got, "secret") || strings.Contains(got, "token") || strings.Contains(got, "files.example") || len(got) > maxErrorLen {
		t.Fatalf("scrub left %q", got)
	}
}

func TestSelfCheckRejectsBrokenFiles(t *testing.T) {
	f := newOTA(t, nil)
	if err := SelfCheck(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(common.UpdateConfigFile(), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SelfCheck(); err == nil {
		t.Fatal("broken update.json passed")
	}
	_ = f
}

// A failed automatic install is not tried again at once: each try downloads the
// release and adds a history row.
func TestAutoUpdateWaitsAfterAFailedInstall(t *testing.T) {
	f := newOTA(t, nil)
	f.writeConfig(common.UpdateConfig{UpdatePolicy: common.UpdatePolicy{Mode: common.UpdateModeAuto, Window: "22:00-02:00"}, KVBaseURL: f.src.KVBaseURL()})
	f.publishHelper(2, "selftestfail")
	f.clock.t = time.Date(2026, 11, 29, 23, 0, 0, 0, time.Local)
	for i := 0; i < 5; i++ {
		f.clock.t = f.clock.t.Add(time.Minute)
		f.u.AutoTick(context.Background())
	}
	if n := len(f.u.Status().History); n != 1 {
		t.Fatalf("%d failed installs in 5 minutes, want 1", n)
	}
	f.clock.t = f.clock.t.Add(autoRetryAfter) // after the wait it tries again
	f.u.AutoTick(context.Background())
	if n := len(f.u.Status().History); n != 2 {
		t.Fatalf("history after the wait = %d, want 2", n)
	}
}
