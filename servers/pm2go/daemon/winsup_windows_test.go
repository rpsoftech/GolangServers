//go:build windows

package daemon

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Real Windows supervision tests (run in the Windows CI job). The processes
// they supervise are this test binary started again in a helper mode, so they
// need no sleep, sh or other tool in PATH (docs/knowledge-base/lessons.md).

const helperEnv = "PMGO_WINHELPER"

func TestMain(m *testing.M) {
	runScriptApp()
	runSessionHelper()
	if mode := os.Getenv(helperEnv); mode != "" {
		runWinHelper(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runWinHelper is the body of a supervised test process. PMGO_WINHELPER_FILE is
// the base path for its marker files.
func runWinHelper(mode string) {
	base := os.Getenv("PMGO_WINHELPER_FILE")
	mark := func(suffix, text string) { _ = os.WriteFile(base+suffix, []byte(text), 0o644) }
	switch mode {
	case "sleep":
		time.Sleep(time.Hour) // select {} would end with a deadlock error

	case "marker": // records its pid and ends (a restarted daemon in the OTA tests)
		mark(".started", strconv.Itoa(os.Getpid()))

	case "tree": // ignores Ctrl+Break and starts a grandchild in its own process group
		ch := make(chan os.Signal, 4)
		signal.Notify(ch, os.Interrupt)
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), helperEnv+"=sleep")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
		if err := cmd.Start(); err != nil {
			os.Exit(9)
		}
		mark(".grandchild", strconv.Itoa(cmd.Process.Pid))
		mark(".up", "up")
		for range ch {
		}
	case "graceful": // exits cleanly on Ctrl+Break and says so
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt)
		mark(".up", "up")
		<-ch
		mark(".graceful", "yes")
		os.Exit(0)
	case "ignore": // never stops by itself
		ch := make(chan os.Signal, 4)
		signal.Notify(ch, os.Interrupt)
		mark(".up", "up")
		for range ch {
		}
	case "exit":
		n, _ := strconv.ParseUint(os.Getenv("PMGO_WINHELPER_CODE"), 10, 32)
		os.Exit(int(n))
	case "ctrlbreak":
		pid, _ := strconv.Atoi(os.Args[2])
		if err := RunCtrlBreak(pid); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func winManager(t *testing.T) *Manager {
	t.Helper()
	t.Setenv("PMGO_HOME", t.TempDir())
	m := NewManager()
	t.Cleanup(func() { m.StopAll(); _, _ = m.Delete("all") }) // delete closes the log files, so the temp dir can go
	return m
}

func winExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func winCfg(t *testing.T, name, mode string, env map[string]string) (common.AppConfig, string) {
	t.Helper()
	base := filepath.Join(t.TempDir(), name)
	autorestart := false
	e := map[string]string{helperEnv: mode, "PMGO_WINHELPER_FILE": base}
	for k, v := range env {
		e[k] = v
	}
	return common.AppConfig{Name: name, Script: winExe(t), Cwd: t.TempDir(), Env: e,
		Autorestart: &autorestart, KillTimeoutMs: 3000}, base
}

func winEventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(90 * time.Second) // CI runners are slow
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func winInfo(t *testing.T, m *Manager, name string) common.ProcessInfo {
	t.Helper()
	infos, err := m.Describe(name)
	if err != nil || len(infos) == 0 {
		t.Fatalf("describe %s: %v", name, err)
	}
	return infos[0]
}

func winWait(t *testing.T, m *Manager, name string, pred func(common.ProcessInfo) bool) common.ProcessInfo {
	t.Helper()
	var last common.ProcessInfo
	winEventually(t, name+" state", func() bool { last = winInfo(t, m, name); return pred(last) })
	return last
}

type winSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *winSink) add(l string) { s.mu.Lock(); s.lines = append(s.lines, l); s.mu.Unlock() }
func (s *winSink) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.lines...)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func readPID(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("pid file %q: %v", b, err)
	}
	return n
}

