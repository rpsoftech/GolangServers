package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// cgroup v2 limits per app (docs/knowledge-base/pm2go-cgroups.md). This file
// holds the logic and works on any OS against an injected directory, so tests
// use a fake cgroup root. The Linux defaults and the CLONE_INTO_CGROUP spawn
// are in cgroup_linux.go, the unsupported stubs in cgroup_other.go.

const (
	cgPeriodUs = 100000 // cpu.max period
	cgSubdir   = "pm2go"
	cgSelfLeaf = "daemon" // the daemon moves here so the parent can delegate controllers
)

// cgroupEnv says where the cgroup v2 tree is.
type cgroupEnv struct {
	supported bool
	reason    string // why not supported
	mount     string // cgroup v2 mount, /sys/fs/cgroup
	self      string // file that names the daemon's own cgroup, /proc/self/cgroup
	useFD     bool   // start children with CLONE_INTO_CGROUP
	moveSelf  bool   // move the daemon into its own leaf to delegate controllers
	removeAll bool   // fake root: remove the directory with its files

	mu   sync.Mutex
	base string // cached base cgroup directory
}

// cgEnv is replaced by tests.
var cgEnv = defaultCgroupEnv()

// cgLimits are the parsed limits of one app.
type cgLimits struct {
	memory int64
	cpu    float64
	pids   int
}

func limitsOf(cfg common.AppConfig) (cgLimits, error) {
	if err := cfg.ValidateLimits(); err != nil {
		return cgLimits{}, err
	}
	m, _ := cfg.MemoryLimitBytes()
	return cgLimits{memory: m, cpu: cfg.CPULimit, pids: cfg.PidsLimit}, nil
}

func (l cgLimits) any() bool { return l.memory > 0 || l.cpu > 0 || l.pids > 0 }

func (l cgLimits) controllers() []string {
	var c []string
	if l.memory > 0 {
		c = append(c, "memory")
	}
	if l.cpu > 0 {
		c = append(c, "cpu")
	}
	if l.pids > 0 {
		c = append(c, "pids")
	}
	return c
}

// cpuMax is the cpu.max line for the given cores.
func cpuMax(cores float64) string {
	q := int64(cores*cgPeriodUs + 0.5)
	if q < 1000 { // the kernel minimum quota
		q = 1000
	}
	return fmt.Sprintf("%d %d", q, cgPeriodUs)
}

func cgWrite(path, val string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(val)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func fields(path string) []string {
	b, _ := os.ReadFile(path)
	return strings.Fields(string(b))
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s || v == "+"+s {
			return true
		}
	}
	return false
}

// baseDir returns the daemon's own cgroup directory.
func (e *cgroupEnv) baseDir() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.base != "" {
		return e.base, nil
	}
	if !e.supported {
		return "", errors.New(e.reason)
	}
	if _, err := os.Stat(filepath.Join(e.mount, "cgroup.controllers")); err != nil {
		return "", fmt.Errorf("cgroup v2 is not available: %s/cgroup.controllers is missing (cgroup limits need the unified hierarchy)", e.mount)
	}
	b, err := os.ReadFile(e.self)
	if err != nil {
		return "", fmt.Errorf("cgroup: read %s: %w", e.self, err)
	}
	rel := ""
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "0::") {
			rel = strings.TrimPrefix(line, "0::")
		}
	}
	if rel == "" {
		return "", errors.New("cgroup v2 is not available: the daemon is not in a unified cgroup (no 0:: line in " + e.self + ")")
	}
	rel = filepath.Clean("/" + rel)
	// A restarted daemon may already sit in its own leaf below the base.
	if filepath.Base(rel) == cgSelfLeaf {
		if st, err := os.Stat(filepath.Join(e.mount, filepath.Dir(rel), cgSubdir)); err == nil && st.IsDir() {
			rel = filepath.Dir(rel)
		}
	}
	e.base = filepath.Join(e.mount, rel)
	return e.base, nil
}

