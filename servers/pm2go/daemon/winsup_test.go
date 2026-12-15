package daemon

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestUnsupportedOnWindows(t *testing.T) {
	ok := common.AppConfig{Name: "a", Script: "a.exe", Args: []string{"-x"}, MaxMemoryRestartMB: 100}
	if err := unsupportedOnWindows("windows", ok); err != nil {
		t.Fatalf("plain app refused: %v", err)
	}
	cases := []struct {
		name string
		edit func(*common.AppConfig)
		want []string
	}{
		{"listen", func(c *common.AppConfig) { c.Listen = ":8080" }, []string{"listen"}},
		{"listen network", func(c *common.AppConfig) { c.ListenNetwork = "tcp4" }, []string{"listen"}},
		{"wait ready", func(c *common.AppConfig) { c.WaitReady = true }, []string{"wait_ready"}},
		{"uid", func(c *common.AppConfig) { c.UID = "deploy" }, []string{"uid/gid"}},
		{"gid", func(c *common.AppConfig) { c.GID = "staff" }, []string{"uid/gid"}},
		{"memory", func(c *common.AppConfig) { c.MemoryLimit = "512M" }, []string{"memory_limit"}},
		{"cpu", func(c *common.AppConfig) { c.CPULimit = 1.5 }, []string{"cpu_limit"}},
		{"pids", func(c *common.AppConfig) { c.PidsLimit = 10 }, []string{"pids_limit"}},
		{"several", func(c *common.AppConfig) { c.Listen = ":1"; c.UID = "1000"; c.PidsLimit = 3 }, []string{"listen", "uid/gid", "pids_limit"}},
	}
	for _, c := range cases {
		cfg := ok
		c.edit(&cfg)
		err := unsupportedOnWindows("windows", cfg)
		if err == nil {
			t.Errorf("%s: not refused", c.name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q does not mention %q", c.name, err, w)
			}
		}
		if !strings.Contains(err.Error(), "not supported on Windows") || !strings.Contains(err.Error(), `"a"`) {
			t.Errorf("%s: unclear message %q", c.name, err)
		}
		if err := unsupportedOnWindows("linux", cfg); err != nil {
			t.Errorf("%s: refused on linux: %v", c.name, err)
		}
	}
	mon := common.AppConfig{Name: "m", MonitorOnly: true, Listen: ":1"}
	if err := unsupportedOnWindows("windows", mon); err != nil {
		t.Errorf("monitor-only entry is checked by its own validator: %v", err)
	}
}

func TestWindowsInterpreter(t *testing.T) {
	for _, c := range []struct {
		script, exe string
		pre         []string
	}{
		{`C:\apps\run.bat`, "cmd.exe", []string{"/d", "/c"}},
		{`run.CMD`, "cmd.exe", []string{"/d", "/c"}},
		{`C:\My Apps\Sjö\deploy.ps1`, "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File"}},
		{`C:\apps\app.exe`, "", nil},
		{`tool`, "", nil},
	} {
		exe, pre := windowsInterpreter(c.script)
		if exe != c.exe || !reflect.DeepEqual(pre, c.pre) {
			t.Errorf("%s: got %q %v, want %q %v", c.script, exe, pre, c.exe, c.pre)
		}
	}
}

func TestExitCodeName(t *testing.T) {
	old := exitNamesOn
	defer func() { exitNamesOn = old }()
	exitNamesOn = true
	for code, want := range map[int]string{
		0: "", 1: "", 255: "", 0xFFFF: "", -1: "",
		0xC0000005: "0xC0000005 (access violation)",
		0xC000013A: "0xC000013A (stopped by Ctrl+C or Ctrl+Break)",
		0xC0000409: "0xC0000409 (stack buffer overrun (fast fail))",
		0xC0123456: "0xC0123456",
		0x00010000: "0x00010000",
	} {
		if got := exitCodeName(code); got != want {
			t.Errorf("exitCodeName(%#x) = %q, want %q", code, got, want)
		}
	}
	exitNamesOn = false
	if got := exitCodeName(0xC0000005); got != "" {
		t.Errorf("named off windows: %q", got)
	}
}

func TestDescendantsOf(t *testing.T) {
	all := []procParent{{1, 0}, {10, 1}, {11, 10}, {12, 10}, {13, 11}, {20, 1}, {21, 20}, {30, 30}, {99, 98}}
	got := descendantsOf(10, all)
	if !reflect.DeepEqual(got, []int{10, 11, 12, 13}) {
		t.Fatalf("tree of 10 = %v", got)
	}
	if got := descendantsOf(77, all); !reflect.DeepEqual(got, []int{77}) {
		t.Fatalf("unknown root = %v", got)
	}
	// a cycle (reused ids) must not loop
	cyc := []procParent{{5, 6}, {6, 5}}
	if got := descendantsOf(5, cyc); len(got) != 2 {
		t.Fatalf("cycle = %v", got)
	}
}

func TestRetryWithRetriesOnlyTransientErrors(t *testing.T) {
	busy, other := errors.New("busy"), errors.New("other")
	transient := func(err error) bool { return err == busy }
	tries := 0
	err := retryWith(func() error {
		tries++
		if tries < 4 {
			return busy
		}
		return nil
	}, transient, 8, time.Millisecond, 2*time.Millisecond)
	if err != nil || tries != 4 {
		t.Fatalf("err=%v tries=%d, want success on the 4th try", err, tries)
	}
	tries = 0
	if err := retryWith(func() error { tries++; return other }, transient, 8, time.Millisecond, time.Millisecond); err != other || tries != 1 {
		t.Fatalf("non-transient error retried: err=%v tries=%d", err, tries)
	}
	tries = 0
	if err := retryWith(func() error { tries++; return busy }, transient, 3, time.Millisecond, time.Millisecond); err != busy || tries != 3 {
		t.Fatalf("gave up with err=%v after %d tries, want busy after 3", err, tries)
	}
}

func TestEscapeWinArgAndBatchCmdLine(t *testing.T) {
	for in, want := range map[string]string{
		``:                 `""`,
		`plain`:            `plain`,
		`a b`:              `"a b"`,
		`say "hi"`:         `"say \"hi\""`,
		`C:\My Dir\`:       `"C:\My Dir\\"`,
		`C:\x\y.bat`:       `C:\x\y.bat`,
		`tab` + "\t" + `x`: `"tab` + "\t" + `x"`,
	} {
		if got := escapeWinArg(in); got != want {
			t.Errorf("escapeWinArg(%q) = %q, want %q", in, got, want)
		}
	}
	got := batchCmdLine(`C:\My Apps\Sjö\run.bat`, []string{"a b", "ü", ""})
	want := `/d /s /c ""C:\My Apps\Sjö\run.bat" "a b" ü """`
	if got != want {
		t.Errorf("batchCmdLine = %s, want %s", got, want)
	}
	if !isBatchScript("x.BAT") || !isBatchScript("x.cmd") || isBatchScript("x.exe") || isBatchScript("x.ps1") {
		t.Error("isBatchScript")
	}
}