// useTestCtrlBreak makes the graceful stop run the test binary as the helper.
func useTestCtrlBreak(t *testing.T) {
	old := ctrlBreakHelper
	t.Cleanup(func() { ctrlBreakHelper = old })
	ctrlBreakHelper = func(ctx context.Context, pid int) *exec.Cmd {
		cmd := exec.CommandContext(ctx, winExe(t), "x", strconv.Itoa(pid))
		cmd.Env = append(os.Environ(), helperEnv+"=ctrlbreak")
		return cmd
	}
}

func TestWinStopForcesWholeTreeAfterKillTimeout(t *testing.T) {
	useTestCtrlBreak(t)
	m := winManager(t)
	cfg, base := winCfg(t, "tree", "tree", nil)
	cfg.KillTimeoutMs = 1500
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "helper up", func() bool { return fileExists(base + ".up") })
	info := winWait(t, m, "tree", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	grand := readPID(t, base+".grandchild")
	if !processAlive(grand) || !processAlive(info.PID) {
		t.Fatalf("tree not running: main %d grandchild %d", info.PID, grand)
	}
	if _, err := m.Stop("tree"); err != nil {
		t.Fatal(err)
	}
	if processAlive(info.PID) {
		t.Fatal("main process survived stop")
	}
	winEventually(t, "grandchild ended with the job", func() bool { return !processAlive(grand) })
	if got := winInfo(t, m, "tree").Status; got != common.StatusStopped {
		t.Fatalf("status %s, want stopped", got)
	}
}

func TestWinGracefulStopLetsTheAppExitItself(t *testing.T) {
	useTestCtrlBreak(t)
	m := winManager(t)
	cfg, base := winCfg(t, "grace", "graceful", nil)
	cfg.KillTimeoutMs = 60000 // a graceful stop must not need the timeout
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "helper up", func() bool { return fileExists(base + ".up") })
	winWait(t, m, "grace", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	start := time.Now()
	if _, err := m.Stop("grace"); err != nil {
		t.Fatal(err)
	}
	if !fileExists(base + ".graceful") {
		t.Fatal("the app did not receive CTRL_BREAK_EVENT and exit by itself")
	}
	if time.Since(start) > 50*time.Second {
		t.Fatalf("graceful stop took %v, it waited for the kill timeout", time.Since(start))
	}
	info := winInfo(t, m, "grace")
	if info.Status != common.StatusStopped || info.ExitCode == nil || *info.ExitCode != 0 {
		t.Fatalf("after stop: status %s exit %v, want stopped with exit 0", info.Status, info.ExitCode)
	}
}

// The real hidden command (`pm2go __ctrlbreak <pid>`) is the one the service uses.
func TestWinGracefulStopWithTheRealHelperCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("builds pm2go")
	}
	exe := filepath.Join(t.TempDir(), "pm2go.exe")
	if out, err := exec.Command("go", "build", "-o", exe, "..").CombinedOutput(); err != nil {
		t.Fatalf("build pm2go: %v\n%s", err, out)
	}
	old := ctrlBreakHelper
	t.Cleanup(func() { ctrlBreakHelper = old })
	ctrlBreakHelper = func(ctx context.Context, pid int) *exec.Cmd {
		return exec.CommandContext(ctx, exe, CtrlBreakCommand, strconv.Itoa(pid))
	}
	m := winManager(t)
	cfg, base := winCfg(t, "real", "graceful", nil)
	cfg.KillTimeoutMs = 60000
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "helper up", func() bool { return fileExists(base + ".up") })
	winWait(t, m, "real", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if _, err := m.Stop("real"); err != nil {
		t.Fatal(err)
	}
	if !fileExists(base + ".graceful") {
		t.Fatal("pm2go __ctrlbreak did not reach the app")
	}
}

