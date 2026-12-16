package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func readFileT(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// The config wins over the user's HOME, and env files win over the daemon env.
func TestEnvPrecedenceAndRestartPicksUpEdits(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "envp", `echo "A=$A B=$B C=$C D=$D N=$PMGO_NAME"; sleep 30`)
	dir := cfg.Cwd
	f1, f2 := filepath.Join(dir, "one.env"), filepath.Join(dir, "two.env")
	os.WriteFile(f1, []byte("A=file1\nB=file1\nC=file1\n"), 0o600)
	os.WriteFile(f2, []byte("B=file2\nC=file2\n"), 0o600)
	cfg.EnvFile = common.StringList{"one.env", f2} // relative to cwd, then absolute
	cfg.Env = map[string]string{"C": "config", "PMGO_NAME": "forged"}
	if _, err := m.Start(common.StartParams{Config: cfg, CLIEnv: []string{"A=daemon", "D=daemon", "B=daemon", "PATH=" + os.Getenv("PATH")}}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "envp", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	want := "A=file1 B=file2 C=config D=daemon N=envp\n" // daemon < env_file < env < PMGO_*
	eventually(t, 10e9, "first env line", func() bool { return readFileT(t, i.OutLog) == want })

	os.WriteFile(f2, []byte("B=edited\nC=file2\n"), 0o600) // edit between restarts
	if _, err := m.Restart("envp"); err != nil {
		t.Fatal(err)
	}
	want += "A=file1 B=edited C=config D=daemon N=envp\n"
	eventually(t, 10e9, "env file edit applied after restart", func() bool { return readFileT(t, i.OutLog) == want })
}

func TestMissingEnvFileShowsInStatus(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "noenv", "sleep 30")
	cfg.EnvFile = common.StringList{"missing.env"}
	cfg.MaxRestarts = 2
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "noenv", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if !strings.Contains(i.Error, "missing.env") || i.PID != 0 {
		t.Fatalf("Error = %q pid=%d, want the env file error and no process", i.Error, i.PID)
	}
	// Creating the file and starting again clears the error.
	os.WriteFile(filepath.Join(cfg.Cwd, "missing.env"), []byte("X=1\n"), 0o600)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i = waitFor(t, m, "noenv", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if i.Error != "" {
		t.Fatalf("Error = %q after a successful start", i.Error)
	}
}

func collectLogs(m *Manager) (get func() []common.LogLine) {
	var mu sync.Mutex
	var lines []common.LogLine
	m.SetHooks(nil, func(l common.LogLine) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	return func() []common.LogLine { mu.Lock(); defer mu.Unlock(); return append([]common.LogLine{}, lines...) }
}

func TestMergeLogsThreeInstancesEveryLineOnce(t *testing.T) {
	m := testManager(t)
	get := collectLogs(m)
	cfg := shell(t, "web", chatty)
	cfg.Instances, cfg.MergeLogs = 3, true
	cfg.Autorestart = new(bool)
	infos, err := m.Start(common.StartParams{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range infos {
		if filepath.Base(i.OutLog) != "web-out.log" || filepath.Base(i.ErrLog) != "web-error.log" || i.OutLog != infos[0].OutLog {
			t.Fatalf("merged logs must share one file pair, got %s and %s", i.OutLog, i.ErrLog)
		}
	}
	for n := 0; n < 3; n++ {
		waitFor(t, m, "web", func(common.ProcessInfo) bool { return true }) // first instance only; wait for all below
	}
	eventually(t, 20e9, "all instances stopped", func() bool {
		for _, i := range m.List() {
			if i.Status != common.StatusStopped {
				return false
			}
		}
		return true
	})
	for _, stream := range []string{"out", "err"} {
		var got []string
		for _, l := range get() {
			if l.Stream != stream {
				continue
			}
			if l.Name != "web" || l.Instance != -1 {
				t.Fatalf("line %+v must be attributed to the app with instance -1", l)
			}
			got = append(got, l.Line)
		}
		prefix := map[string]string{"out": "inst", "err": "oops"}[stream]
		var want []string
		for n := 0; n < 3; n++ {
			for k := 0; k < 25; k++ {
				want = append(want, fmt.Sprintf("%s%d line%d", prefix, n, k))
			}
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: got %d lines, want %d, each exactly once\n got: %v", stream, len(got), len(want), got)
		}
	}
	// The file holds the same 75 lines.
	file := strings.Fields(strings.TrimSpace(readFileT(t, infos[0].OutLog)))
	if n := len(file); n != 3*25*2 { // "instN lineK" is two fields
		t.Fatalf("file has %d fields, want %d", n, 3*25*2)
	}
}

// Without merge_logs every instance has its own files and its own attribution.
func TestSeparateLogsKeepInstances(t *testing.T) {
	m := testManager(t)
	get := collectLogs(m)
	cfg := shell(t, "split", chatty)
	cfg.Instances = 2
	cfg.Autorestart = new(bool)
	infos, err := m.Start(common.StartParams{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if infos[0].OutLog == infos[1].OutLog || filepath.Base(infos[1].OutLog) != "split-1-out.log" {
		t.Fatalf("default stays per instance, got %s and %s", infos[0].OutLog, infos[1].OutLog)
	}
	eventually(t, 20e9, "all instances stopped", func() bool {
		for _, i := range m.List() {
			if i.Status != common.StatusStopped {
				return false
			}
		}
		return true
	})
	perInst := map[int]int{}
	for _, l := range get() {
		if l.Stream == "out" {
			perInst[l.Instance]++
		}
	}
	if perInst[0] != 25 || perInst[1] != 25 || len(perInst) != 2 {
		t.Fatalf("lines per instance = %v, want 25 each", perInst)
	}
}

// An explicit out_file shared by several instances is followed once, too.
func TestSharedExplicitFileFollowedOnce(t *testing.T) {
	m := testManager(t)
	get := collectLogs(m)
	cfg := shell(t, "shared", `echo "hello from $PMGO_INSTANCE_ID"`)
	cfg.Instances = 3
	cfg.OutFile = filepath.Join(t.TempDir(), "all.log")
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20e9, "all stopped", func() bool {
		for _, i := range m.List() {
			if i.Status != common.StatusStopped {
				return false
			}
		}
		return true
	})
	n := 0
	for _, l := range get() {
		if l.Stream == "out" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("got %d out lines, want 3", n)
	}
}

// time and log_date_format never touch the files.
func TestTimestampsDoNotChangeFiles(t *testing.T) {
	var files [2]string
	for n, withTime := range []bool{false, true} {
		m := testManager(t)
		cfg := shell(t, "stamp", `printf 'one\ntwo\n'; echo err >&2`)
		cfg.Time, cfg.Autorestart = withTime, new(bool)
		if withTime {
			cfg.LogDateFormat = "15:04:05.000"
		}
		if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
			t.Fatal(err)
		}
		i := waitFor(t, m, "stamp", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped })
		files[n] = readFileT(t, i.OutLog) + "|" + readFileT(t, i.ErrLog)
		m.StopAll()
	}
	if files[0] != "one\ntwo\n|err\n" || files[0] != files[1] {
		t.Fatalf("log files differ with time on: %q vs %q", files[0], files[1])
	}
}
