//go:build !windows

package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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

// ---- reassembly ----

func chunksOf(data []byte, size int) [][]byte {
	var out [][]byte
	for len(data) > size {
		out, data = append(out, data[:size]), data[size:]
	}
	return append(out, data)
}

func TestAssemblerInOrderOutOfOrderAndDuplicates(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefgh"), 100)
	parts := chunksOf(data, 128) // 7 chunks
	last := len(parts) - 1

	a := newProfileAssembler(1 << 20)
	for i, p := range parts {
		if err := a.add(i, p, i == last); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.bytes(); err != nil || !bytes.Equal(got, data) || !a.complete() {
		t.Fatalf("in order: %v", err)
	}

	a = newProfileAssembler(1 << 20)
	for _, i := range []int{3, 6, 0, 5, 1, 4, 2} { // the last chunk is not the final arrival
		if err := a.add(i, parts[i], i == last); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.bytes(); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("out of order: %v", err)
	}

	a = newProfileAssembler(1 << 20)
	for _, i := range []int{0, 0, 1, 2, 1, 3, 4, 5, 6, 6} { // identical duplicates are harmless
		if err := a.add(i, parts[i], i == last); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := a.bytes(); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("duplicates: %v", err)
	}
}

func TestAssemblerRejectsBadInput(t *testing.T) {
	a := newProfileAssembler(1 << 20)
	if err := a.add(0, []byte("one"), false); err != nil {
		t.Fatal(err)
	}
	if err := a.add(0, []byte("two"), false); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatalf("conflicting duplicate: %v", err)
	}
	if err := a.add(-1, nil, false); err == nil {
		t.Fatal("negative sequence number accepted")
	}
	if err := a.add(maxProfileChunks, nil, false); err == nil {
		t.Fatal("huge sequence number accepted")
	}
	if err := a.add(1, make([]byte, profileChunkMax+1), false); err == nil {
		t.Fatal("oversized chunk accepted")
	}
	if err := a.add(2, []byte("x"), true); err != nil {
		t.Fatal(err)
	}
	if err := a.add(3, []byte("x"), false); err == nil || !strings.Contains(err.Error(), "past the last") {
		t.Fatalf("chunk after last: %v", err)
	}
	if err := a.add(1, []byte("x"), true); err == nil {
		t.Fatal("a second, different last chunk was accepted")
	}
	b := newProfileAssembler(1 << 20)
	_ = b.add(5, []byte("x"), false)
	if err := b.add(2, []byte("x"), true); err == nil {
		t.Fatal("last chunk below an existing chunk accepted")
	}
}

func TestAssemblerTruncated(t *testing.T) {
	a := newProfileAssembler(1 << 20)
	_ = a.add(0, []byte("a"), false)
	_ = a.add(2, []byte("c"), true) // chunk 1 is missing
	if a.complete() {
		t.Fatal("complete with a gap")
	}
	if _, err := a.bytes(); err == nil || !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "missing chunk 1") {
		t.Fatalf("gap: %v", err)
	}
	b := newProfileAssembler(1 << 20)
	_ = b.add(0, []byte("a"), false)
	if _, err := b.bytes(); err == nil || !strings.Contains(err.Error(), "last chunk never arrived") {
		t.Fatalf("no last chunk: %v", err)
	}
}

func TestAssemblerSizeCap(t *testing.T) {
	a := newProfileAssembler(300)
	for i := 0; i < 3; i++ {
		if err := a.add(i, make([]byte, 100), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.add(3, []byte("x"), true); err == nil || !strings.Contains(err.Error(), "larger than the limit") {
		t.Fatalf("over the cap: %v", err)
	}
	// the real limit is 64 MB
	if MaxProfileBytes != 64<<20 {
		t.Fatalf("limit = %d", MaxProfileBytes)
	}
}

// ---- the handler on a connection ----

func chunkMsg(id string, seq int, data []byte, last bool) []byte {
	b, _ := json.Marshal(map[string]any{"type": "profile_chunk", "id": id, "seq": seq,
		"data": base64.StdEncoding.EncodeToString(data), "last": last})
	return b
}

func TestChunkHandlerFinishesTheJob(t *testing.T) {
	c := &sdkConn{}
	j := &profileJob{id: "p1", asm: newProfileAssembler(1 << 20), done: make(chan struct{})}
	c.prof = j
	if err := c.onProfileChunk(chunkMsg("p1", 1, []byte("world"), true)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-j.done:
		t.Fatal("finished with a missing chunk")
	default:
	}
	_ = c.onProfileChunk(chunkMsg("other", 0, []byte("zzz"), false)) // another capture: ignored
	_ = c.onProfileChunk(chunkMsg("p1", 0, []byte("hello "), false))
	<-j.done
	if j.err != nil || string(j.data) != "hello world" {
		t.Fatalf("result %q %v", j.data, j.err)
	}
	_ = c.onProfileChunk(chunkMsg("p1", 0, []byte("late"), false)) // after the end: ignored, no panic

	if err := c.onProfileChunk([]byte(`{"type":"profile_chunk","id":"p1","seq":0,"data":"!!"}`)); err == nil {
		t.Fatal("bad base64 accepted")
	}
	// an over-cap profile ends the job with an error
	j2 := &profileJob{id: "p2", asm: newProfileAssembler(8), done: make(chan struct{})}
	c.prof = j2
	_ = c.onProfileChunk(chunkMsg("p2", 0, []byte("0123456789"), false))
	<-j2.done
	if j2.err == nil || !strings.Contains(j2.err.Error(), "larger than the limit") {
		t.Fatalf("cap: %v", j2.err)
	}
	// profile_error from the app
	j3 := &profileJob{id: "p3", asm: newProfileAssembler(8), done: make(chan struct{})}
	c.prof = j3
	_ = c.onProfileError([]byte(`{"type":"profile_error","id":"p3","message":"cpu profiling is already in use"}`))
	<-j3.done
	if j3.err == nil || !strings.Contains(j3.err.Error(), "already in use") {
		t.Fatalf("app error: %v", j3.err)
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