func TestWinJobClosedEndsTheTreeAndReleaseKeepsIt(t *testing.T) {
	for _, release := range []bool{false, true} {
		t.Run(fmt.Sprintf("release=%v", release), func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "job")
			cmd := exec.Command(winExe(t))
			cmd.Env = append(os.Environ(), helperEnv+"=tree", "PMGO_WINHELPER_FILE="+base)
			setProcAttr(cmd)
			if err := startCmd(cmd); err != nil {
				t.Fatal(err)
			}
			pid := cmd.Process.Pid
			go cmd.Wait()
			defer killTree(pid)
			winEventually(t, "tree up", func() bool { return fileExists(base + ".up") })
			grand := readPID(t, base+".grandchild")
			if got := jobMembers(pid); !slices.Contains(got, pid) || !slices.Contains(got, grand) {
				t.Fatalf("job members %v, want %d and %d", got, pid, grand)
			}
			if release {
				releaseJobs() // what a clean daemon exit does
			}
			forgetJob(pid) // the daemon's job handle closes: what a daemon crash does
			if release {
				time.Sleep(500 * time.Millisecond)
				if !processAlive(pid) || !processAlive(grand) {
					t.Fatal("released processes must survive the daemon")
				}
				killTree(pid) // no job any more: the parent walk must find the grandchild
				winEventually(t, "walk ended the tree", func() bool { return !processAlive(grand) && !processAlive(pid) })
				return
			}
			winEventually(t, "job close ended the tree", func() bool { return !processAlive(grand) && !processAlive(pid) })
		})
	}
}

func TestWinExitCodesAreNamedAndPolicyApplies(t *testing.T) {
	m := winManager(t)
	cfg, _ := winCfg(t, "crash", "exit", map[string]string{"PMGO_WINHELPER_CODE": "3221225477"})
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	info := winWait(t, m, "crash", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if info.ExitCode == nil || info.ExitSignal != "0xC0000005 (access violation)" {
		t.Fatalf("exit = %v %q, want 0xC0000005 (access violation)", info.ExitCode, info.ExitSignal)
	}

	// max_restarts and restart delay: the app keeps failing and ends errored
	yes := true
	cfg2, _ := winCfg(t, "loop", "exit", map[string]string{"PMGO_WINHELPER_CODE": "1"})
	cfg2.Autorestart, cfg2.MaxRestarts, cfg2.RestartDelayMs = &yes, 3, 20
	if _, err := m.Start(common.StartParams{Config: cfg2}); err != nil {
		t.Fatal(err)
	}
	info = winWait(t, m, "loop", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if info.Restarts < 1 || info.Unstable < 3 {
		t.Fatalf("restarts=%d unstable=%d, want a restart loop that gave up", info.Restarts, info.Unstable)
	}

	// stop_exit_codes: this exit code means "done, do not restart"
	cfg3, _ := winCfg(t, "done", "exit", map[string]string{"PMGO_WINHELPER_CODE": "7"})
	cfg3.Autorestart, cfg3.StopExitCodes = &yes, []int{7}
	if _, err := m.Start(common.StartParams{Config: cfg3}); err != nil {
		t.Fatal(err)
	}
	winWait(t, m, "done", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped })
}

func TestWinRestartAndReloadReplaceTheProcess(t *testing.T) {
	useTestCtrlBreak(t)
	m := winManager(t)
	cfg, base := winCfg(t, "swap", "graceful", nil)
	cfg.MinUptimeMs = 300
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "up", func() bool { return fileExists(base + ".up") })
	first := winWait(t, m, "swap", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline }).PID
	if _, err := m.Restart("swap"); err != nil {
		t.Fatal(err)
	}
	second := winWait(t, m, "swap", func(i common.ProcessInfo) bool {
		return i.Status == common.StatusOnline && i.PID != first && i.PID != 0
	}).PID
	winEventually(t, "first process ended", func() bool { return !processAlive(first) })
	if _, err := m.Reload("swap"); err != nil {
		t.Fatal(err)
	}
	third := winWait(t, m, "swap", func(i common.ProcessInfo) bool {
		return i.Status == common.StatusOnline && i.PID != second && i.PID != 0
	}).PID
	winEventually(t, "second process ended", func() bool { return !processAlive(second) })
	if !processAlive(third) {
		t.Fatal("reloaded process is not running")
	}
}