// precheck verifies that the limits can be applied: cgroup v2 exists, the
// controllers are available and the base directory is writable. It moves
// nothing.
func (e *cgroupEnv) precheck(l cgLimits) error {
	base, err := e.baseDir()
	if err != nil {
		return err
	}
	avail := fields(filepath.Join(base, "cgroup.controllers"))
	for _, c := range l.controllers() {
		if !has(avail, c) {
			return fmt.Errorf("cgroup controller %q is not available in %s (cgroup.controllers: %s); enable delegation, see pm2go-cgroups.md", c, base, strings.Join(avail, " "))
		}
	}
	if err := os.MkdirAll(filepath.Join(base, cgSubdir), 0o755); err != nil {
		return fmt.Errorf("cgroup %s is not writable: %v; run the daemon with Delegate=yes (see pm2go-cgroups.md)", base, err)
	}
	return nil
}

// prepare makes the controllers usable below <base>/pm2go.
func (e *cgroupEnv) prepare(l cgLimits) (string, error) {
	if err := e.precheck(l); err != nil {
		return "", err
	}
	base, _ := e.baseDir()
	sub := filepath.Join(base, cgSubdir)
	e.mu.Lock()
	defer e.mu.Unlock()
	need := l.controllers()
	var missing []string
	enabled := fields(filepath.Join(base, "cgroup.subtree_control"))
	for _, c := range need {
		if !has(enabled, c) {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		if e.moveSelf {
			// A cgroup with its own processes cannot delegate controllers
			// ("no internal processes"), so the daemon moves into a leaf.
			leaf := filepath.Join(base, cgSelfLeaf)
			if err := os.MkdirAll(leaf, 0o755); err != nil {
				return "", fmt.Errorf("cgroup: create %s: %w", leaf, err)
			}
			if err := cgWrite(filepath.Join(leaf, "cgroup.procs"), strconv.Itoa(os.Getpid())); err != nil {
				return "", fmt.Errorf("cgroup: move the daemon into %s: %w", leaf, err)
			}
		}
		for _, c := range missing {
			if err := cgWrite(filepath.Join(base, "cgroup.subtree_control"), "+"+c); err != nil {
				return "", fmt.Errorf("cgroup: enable controller %q in %s: %v (other processes may still run in that cgroup: stop them or start the daemon in a delegated unit, see pm2go-cgroups.md)", c, base, err)
			}
		}
	}
	subEnabled := fields(filepath.Join(sub, "cgroup.subtree_control"))
	for _, c := range need {
		if !has(subEnabled, c) {
			if err := cgWrite(filepath.Join(sub, "cgroup.subtree_control"), "+"+c); err != nil {
				return "", fmt.Errorf("cgroup: enable controller %q in %s: %w", c, sub, err)
			}
		}
	}
	return sub, nil
}

// cgroup is the leaf cgroup of one app instance. It is shared by the old and
// the new child of an overlapping reload, so it is counted and removed when
// the last child is gone.
type cgroup struct {
	env  *cgroupEnv
	dir  string
	refs int // guarded by Proc.mu

	// Counters already accounted for (guarded by Proc.mu); the values read
	// when the handle was created or last polled.
	baseOOM, baseThrottled, baseThrottledUs int64
}

func (g *cgroup) seenOOM() int64         { return g.baseOOM }
func (g *cgroup) seenThrottled() int64   { return g.baseThrottled }
func (g *cgroup) seenThrottledUs() int64 { return g.baseThrottledUs }

func cgLeafName(name string, instance int) string {
	return fmt.Sprintf("%s-%d", common.SafeName(name), instance)
}

// newCgroup creates (or reuses) the leaf for the app and writes the limits.
func (e *cgroupEnv) newCgroup(cfg common.AppConfig, instance int) (*cgroup, error) {
	l, err := limitsOf(cfg)
	if err != nil {
		return nil, err
	}
	sub, err := e.prepare(l)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(sub, cgLeafName(cfg.Name, instance))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cgroup: create %s: %w", dir, err)
	}
	g := &cgroup{env: e, dir: dir}
	if err := g.apply(l); err != nil {
		g.remove()
		return nil, err
	}
	return g, nil
}

