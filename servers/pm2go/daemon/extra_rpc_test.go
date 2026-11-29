//go:build !windows

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestParseSignalAllowList(t *testing.T) {
	cases := []struct {
		in   string
		want syscall.Signal
		name string
		bad  bool
	}{
		{"HUP", syscall.SIGHUP, "SIGHUP", false},
		{"sighup", syscall.SIGHUP, "SIGHUP", false},
		{"SIGUSR1", syscall.SIGUSR1, "SIGUSR1", false},
		{"usr2", syscall.SIGUSR2, "SIGUSR2", false},
		{"TERM", syscall.SIGTERM, "SIGTERM", false},
		{"KILL", syscall.SIGKILL, "SIGKILL", false},
		{"CONT", syscall.SIGCONT, "SIGCONT", false},
		{"STOP", syscall.SIGSTOP, "SIGSTOP", false},
		{"WINCH", syscall.SIGWINCH, "SIGWINCH", false},
		{"1", 1, "SIGHUP", false},
		{"15", syscall.SIGTERM, "SIGTERM", false},
		{"31", 31, "", false},
		{"0", 0, "", true},
		{"-1", 0, "", true},
		{"32", 0, "", true},
		{"SIGSEGV", 0, "", true},
		{"BOGUS", 0, "", true},
		{"", 0, "", true},
		{"SIG", 0, "", true},
	}
	for _, c := range cases {
		got, name, err := ParseSignal(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("%q: want error, got %v", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want || (c.name != "" && name != c.name) {
			t.Errorf("%q: got %v %q %v, want %v %q", c.in, got, name, err, c.want, c.name)
		}
	}
}

func TestRenderEnvMasksAndSorts(t *testing.T) {
	env := []string{"B=2", "API_TOKEN=abc", "A=1", "B=3", "db_password=pw", "NOVALUE", "MY_KEY=k", "SECRET_X=s"}
	got := renderEnv(env, false)
	want := "A=1,API_TOKEN=********,B=3,MY_KEY=********,SECRET_X=********,db_password=********"
	if strings.Join(got, ",") != want {
		t.Fatalf("masked: %v", got)
	}
	got = renderEnv(env, true)
	if !strings.Contains(strings.Join(got, ","), "API_TOKEN=abc") || !strings.Contains(strings.Join(got, ","), "db_password=pw") {
		t.Fatalf("shown: %v", got)
	}
}

func TestResetZeroesCounters(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "crash", "exit 3")
	cfg.MaxRestarts = 3
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, "crash", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored && i.Unstable == 3 })
	infos, err := m.Reset("crash")
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Restarts != 0 || infos[0].Unstable != 0 {
		t.Fatalf("after reset: %+v", infos)
	}
	if i, _ := m.Describe("crash"); i[0].Restarts != 0 || i[0].Unstable != 0 {
		t.Fatalf("describe after reset: %+v", i[0])
	}
	if _, err := m.Reset("ghost"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown target: %v", err)
	}
	if infos, err := m.Reset("all"); err != nil || len(infos) != 1 {
		t.Fatalf("all: %v %v", infos, err)
	}
}

func TestSignalDeliveredToProcessOnly(t *testing.T) {
	m := testManager(t)
	dir := t.TempDir()
	hit := filepath.Join(dir, "hit")
	// the trap runs in the shell; the sleep children never see the signal
	cfg := shell(t, "trap", `trap 'echo usr1 >> `+hit+`' USR1; echo ready; while :; do sleep 0.05; done`)
	cfg.Namespace = "grp"
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	other := shell(t, "idle", "sleep 300")
	other.Namespace = "grp"
	if _, err := m.Start(common.StartParams{Config: other}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "trap", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline && i.PID > 0 })
	waitFor(t, m, "idle", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	// wait until the trap is installed: the shell prints ready after the trap line
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(i.OutLog); strings.Contains(string(b), "ready") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the app never printed ready")
		}
	}
	res, err := m.Signal("trap", "SIGUSR1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || !res[0].Sent || res[0].PID != i.PID || res[0].Signal != "SIGUSR1" {
		t.Fatalf("result: %+v (pid %d)", res, i.PID)
	}
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(hit); strings.Contains(string(b), "usr1") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the signal never arrived")
		}
	}
	// a namespace reaches every running member
	res, err = m.Signal("grp", "CONT")
	if err != nil || len(res) != 2 || !res[0].Sent || !res[1].Sent {
		t.Fatalf("namespace: %+v %v", res, err)
	}
	// errors
	if _, err := m.Signal("trap", "0"); err == nil {
		t.Error("signal 0 must be refused")
	}
	if _, err := m.Signal("trap", "SEGV"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("unknown signal: %v", err)
	}
	if _, err := m.Signal("ghost", "HUP"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("unknown target: %v", err)
	}
	if _, err := m.Stop("trap"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Signal("trap", "HUP"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped process: %v", err)
	}
	// "all" skips the stopped one and signals the running one
	res, err = m.Signal("all", "CONT")
	if err != nil || len(res) != 2 {
		t.Fatalf("all: %+v %v", res, err)
	}
	var sent, skipped int
	for _, r := range res {
		if r.Sent {
			sent++
		} else if r.Skipped == "not running" {
			skipped++
		}
	}
	if sent != 1 || skipped != 1 {
		t.Fatalf("all: %+v", res)
	}
}

func TestEnvMergesAndMasks(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "envapp", "sleep 300")
	cfg.Namespace = "ns"
	cfg.Env = map[string]string{"DB_PASSWORD": "hunter2", "PLAIN": "yes", "OVERRIDE": "cfg"}
	cli := []string{"PATH=" + os.Getenv("PATH"), "API_TOKEN=tok", "OVERRIDE=cli"}
	if _, err := m.Start(common.StartParams{Config: cfg, CLIEnv: cli}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Env("envapp", false)
	if err != nil || len(res) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	all := strings.Join(res[0].Env, "\n")
	for _, w := range []string{"DB_PASSWORD=********", "API_TOKEN=********", "PLAIN=yes", "OVERRIDE=cfg", "PMGO_NAME=envapp", "PMGO_ID=0", "PMGO_INSTANCE_ID=0", "PMGO_NAMESPACE=ns"} {
		if !strings.Contains(all, w) {
			t.Errorf("missing %q in\n%s", w, all)
		}
	}
	if strings.Contains(all, "hunter2") || strings.Contains(all, "API_TOKEN=tok") {
		t.Errorf("secret leaked:\n%s", all)
	}
	res, _ = m.Env("ns", true)
	if all = strings.Join(res[0].Env, "\n"); !strings.Contains(all, "DB_PASSWORD=hunter2") || !strings.Contains(all, "API_TOKEN=tok") {
		t.Errorf("show secrets:\n%s", all)
	}
	if _, err := m.Env("ghost", false); err == nil {
		t.Error("unknown target")
	}
}
