//go:build !windows

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestChildKeepsWritingWithoutDaemonPipe(t *testing.T) {
	// The child's stdout is the log file itself, not a pipe of the daemon.
	m := testManager(t)
	if _, err := m.Start(common.StartParams{Config: shell(t, "fd", "ls -l /dev/fd/1 > $0.fd 2>&1; sleep 30")}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "fd", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	_ = i
	fi, err := os.Lstat(filepath.Join(common.LogsDir(), "fd-out.log"))
	if err != nil || fi.Mode()&os.ModeNamedPipe != 0 {
		t.Fatalf("log is not a regular file: %v %v", fi, err)
	}
}

func TestPIDReuseIsNeverAdoptedOrKilled(t *testing.T) {
	// An unrelated program that happens to own the recorded pid.
	other := exec.Command("sleep", "60")
	setProcAttr(other)
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	go other.Wait()
	t.Cleanup(func() { signalGroup(other.Process.Pid, true) })
	realStart, _ := procStartTime(other.Process.Pid)
	realCmd, _ := procCmdline(other.Process.Pid)

	for name, tc := range map[string]struct{ start, cmdline string }{
		"other start time": {"1", realCmd},
		"other cmdline":    {realStart, "sh -c something else"},
	} {
		t.Run(name, func(t *testing.T) {
			m := testManager(t)
			rec := procRecord{ID: 1, Config: shell(t, "victim", "sleep 61"), PID: other.Process.Pid,
				StartTime: tc.start, Cmdline: tc.cmdline, Status: common.StatusOnline, Restarts: 4}
			writeState(t, 2, rec)
			if n := m.Adopt(); n != 0 {
				t.Fatalf("adopted %d, want 0", n)
			}
			i := waitFor(t, m, "victim", func(i common.ProcessInfo) bool {
				return i.Status == common.StatusOnline && i.PID != 0
			})
			if i.PID == other.Process.Pid {
				t.Fatal("supervising the unrelated pid")
			}
			if i.Restarts != 5 {
				t.Fatalf("restarts = %d, want 5", i.Restarts)
			}
			m.StopAll()
			if _, err := m.Delete("victim"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
			if !processAlive(other.Process.Pid) {
				t.Fatal("the unrelated process was killed")
			}
		})
	}
}

func TestDaemonKilledAndRestartedKeepsProcesses(t *testing.T) {
	home, err := os.MkdirTemp("", "pg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("PMGO_HOME", home)
	d1 := startDaemon(t, home)
	names := []string{"a", "b", "c"}
	for _, n := range names {
		cfg := shell(t, n, `while true; do echo $PMGO_NAME tick; sleep 0.1; done`)
		cfg.KillTimeoutMs = 2000
		if err := d1.call(common.MethodStart, common.StartParams{Config: cfg}, nil); err != nil {
			t.Fatal(err)
		}
	}
	before := d1.waitOnline(t, names...)
	t.Cleanup(func() { // never leave apps behind
		for _, i := range before {
			signalGroup(i.PID, true)
		}
		var cur []common.ProcessInfo
		if err := (&testDaemon{home: home}).call(common.MethodList, nil, &cur); err == nil {
			for _, i := range cur {
				signalGroup(i.PID, true)
			}
		}
	})

	waitStateHasPIDs(t, before)
	// 1. kill -9 the daemon: the apps keep running and keep logging.
	logA := before["a"].OutLog
	d1.sigkill(t)
	size := fileSize(logA)
	for _, i := range before {
		if !processAlive(i.PID) {
			t.Fatalf("%s died with the daemon", i.Name)
		}
	}
	eventually(t, 5*time.Second, "log grows while the daemon is down", func() bool { return fileSize(logA) > size })

	// 2. a new daemon adopts the same pids with the same counters.
	d2 := startDaemon(t, home)
	after := d2.waitOnline(t, names...)
	for _, n := range names {
		if after[n].PID != before[n].PID || after[n].Restarts != 0 || after[n].ID != before[n].ID {
			t.Fatalf("%s: before pid %d id %d, after pid %d id %d restarts %d\n%s", n,
				before[n].PID, before[n].ID, after[n].PID, after[n].ID, after[n].Restarts, d2.dump(t))
		}
	}

	// 3. an adopted app that crashes is restarted by the new daemon.
	_ = syscall.Kill(-after["b"].PID, syscall.SIGKILL)
	cur := map[string]common.ProcessInfo{}
	eventually(t, 10*time.Second, "b restarted by the adopting daemon", func() bool {
		cur = d2.list(t)
		return cur["b"].Status == common.StatusOnline && cur["b"].PID != after["b"].PID && cur["b"].PID != 0
	})
	if cur["b"].Restarts != 1 {
		t.Fatalf("b restarts = %d, want 1", cur["b"].Restarts)
	}

	// 4. an app that exits while the daemon is down is restarted per policy.
	waitStateHasPIDs(t, cur)
	d2.sigkill(t)
	_ = syscall.Kill(-cur["c"].PID, syscall.SIGKILL)
	eventually(t, 5*time.Second, "c dead", func() bool { return gone(cur["c"].PID) })
	d3 := startDaemon(t, home)
	fin := d3.waitOnline(t, names...)
	if fin["a"].PID != before["a"].PID || fin["b"].PID != cur["b"].PID {
		t.Fatalf("a or b changed pid: %+v", fin)
	}
	if fin["c"].PID == cur["c"].PID || fin["c"].Restarts != 1 {
		t.Fatalf("c pid %d restarts %d, want a new pid and 1 restart", fin["c"].PID, fin["c"].Restarts)
	}

	// 5. delete and kill still stop adopted processes.
	waitStateHasPIDs(t, fin)
	d3.sigkill(t)
	d4 := startDaemon(t, home)
	d4.waitOnline(t, names...)
	if err := d4.call(common.MethodDelete, common.TargetParams{Target: "a"}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "a stopped by delete", func() bool { return gone(fin["a"].PID) })
	if err := d4.call(common.MethodKill, nil, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "kill stops b and c", func() bool {
		return gone(fin["b"].PID) && gone(fin["c"].PID)
	})
	eventually(t, 5*time.Second, "state file removed by kill", func() bool {
		_, err := os.Stat(common.StateFile())
		return os.IsNotExist(err)
	})
}

func TestSIGTERMLeavesApplicationsRunning(t *testing.T) {
	home, err := os.MkdirTemp("", "pg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("PMGO_HOME", home)
	d := startDaemon(t, home)
	if err := d.call(common.MethodStart, common.StartParams{Config: shell(t, "keep", "sleep 60")}, nil); err != nil {
		t.Fatal(err)
	}
	pid := d.waitOnline(t, "keep")["keep"].PID
	t.Cleanup(func() { signalGroup(pid, true) })
	if err := d.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "daemon exit", func() bool { return d.call("ping", nil, nil) != nil })
	time.Sleep(300 * time.Millisecond)
	if !processAlive(pid) {
		t.Fatal("SIGTERM to the daemon stopped the application")
	}
	b, err := os.ReadFile(common.StateFile())
	if err != nil || !strings.Contains(string(b), fmt.Sprintf(`"pid": %d`, pid)) {
		t.Fatalf("state after SIGTERM: %v %s", err, b)
	}
}

func TestRotationFailureKeepsLogging(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	sink := &lineSink{}
	tl, err := startTail(path, 50, 3, sink.add)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tl.Close)
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	defer f.Close()
	// Rotation cannot create its copy: the directory is read-only.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	fmt.Fprintln(f, strings.Repeat("z", 80))
	tl.sync()
	if _, err := fmt.Fprintln(f, "still writing"); err != nil {
		t.Fatalf("child write failed after a rotation error: %v", err)
	}
	tl.sync()
	got := sink.all()
	if len(got) != 2 || got[1] != "still writing" {
		t.Fatalf("lines = %q", got)
	}
}

// --- real daemon processes -------------------------------------------------

type testDaemon struct {
	home   string
	cmd    *exec.Cmd
	exited chan struct{}
}

func startDaemon(t *testing.T, home string) *testDaemon {
	t.Helper()
	logf, err := os.OpenFile(filepath.Join(home, "daemon.out"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "PMGO_HOME="+home, "PMGO_TEST_DAEMON=1")
	cmd.Stdout, cmd.Stderr = logf, logf
	setProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	logf.Close()
	d := &testDaemon{home: home, cmd: cmd, exited: make(chan struct{})}
	go func() { cmd.Wait(); close(d.exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-d.exited })
	eventually(t, 10*time.Second, "daemon socket", func() bool {
		var out map[string]int
		return d.call("ping", nil, &out) == nil
	})
	return d
}

func (d *testDaemon) call(method string, params, out any) error {
	c, err := net.DialTimeout("unix", filepath.Join(d.home, "rpc.sock"), time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	req := common.Request{Method: method}
	if params != nil {
		req.Params, _ = json.Marshal(params)
	}
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return err
	}
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return err
	}
	var resp common.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Error)
	}
	if out != nil {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

func (d *testDaemon) list(t *testing.T) map[string]common.ProcessInfo {
	t.Helper()
	var infos []common.ProcessInfo
	if err := d.call(common.MethodList, nil, &infos); err != nil {
		t.Fatal(err)
	}
	out := map[string]common.ProcessInfo{}
	for _, i := range infos {
		out[i.Name] = i
	}
	return out
}

func (d *testDaemon) waitOnline(t *testing.T, names ...string) map[string]common.ProcessInfo {
	t.Helper()
	var cur map[string]common.ProcessInfo
	defer func() {
		if t.Failed() {
			t.Log(d.dump(t))
		}
	}()
	eventually(t, 10*time.Second, "apps online", func() bool {
		cur = d.list(t)
		for _, n := range names {
			if cur[n].Status != common.StatusOnline || cur[n].PID == 0 {
				return false
			}
		}
		return true
	})
	return cur
}

// waitStateHasPIDs waits until the state file records the given pids; the file
// is written right after a spawn, so a test that kills the daemon at once
// would otherwise race the writer.
func waitStateHasPIDs(t *testing.T, infos map[string]common.ProcessInfo) {
	t.Helper()
	eventually(t, 5*time.Second, "state file records the pids", func() bool {
		b, _ := os.ReadFile(common.StateFile())
		for _, i := range infos {
			if !strings.Contains(string(b), fmt.Sprintf(`"pid": %d,`, i.PID)) {
				return false
			}
		}
		return true
	})
}

func (d *testDaemon) dump(t *testing.T) string {
	b, _ := os.ReadFile(filepath.Join(d.home, "daemon.out"))
	return fmt.Sprintf("%v\n%s", d.list(t), b)
}

func (d *testDaemon) sigkill(t *testing.T) {
	t.Helper()
	_ = d.cmd.Process.Signal(syscall.SIGKILL)
	select {
	case <-d.exited:
	case <-time.After(60 * time.Second):
		t.Fatal("daemon did not die")
	}
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return st.Size()
}

// Unix only for now: on Windows a log file stayed locked 30 s after the test (#234 follow-up).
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