func TestWinAdoptionKeepsTheProcessAndStillStopsTheTree(t *testing.T) {
	useTestCtrlBreak(t)
	t.Setenv("PMGO_HOME", t.TempDir())
	old := NewManager() // its tailers still hold the log files until the cleanup
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	old.EnableState(ctx)
	cfg, base := winCfg(t, "adopt", "tree", nil)
	cfg.KillTimeoutMs = 1500
	if _, err := old.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "up", func() bool { return fileExists(base + ".up") })
	before := winWait(t, old, "adopt", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	grand := readPID(t, base+".grandchild")

	// what a clean daemon exit does: keep the applications, write the state
	releaseJobs()
	old.persistNow()
	cancel() // the old daemon stops writing; its state file stays for the next one

	nm := NewManager()
	t.Cleanup(func() { nm.StopAll(); _, _ = nm.Delete("all"); _, _ = old.Delete("all") })
	if n := nm.Adopt(); n != 1 {
		t.Fatalf("adopted %d processes, want 1", n)
	}
	after := winWait(t, nm, "adopt", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if after.PID != before.PID || !processAlive(before.PID) || !processAlive(grand) {
		t.Fatalf("adoption restarted the app: pid %d -> %d", before.PID, after.PID)
	}
	if _, err := nm.Stop("adopt"); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "adopted tree stopped", func() bool { return !processAlive(before.PID) && !processAlive(grand) })
}

func TestWinProcessIdentityByPidAndCreationTime(t *testing.T) {
	cmd := exec.Command(winExe(t))
	cmd.Env = append(os.Environ(), helperEnv+"=sleep")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	defer func() { _ = cmd.Process.Kill(); <-done }()

	st, err := procStartTime(pid)
	if err != nil || st == "" {
		t.Fatalf("start time: %q %v", st, err)
	}
	if again, _ := procStartTime(pid); again != st {
		t.Fatalf("start time changed: %s then %s", st, again)
	}
	cl, err := procCmdline(pid)
	if err != nil || !strings.Contains(strings.ToLower(cl), strings.ToLower(filepath.Base(winExe(t)))) {
		t.Fatalf("command line %q: %v", cl, err)
	}
	if !processAlive(pid) {
		t.Fatal("running process reported dead")
	}
	rec := procRecord{PID: pid, StartTime: st, Cmdline: cl}
	if why := verifyRecord(rec); why != "" {
		t.Fatalf("own process not verified: %s", why)
	}
	rec.StartTime = "1"
	if why := verifyRecord(rec); !strings.Contains(why, "reused") {
		t.Fatalf("pid with another creation time: %q, want a reused-pid verdict", why)
	}
	exited := watchExit(pid, st)
	select {
	case <-exited:
		t.Fatal("watchExit fired while the process runs")
	case <-time.After(300 * time.Millisecond):
	}
	_ = cmd.Process.Kill()
	select {
	case <-exited:
	case <-time.After(60 * time.Second):
		t.Fatal("watchExit did not fire after the process ended")
	}
	<-done
	if processAlive(pid) {
		t.Fatal("ended process reported alive")
	}
	if ch := watchExit(pid, "999"); true {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("watchExit of a pid with another creation time must close at once")
		}
	}
}

