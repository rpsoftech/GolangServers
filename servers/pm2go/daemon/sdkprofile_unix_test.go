//go:build !windows

package daemon

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/pprof/profile"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestCaptureEveryKindFromARealApp(t *testing.T) {
	m := sdkManager(t)
	startProfApp(t, m, "prof", 1)
	for _, kind := range []string{"heap", "goroutine", "cpu", "mutex", "block"} {
		res, err := m.CaptureProfile("prof", nil, kind, 1)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		p, err := profile.Parse(bytes.NewReader(res.Data))
		if err != nil || len(p.SampleType) == 0 {
			t.Fatalf("%s: not a pprof profile: %v", kind, err)
		}
		if res.Name != "prof" || res.Instance != 0 || res.PID <= 0 {
			t.Fatalf("%s: result meta %+v", kind, res)
		}
		if kind == "cpu" {
			found := false
			for _, s := range p.Sample {
				for _, l := range s.Location {
					for _, ln := range l.Line {
						found = found || strings.HasSuffix(ln.Function.Name, "main.burn")
					}
				}
			}
			if !found {
				t.Fatal("cpu profile of the busy app does not contain main.burn")
			}
		}
	}
}

func TestCaptureErrors(t *testing.T) {
	m := sdkManager(t)
	if _, err := m.CaptureProfile("nope", nil, "heap", 0); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown process: %v", err)
	}
	startProfApp(t, m, "prof", 2)
	for _, c := range []struct {
		target, kind string
		seconds      int
		want         string
	}{
		{"prof", "bogus", 1, "unknown profile kind"},
		{"prof", "cpu", 0, "between 1 and 60"},
		{"prof", "cpu", 61, "between 1 and 60"},
		{"all", "heap", 0, "one process"},
		{"", "heap", 0, "one process"},
	} {
		if _, err := m.CaptureProfile(c.target, nil, c.kind, c.seconds); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	inst := 7
	if _, err := m.CaptureProfile("prof", &inst, "heap", 0); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("missing instance: %v", err)
	}
	// instance picking
	inst = 1
	res, err := m.CaptureProfile("prof", &inst, "heap", 0)
	if err != nil || res.Instance != 1 {
		t.Fatalf("instance 1: %+v %v", res, err)
	}
}

func TestOneCaptureAtATimeAndAppDyingMidCapture(t *testing.T) {
	m := sdkManager(t)
	startProfApp(t, m, "prof", 1)
	procs, _ := m.resolve("prof")
	c := procs[0].sdk.get()

	type result struct {
		res ProfileResult
		err error
	}
	first := make(chan result, 1)
	go func() {
		r, err := m.CaptureProfile("prof", nil, "cpu", 60)
		first <- result{r, err}
	}()
	sdkEventually(t, "the capture to start", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.prof != nil
	})
	if _, err := m.CaptureProfile("prof", nil, "heap", 0); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second capture: %v", err)
	}
	if _, err := m.Stop("prof"); err != nil {
		t.Fatal(err)
	}
	r := <-first
	if r.err == nil || !strings.Contains(r.err.Error(), "disconnected") {
		t.Fatalf("capture of a dying app: %+v", r)
	}
	c.mu.Lock()
	busy := c.prof != nil
	c.mu.Unlock()
	if busy {
		t.Fatal("job left behind")
	}
}

// ---- a real app ----

var (
	profAppOnce sync.Once
	profAppPath string
	profAppErr  error
)

func profApp(t *testing.T) string {
	t.Helper()
	profAppOnce.Do(func() {
		dir, err := os.MkdirTemp("", "pmgo-profapp")
		if err != nil {
			profAppErr = err
			return
		}
		profAppPath = filepath.Join(dir, "profapp")
		if out, err := exec.Command("go", "build", "-o", profAppPath, "./testdata/profapp").CombinedOutput(); err != nil {
			profAppErr = fmt.Errorf("build helper: %v\n%s", err, out)
		}
	})
	if profAppErr != nil {
		t.Fatal(profAppErr)
	}
	return profAppPath
}

func startProfApp(t *testing.T, m *Manager, name string, instances int) {
	t.Helper()
	if _, err := m.Start(common.StartParams{Config: common.AppConfig{
		Name: name, Script: profApp(t), Cwd: t.TempDir(), Instances: instances, KillTimeoutMs: 4000}}); err != nil {
		t.Fatal(err)
	}
	sdkEventually(t, "the app's SDK connection", func() bool {
		procs, err := m.resolve(name)
		if err != nil {
			return false
		}
		for _, p := range procs {
			if p.sdk.get() == nil {
				return false
			}
		}
		return true
	})
}
