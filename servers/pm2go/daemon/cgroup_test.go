package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// fakeCgroupRoot builds a temp directory that looks like a delegated cgroup v2
// tree: <root>/system.slice/pm2go.service is the daemon's cgroup. Nothing real
// is touched. It installs the env as cgEnv for the test.
func fakeCgroupRoot(t *testing.T, controllers string) (root, base string) {
	t.Helper()
	root = t.TempDir()
	base = filepath.Join(root, "system.slice", "pm2go.service")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	must := func(p, v string) {
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(root, "cgroup.controllers"), "cpuset cpu io memory pids\n")
	must(filepath.Join(base, "cgroup.controllers"), controllers+"\n")
	self := filepath.Join(t.TempDir(), "cgroup")
	must(self, "0::/system.slice/pm2go.service\n")
	old := cgEnv
	cgEnv = &cgroupEnv{supported: true, mount: root, self: self, moveSelf: true, removeAll: true}
	t.Cleanup(func() { cgEnv = old })
	return root, base
}

func cgRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestCgroupWritesLimits(t *testing.T) {
	_, base := fakeCgroupRoot(t, "cpu memory pids")
	cfg := common.AppConfig{Name: "web app", Script: "x", MemoryLimit: "512M", CPULimit: 1.5, PidsLimit: 100}
	g, err := cgEnv.newCgroup(cfg, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, "pm2go", "web_app-2")
	if g.dir != want {
		// SafeName decides the exact spelling; the directory must be below pm2go.
		if filepath.Dir(g.dir) != filepath.Join(base, "pm2go") || !strings.HasSuffix(g.dir, "-2") {
			t.Fatalf("dir = %s, want below %s", g.dir, filepath.Join(base, "pm2go"))
		}
	}
	for file, val := range map[string]string{
		"memory.max": "536870912", "cpu.max": "150000 100000", "pids.max": "100", "memory.oom.group": "1",
	} {
		if got := cgRead(t, filepath.Join(g.dir, file)); got != val {
			t.Errorf("%s = %q, want %q", file, got, val)
		}
	}
	// The daemon moved into its own leaf and the controllers were enabled for the children.
	if got := cgRead(t, filepath.Join(base, "daemon", "cgroup.procs")); got != strconv.Itoa(os.Getpid()) {
		t.Errorf("daemon leaf procs = %q", got)
	}
	if got := cgRead(t, filepath.Join(base, "pm2go", "cgroup.subtree_control")); got == "" {
		t.Error("controllers not enabled below pm2go")
	}
	if err := g.addPID(4242); err != nil {
		t.Fatal(err)
	}
	if got := cgRead(t, filepath.Join(g.dir, "cgroup.procs")); got != "4242" {
		t.Errorf("cgroup.procs = %q", got)
	}
	if err := g.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(g.dir); !os.IsNotExist(err) {
		t.Errorf("cgroup directory still there: %v", err)
	}
}

func TestCgroupOnlyConfiguredLimitsAreWritten(t *testing.T) {
	fakeCgroupRoot(t, "cpu memory pids")
	g, err := cgEnv.newCgroup(common.AppConfig{Name: "a", Script: "x", PidsLimit: 7}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"memory.max", "cpu.max"} {
		if _, err := os.Stat(filepath.Join(g.dir, f)); err == nil {
			t.Errorf("%s written without a limit", f)
		}
	}
	if got := cgRead(t, filepath.Join(g.dir, "pids.max")); got != "7" {
		t.Errorf("pids.max = %q", got)
	}
}

func TestCgroupMissingController(t *testing.T) {
	fakeCgroupRoot(t, "cpu pids") // no memory
	_, err := cgEnv.newCgroup(common.AppConfig{Name: "a", Script: "x", MemoryLimit: "1G"}, 0)
	if err == nil || !strings.Contains(err.Error(), `"memory"`) || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("err = %v", err)
	}
	if err := cgroupPrecheck(common.AppConfig{Name: "a", Script: "x", MemoryLimit: "1G"}); err == nil {
		t.Fatal("precheck must fail")
	}
	// Limits of other controllers still work.
	if err := cgroupPrecheck(common.AppConfig{Name: "a", Script: "x", PidsLimit: 5}); err != nil {
		t.Fatal(err)
	}
}

func TestCgroupUnavailable(t *testing.T) {
	old := cgEnv
	t.Cleanup(func() { cgEnv = old })
	cgEnv = &cgroupEnv{reason: "cgroup limits need Linux"}
	err := cgroupPrecheck(common.AppConfig{Name: "a", Script: "x", CPULimit: 1})
	if err == nil || !strings.Contains(err.Error(), "Linux") {
		t.Fatalf("err = %v", err)
	}
	if err := cgroupPrecheck(common.AppConfig{Name: "a", Script: "x"}); err != nil {
		t.Fatalf("no limits must never fail: %v", err)
	}
	// v1 or no cgroup mount: the controllers file is missing.
	root := t.TempDir()
	cgEnv = &cgroupEnv{supported: true, mount: root, self: filepath.Join(root, "self")}
	err = cgroupPrecheck(common.AppConfig{Name: "a", Script: "x", CPULimit: 1})
	if err == nil || !strings.Contains(err.Error(), "cgroup.controllers") {
		t.Fatalf("err = %v", err)
	}
}

func TestCgroupStats(t *testing.T) {
	fakeCgroupRoot(t, "cpu memory pids")
	g, err := cgEnv.newCgroup(common.AppConfig{Name: "a", Script: "x", MemoryLimit: "1G"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(g.dir, "memory.current"), []byte("1234\n"), 0o644)
	os.WriteFile(filepath.Join(g.dir, "memory.events"), []byte("low 0\nhigh 0\nmax 4\noom 2\noom_kill 1\n"), 0o644)
	os.WriteFile(filepath.Join(g.dir, "cpu.stat"), []byte("usage_usec 5\nnr_periods 10\nnr_throttled 3\nthrottled_usec 7000\n"), 0o644)
	s := g.stats()
	if s.current != 1234 || s.oom != 1 || s.throttled != 3 || s.throttledUs != 7000 {
		t.Fatalf("stats = %+v", s)
	}
	h := cgEnv.openCgroup(common.AppConfig{Name: "a", Script: "x"}, 0)
	if h == nil || h.baseOOM != 1 {
		t.Fatalf("reopened = %+v", h)
	}
	if cgEnv.openCgroup(common.AppConfig{Name: "a", Script: "x"}, 9) != nil {
		t.Fatal("unknown leaf must not open")
	}
}

func TestCgroupBaseWhenDaemonAlreadyInLeaf(t *testing.T) {
	root, base := fakeCgroupRoot(t, "cpu memory pids")
	os.MkdirAll(filepath.Join(base, "pm2go"), 0o755)
	os.WriteFile(cgEnv.self, []byte("0::/system.slice/pm2go.service/daemon\n"), 0o644)
	got, err := cgEnv.baseDir()
	if err != nil || got != base {
		t.Fatalf("base = %s, %v (want %s under %s)", got, err, base, root)
	}
}

func TestCPUMax(t *testing.T) {
	for in, want := range map[float64]string{1: "100000 100000", 1.5: "150000 100000", 0.5: "50000 100000", 0.01: "1000 100000", 2.25: "225000 100000"} {
		if got := cpuMax(in); got != want {
			t.Errorf("cpuMax(%v) = %q, want %q", in, got, want)
		}
	}
}
