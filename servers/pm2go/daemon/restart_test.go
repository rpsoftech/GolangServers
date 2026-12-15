package daemon

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// lineSink collects log hook lines.
type lineSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *lineSink) add(l string) { s.mu.Lock(); s.lines = append(s.lines, l); s.mu.Unlock() }

func (s *lineSink) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.lines...)
}

// eventually polls f until it is true. A fast machine never waits for the
// deadline, so it is generous: callers' shorter values are raised to a minute,
// because a loaded CI runner can be many times slower than a laptop.
func eventually(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	d = max(d, 60*time.Second)
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func gone(pid int) bool { return !processAlive(pid) }

func TestLogTailRotatesByCopyTruncate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	sink := &lineSink{}
	tl, err := startTail(path, 1000, 3, sink.add)
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	// The writer plays the child: one O_APPEND descriptor that stays open.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	want := 0
	for batch := 0; batch < 12; batch++ {
		for i := 0; i < 20; i++ {
			fmt.Fprintf(f, "line %04d %s\n", want, strings.Repeat("x", 20))
			want++
		}
		tl.sync()
	}
	got := sink.all()
	if len(got) != want {
		t.Fatalf("%d lines reported, want %d", len(got), want)
	}
	for i, l := range got {
		if !strings.HasPrefix(l, fmt.Sprintf("line %04d ", i)) {
			t.Fatalf("line %d = %q", i, l)
		}
	}
	tl.waitCompressed()
	st, _ := os.Stat(path)
	if st.Size() > 1000+20*31 {
		t.Fatalf("current file is %d bytes, rotation did not truncate", st.Size())
	}
	if _, err := os.Stat(path + ".4.gz"); err == nil {
		t.Fatal("kept more than retain files")
	}
	zf, err := os.Open(path + ".1.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer zf.Close()
	zr, err := gzip.NewReader(zf)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "line ") || !strings.HasSuffix(string(b), "\n") {
		t.Fatalf("rotated content looks wrong: %.40q", b)
	}
	// The child's descriptor still works and lines keep flowing after rotation.
	fmt.Fprintln(f, "after rotation")
	tl.sync()
	if got := sink.all(); got[len(got)-1] != "after rotation" {
		t.Fatalf("last line %q", got[len(got)-1])
	}
}

func TestLogTailTruncateAndPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	sink := &lineSink{}
	tl, err := startTail(path, 0, 3, sink.add)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	defer f.Close()
	f.WriteString("one\ntw")
	tl.sync()
	f.WriteString("o\r\n")
	tl.sync()
	if err := tl.Truncate(); err != nil {
		t.Fatal(err)
	}
	f.WriteString("three\n")
	tl.sync()
	f.WriteString("tail")
	tl.Close() // reports the trailing partial line
	want := []string{"one", "two", "three", "tail"}
	if got := sink.all(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func Test10kLinesNoLossNoDuplicate(t *testing.T) {
	m := testManager(t)
	sink := &lineSink{}
	m.SetHooks(nil, func(l common.LogLine) {
		if l.Stream == "out" {
			sink.add(l.Line)
		}
	})
	if _, err := m.Start(common.StartParams{Config: shell(t, "many", "seq 1 10000; sleep 30")}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, "10000 lines", func() bool { return len(sink.all()) >= 10000 })
	time.Sleep(600 * time.Millisecond) // a duplicate would show up now
	got := sink.all()
	if len(got) != 10000 {
		t.Fatalf("%d lines, want 10000", len(got))
	}
	for i, l := range got {
		if l != fmt.Sprint(i+1) {
			t.Fatalf("line %d = %q", i, l)
		}
	}
}

func TestStateFileAtomicAndPrivate(t *testing.T) {
	m := testManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	m.EnableState(ctx)
	t.Cleanup(func() {
		// The writer can be in the middle of a write, or about to start one,
		// when the test ends, and it would recreate a temp file while the test
		// directory is removed. Stop it and switch the persistence off first.
		cancel()
		m.persistMu.Lock()
		m.stateOn.Store(false)
		m.persistMu.Unlock()
	})
	if _, err := m.Start(common.StartParams{Config: shell(t, "st", "sleep 30")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "st", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	var sf stateFile
	eventually(t, 3*time.Second, "state file with pid", func() bool {
		b, err := os.ReadFile(common.StateFile())
		if err != nil || json.Unmarshal(b, &sf) != nil {
			return false
		}
		return len(sf.Procs) == 1 && sf.Procs[0].PID > 0
	})
	r := sf.Procs[0]
	if r.StartTime == "" || r.Cmdline == "" || r.Status != common.StatusOnline || sf.Version != stateVersion {
		t.Fatalf("incomplete record: %+v", r)
	}
	if st, _ := os.Stat(common.StateFile()); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows has no mode bits
		t.Fatalf("state mode %v", st.Mode())
	}
	// The daemon rewrites the file on every change, so a temp file can exist for
	// a moment while a write is in flight. A leaked one stays: wait for none.
	var left []string
	eventually(t, 60*time.Second, "no temp files left next to the state file", func() bool {
		left, _ = filepath.Glob(common.StateFile() + ".tmp*")
		return len(left) == 0
	})
}

func TestCorruptStateStartsFresh(t *testing.T) {
	m := testManager(t)
	if err := os.WriteFile(common.StateFile(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := m.Adopt(); n != 0 || len(m.List()) != 0 {
		t.Fatalf("adopted %d from a corrupt file", n)
	}
	if _, err := os.Stat(common.StateFile() + ".corrupt"); err != nil {
		t.Fatalf("corrupt file not kept: %v", err)
	}
	if n := m.Adopt(); n != 0 { // missing file
		t.Fatal("adopted from a missing file")
	}
}

// orphan starts a process the way a dead daemon would have left it: own
// process group, stdout and stderr on the log files, nobody supervising.
func orphan(t *testing.T, name, script string) (procRecord, *exec.Cmd) {
	t.Helper()
	cfg := shell(t, name, script)
	p := newProc(nil, 0, 0, cfg, os.Environ())
	if err := os.MkdirAll(common.LogsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(p.outPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	errf, _ := os.OpenFile(p.errPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	cmd := exec.Command(cfg.Script, cfg.Args...)
	cmd.Env = append(os.Environ(), "PMGO_NAME="+name) // the script app needs it
	cmd.Stdout, cmd.Stderr = out, errf
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	out.Close()
	errf.Close()
	go cmd.Wait() // reaps it like init would
	t.Cleanup(func() { signalGroup(cmd.Process.Pid, true) })
	start, _ := procStartTime(cmd.Process.Pid)
	line := settledCmdline(cmd.Process.Pid)
	return procRecord{ID: 5, Instance: 0, Config: cfg, Env: os.Environ(), PID: cmd.Process.Pid,
		StartTime: start, Cmdline: line, Restarts: 2, Unstable: 1, CreatedAt: time.Now().UnixMilli(),
		StartedAt: time.Now().Add(-time.Minute).UnixMilli(), Status: common.StatusOnline}, cmd
}

func writeState(t *testing.T, next int, recs ...procRecord) {
	t.Helper()
	b, _ := json.Marshal(stateFile{Version: stateVersion, NextID: next, Procs: recs})
	if err := os.WriteFile(common.StateFile(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptKeepsPidCountersAndStreamsLogs(t *testing.T) {
	m := testManager(t)
	rec, _ := orphan(t, "web", `while true; do echo tick; sleep 0.1; done`)
	writeState(t, 9, rec)
	sink := &lineSink{}
	var evMu sync.Mutex
	var events []common.Event
	m.SetHooks(func(e common.Event) { evMu.Lock(); events = append(events, e); evMu.Unlock() },
		func(l common.LogLine) { sink.add(l.Line) })
	if n := m.Adopt(); n != 1 {
		t.Fatalf("adopted %d, want 1", n)
	}
	i := waitFor(t, m, "web", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if i.PID != rec.PID || i.ID != 5 || i.Restarts != 2 || i.Unstable != 1 {
		t.Fatalf("info = pid %d id %d restarts %d unstable %d", i.PID, i.ID, i.Restarts, i.Unstable)
	}
	if i.UptimeMs < 50_000 {
		t.Fatalf("uptime %dms, want the original start time", i.UptimeMs)
	}
	eventually(t, 5*time.Second, "log lines reach the hook", func() bool { return len(sink.all()) >= 3 })
	if m.nextID != 9 {
		t.Fatalf("nextID = %d, want 9", m.nextID)
	}
	evMu.Lock()
	adopted := len(events) > 0 && events[0].Type == "online" && events[0].Reason == "adopt"
	evMu.Unlock()
	if !adopted {
		t.Fatalf("events = %+v", events)
	}
	// Stop and delete still work on an adopted process.
	if _, err := m.Stop("web"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "adopted process stopped", func() bool { return gone(rec.PID) })
	if i := waitFor(t, m, "web", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped }); i.PID != 0 {
		t.Fatalf("pid after stop = %d", i.PID)
	}
}

func TestDeleteAndKillStopAdoptedProcesses(t *testing.T) {
	m := testManager(t)
	a, _ := orphan(t, "a", "sleep 60")
	b, _ := orphan(t, "b", "sleep 61")
	a.ID, b.ID = 1, 2
	writeState(t, 3, a, b)
	if n := m.Adopt(); n != 2 {
		t.Fatalf("adopted %d", n)
	}
	if _, err := m.Delete("a"); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "delete stops a", func() bool { return gone(a.PID) })
	if !processAlive(b.PID) {
		t.Fatal("delete of a stopped b")
	}
	m.StopAll() // what `pm2go kill` does
	eventually(t, 5*time.Second, "kill stops b", func() bool { return gone(b.PID) })
}

func TestAdoptedAppThatDiedWhileDaemonDownIsRestarted(t *testing.T) {
	m := testManager(t)
	rec, cmd := orphan(t, "gone", "sleep 60")
	_ = cmd.Process.Kill()
	eventually(t, 5*time.Second, "orphan dead", func() bool { return gone(rec.PID) })
	writeState(t, 6, rec)
	if n := m.Adopt(); n != 0 {
		t.Fatalf("adopted %d, want 0", n)
	}
	i := waitFor(t, m, "gone", func(i common.ProcessInfo) bool {
		return i.Status == common.StatusOnline && i.PID != 0 && i.PID != rec.PID
	})
	if i.Restarts != rec.Restarts+1 {
		t.Fatalf("restarts = %d, want %d", i.Restarts, rec.Restarts+1)
	}
}

func TestAdoptedAppThatDiedWithoutAutorestartIsErrored(t *testing.T) {
	m := testManager(t)
	rec, cmd := orphan(t, "noauto", "sleep 60")
	off := false
	rec.Config.Autorestart = &off
	_ = cmd.Process.Kill()
	eventually(t, 5*time.Second, "orphan dead", func() bool { return gone(rec.PID) })
	writeState(t, 6, rec)
	m.Adopt()
	i := waitFor(t, m, "noauto", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if i.PID != 0 {
		t.Fatalf("pid = %d", i.PID)
	}
}

func TestStoppedEntriesStayStopped(t *testing.T) {
	m := testManager(t)
	rec := procRecord{ID: 1, Config: shell(t, "off", "sleep 60"), Status: common.StatusStopped}
	writeState(t, 2, rec)
	m.Adopt()
	i := waitFor(t, m, "off", func(i common.ProcessInfo) bool { return true })
	time.Sleep(200 * time.Millisecond)
	if i.Status != common.StatusStopped || i.PID != 0 {
		t.Fatalf("info = %+v", i)
	}
}

func TestConcurrentStartReloadScaleSaveList(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "busy", "sleep 30")
	cfg.Instances = 2
	cfg.KillTimeoutMs = 500
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	run := func(f func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					f(i)
				}
			}
		}()
	}
	run(func(i int) {
		c := cfg
		c.Env = map[string]string{"N": fmt.Sprint(i)} // a config update restarts the app
		_, _ = m.Start(common.StartParams{Config: c})
	})
	run(func(int) { _, _ = m.Reload("busy") })
	run(func(i int) { _, _ = m.Scale("busy", 1+i%3) })
	run(func(int) { _, _ = m.Save() })
	run(func(int) { _ = m.List(); _, _ = m.Describe("busy") })
	run(func(int) { m.persistNow() })
	time.Sleep(1500 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestFiftyRapidRotationsLoseNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	sink := &lineSink{}
	tl, err := startTail(path, 100, 60, sink.add)
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	defer f.Close()
	for i := 0; i < 50; i++ {
		fmt.Fprintf(f, "rot %02d %s\n", i, strings.Repeat("y", 120))
		tl.sync() // each sync rotates: the file is over the limit
	}
	tl.waitCompressed()
	// .1.gz is the newest, .50.gz the oldest: every line exactly once, in order.
	// Windows may report the size of a log late, so one rotation can take two
	// lines (CI run of #234): there only the whole sequence is checked.
	var all strings.Builder
	archives := 0
	for n := 60; n >= 1; n-- {
		zf, err := os.Open(fmt.Sprintf("%s.%d.gz", path, n))
		if err != nil {
			continue
		}
		archives++
		zr, err := gzip.NewReader(zf)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(zr)
		zf.Close()
		if runtime.GOOS != "windows" {
			if want := fmt.Sprintf("rot %02d ", 50-n); !strings.HasPrefix(string(b), want) {
				t.Fatalf("archive %d starts %.12q, want %q", n, b, want)
			}
		}
		all.Write(b)
	}
	if runtime.GOOS != "windows" && archives != 50 {
		t.Fatalf("%d archives, want 50", archives)
	}
	lines := strings.Split(strings.TrimSuffix(all.String(), "\n"), "\n")
	if len(lines) != 50 {
		t.Fatalf("archives hold %d lines, want 50", len(lines))
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, fmt.Sprintf("rot %02d ", i)) {
			t.Fatalf("line %d of the archives = %.12q", i, l)
		}
	}
	if got := sink.all(); len(got) != 50 {
		t.Fatalf("%d lines reported, want 50", len(got))
	}
}

func TestDeleteRightAfterAdoptStillKillsTheProcess(t *testing.T) {
	for i := 0; i < 20; i++ {
		m := testManager(t)
		rec, _ := orphan(t, "quick", "sleep 60")
		writeState(t, 6, rec)
		if m.Adopt() != 1 {
			t.Fatal("not adopted")
		}
		if _, err := m.Delete("quick"); err != nil { // before the supervise loop may have run
			t.Fatal(err)
		}
		eventually(t, 5*time.Second, "adopted process killed", func() bool { return gone(rec.PID) })
	}
}

// Lines the child appends while a rotation copy is in progress are reported
// and archived, not lost (the catch-up passes before the truncate).
func TestRotationKeepsLinesAppendedDuringTheCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	sink := &lineSink{}
	tl, err := startTail(path, 200, 3, sink.add)
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	extra := 0
	old := rotateAfterCopy
	rotateAfterCopy = func() { // the child writes inside the copy window, twice
		for round := 0; round < 2; round++ {
			for i := 0; i < 3; i++ {
				fmt.Fprintf(f, "late %d\n", extra)
				extra++
			}
		}
	}
	defer func() { rotateAfterCopy = old }()

	for i := 0; i < 10; i++ { // 10 lines of 30 bytes: over the 200 byte limit
		fmt.Fprintf(f, "line %02d %s\n", i, strings.Repeat("y", 20))
	}
	tl.sync()
	rotateAfterCopy = old
	tl.waitCompressed()

	got := sink.all()
	if len(got) != 10+extra {
		t.Fatalf("%d lines reported, want %d (10 regular + %d appended during the copy): %v", len(got), 10+extra, extra, got)
	}
	// every line is in the archive too, in order
	zf, err := os.Open(path + ".1.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer zf.Close()
	zr, err := gzip.NewReader(zf)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(zr)
	if n := strings.Count(string(b), "\n"); n != 10+extra {
		t.Fatalf("archive holds %d lines, want %d", n, 10+extra)
	}
	if !strings.Contains(string(b), "late 0\n") || !strings.Contains(string(b), fmt.Sprintf("late %d\n", extra-1)) {
		t.Fatalf("archive misses the late lines: %q", b)
	}
	if st, _ := os.Stat(path); st.Size() != 0 {
		t.Fatalf("log not truncated, %d bytes left", st.Size())
	}
}