func TestWinBatchScriptWithSpacesAndNonASCIIPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Mijn Apps Sjö")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "hello wörld.bat")
	if err := os.WriteFile(script, []byte("@echo off\r\necho first=%1 second=%2\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := winManager(t)
	cfg := common.AppConfig{Name: "bat", Script: script, Args: []string{"a b", "plain"}, Cwd: dir}
	no := false
	cfg.Autorestart = &no
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	info := winWait(t, m, "bat", func(i common.ProcessInfo) bool {
		return i.Status == common.StatusStopped || i.Status == common.StatusErrored
	})
	b, _ := os.ReadFile(info.OutLog)
	if !strings.Contains(string(b), `first="a b" second=plain`) {
		t.Fatalf("batch output %q (status %s, exit %v)", b, info.Status, info.ExitCode)
	}
}

func TestWinUnsupportedOptionsAreRefusedByStart(t *testing.T) {
	m := winManager(t)
	for _, edit := range []func(*common.AppConfig){
		func(c *common.AppConfig) { c.Listen = "127.0.0.1:0" },
		func(c *common.AppConfig) { c.UID = "1000" },
		func(c *common.AppConfig) { c.MemoryLimit = "64M" },
	} {
		cfg, _ := winCfg(t, "nope", "sleep", nil)
		edit(&cfg)
		_, err := m.Start(common.StartParams{Config: cfg})
		if err == nil || !strings.Contains(err.Error(), "not supported on Windows") {
			t.Fatalf("err = %v, want a clear Windows refusal", err)
		}
	}
	if len(m.List()) != 0 {
		t.Fatal("a refused app must not be added")
	}
}

// Rotation under Windows file locking: the writer keeps its append handle open
// while the tailer copies, truncates and shifts archives.
func TestWinRotationKeepsEveryLineWhileTheWriterHoldsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.log")
	sink := &winSink{}
	tl, err := startTail(path, 100, 60, sink.add)
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0) // like the child's handle
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i := 0; i < 30; i++ {
		fmt.Fprintf(f, "rot %02d %s\n", i, strings.Repeat("y", 120))
		tl.sync()
	}
	tl.waitCompressed()
	// A scanner can delay the file system by a moment, so two writes may share one
	// rotation: the archives need not be 30, but read from the oldest to the newest
	// they must hold every line exactly once and in order.
	var all []string
	for n := 40; n >= 1; n-- {
		zf, err := os.Open(fmt.Sprintf("%s.%d.gz", path, n))
		if err != nil {
			continue
		}
		zr, err := gzip.NewReader(zf)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(zr)
		zf.Close()
		all = append(all, strings.Fields(strings.ReplaceAll(string(b), "y", " "))...)
	}
	var got []string
	for i := 0; i+1 < len(all); i += 2 {
		got = append(got, all[i]+" "+all[i+1])
	}
	for i := 0; i < 30; i++ {
		if i >= len(got) || got[i] != fmt.Sprintf("rot %02d", i) {
			t.Fatalf("archives hold %v, want rot 00 to rot 29 once each in order", got)
		}
	}
	if len(got) != 30 {
		t.Fatalf("archives hold %d lines, want 30: %v", len(got), got)
	}
	if got := sink.all(); len(got) != 30 {
		t.Fatalf("%d lines reported, want 30", len(got))
	}
}

// A scanner that holds a rotated archive for a moment must not stop rotation.
func TestWinFsRetrySurvivesASharingViolation(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "x.1.gz"), filepath.Join(dir, "x.2.gz")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, _ := windows.UTF16PtrFromString(src)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0) // no sharing at all
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(src, dst); err == nil || !isTransientFSError(err) {
		_ = windows.CloseHandle(h)
		t.Fatalf("rename of a locked file: err=%v, want a sharing violation", err)
	}
	go func() { time.Sleep(300 * time.Millisecond); _ = windows.CloseHandle(h) }()
	if err := fsRetry(func() error { return os.Rename(src, dst) }); err != nil {
		t.Fatalf("rename never succeeded: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "data" {
		t.Fatalf("content %q", b)
	}
}