// apply writes the limits. Limits that are not set are reset when the file
// exists, so a leftover leaf from an older config does not keep a stale limit.
func (g *cgroup) apply(l cgLimits) error {
	type kv struct {
		file, val string
		set       bool
	}
	for _, x := range []kv{
		{"memory.max", strconv.FormatInt(l.memory, 10), l.memory > 0},
		{"cpu.max", cpuMax(l.cpu), l.cpu > 0},
		{"pids.max", strconv.Itoa(l.pids), l.pids > 0},
	} {
		path := filepath.Join(g.dir, x.file)
		if !x.set {
			if _, err := os.Stat(path); err == nil && !g.env.removeAll {
				reset := "max"
				if x.file == "cpu.max" {
					reset = fmt.Sprintf("max %d", cgPeriodUs)
				}
				_ = cgWrite(path, reset)
			}
			continue
		}
		if err := cgWrite(path, x.val); err != nil {
			return fmt.Errorf("cgroup: write %s: %w", path, err)
		}
	}
	if l.memory > 0 {
		// Kill the whole app together on OOM, not one random process of it.
		_ = cgWrite(filepath.Join(g.dir, "memory.oom.group"), "1")
	}
	return nil
}

// openCgroup attaches to an existing leaf (an adopted child after a daemon
// restart). It returns nil when the leaf does not exist.
func (e *cgroupEnv) openCgroup(cfg common.AppConfig, instance int) *cgroup {
	if !e.supported {
		return nil
	}
	base, err := e.baseDir()
	if err != nil {
		return nil
	}
	dir := filepath.Join(base, cgSubdir, cgLeafName(cfg.Name, instance))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil
	}
	g := &cgroup{env: e, dir: dir}
	s := g.stats()
	g.baseOOM, g.baseThrottled, g.baseThrottledUs = s.oom, s.throttled, s.throttledUs
	return g
}

// addPID moves a process into the cgroup (used when CLONE_INTO_CGROUP is not).
func (g *cgroup) addPID(pid int) error {
	return cgWrite(filepath.Join(g.dir, "cgroup.procs"), strconv.Itoa(pid))
}

type cgStats struct {
	current        int64
	oom, throttled int64
	throttledUs    int64
}

// stats reads the counters. Missing files read as zero.
func (g *cgroup) stats() cgStats {
	var s cgStats
	s.current = readInt(filepath.Join(g.dir, "memory.current"))
	for _, kv := range keyed(filepath.Join(g.dir, "memory.events")) {
		if kv[0] == "oom_kill" {
			s.oom = atoi(kv[1])
		}
	}
	for _, kv := range keyed(filepath.Join(g.dir, "cpu.stat")) {
		switch kv[0] {
		case "nr_throttled":
			s.throttled = atoi(kv[1])
		case "throttled_usec":
			s.throttledUs = atoi(kv[1])
		}
	}
	return s
}

func keyed(path string) [][2]string {
	b, _ := os.ReadFile(path)
	var out [][2]string
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			out = append(out, [2]string{f[0], f[1]})
		}
	}
	return out
}

func atoi(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

func readInt(path string) int64 {
	b, _ := os.ReadFile(path)
	return atoi(strings.TrimSpace(string(b)))
}

// remove deletes the leaf. Descendants that outlive the leader keep it busy
// for a moment; if it stays busy it is left and reused by the next start.
func (g *cgroup) remove() error {
	var err error
	deadline := time.Now().Add(5 * time.Second)
	for {
		if g.env.removeAll {
			err = os.RemoveAll(g.dir)
		} else {
			err = os.Remove(g.dir)
		}
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
}
