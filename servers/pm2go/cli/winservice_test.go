package cli

import (
	"strings"
	"testing"
	"time"
)

func TestParseWindowsStartup(t *testing.T) {
	ok := []struct {
		args    []string
		install bool
		want    windowsStartupAction
	}{
		{nil, true, winInstall},
		{[]string{"daemon"}, true, winInstall},
		{nil, false, winRemove},
		{[]string{"daemon"}, false, winRemove},
		{[]string{"status"}, true, winStatus},
	}
	for _, c := range ok {
		got, err := parseWindowsStartup(c.args, c.install)
		if err != nil || got != c.want {
			t.Errorf("%v install=%v: %v, %v", c.args, c.install, got, err)
		}
	}
	for _, c := range []struct {
		args    []string
		install bool
		msg     string
	}{
		{[]string{"hub"}, true, "does not run on Windows"},
		{[]string{"nope"}, true, "unknown target"},
		{[]string{"daemon", "--user"}, true, "not supported on Windows"},
		{[]string{"--user"}, true, "not supported on Windows"},
		{[]string{"daemon", "--x"}, true, "no options"},
		{[]string{"status", "x"}, true, "no arguments"},
		{[]string{"status"}, false, "unknown target"}, // unstartup has no status
	} {
		if _, err := parseWindowsStartup(c.args, c.install); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%v: error %v, want %q", c.args, err, c.msg)
		}
	}
}

func TestWinServiceSpec(t *testing.T) {
	s := newWinServiceSpec("pm2go", `C:\Program Files\pm2go\pm2go.exe`, "")
	if got, want := s.BinaryPath(), `"C:\Program Files\pm2go\pm2go.exe" daemon --resurrect`; got != want {
		t.Errorf("binary path = %s, want %s", got, want)
	}
	if s.Account != "" || len(s.Env) != 0 {
		t.Errorf("default is LocalSystem with the default home: %+v", s)
	}
	if s.Restart[0] <= 0 || s.ResetAfter < time.Hour {
		t.Errorf("restart on failure not configured: %+v", s)
	}
	s = newWinServiceSpec("pm2go", `D:\pm2go.exe`, `D:\data dir`)
	if s.BinaryPath() != `D:\pm2go.exe daemon --resurrect` || len(s.Env) != 1 || s.Env[0] != `PMGO_HOME=D:\data dir` {
		t.Errorf("explicit home: %+v %s", s.Env, s.BinaryPath())
	}
}

func TestWindowsServiceNameOverride(t *testing.T) {
	t.Setenv("PM2GO_SERVICE_NAME", "")
	if windowsServiceName() != "pm2go" {
		t.Fatal("default service name must be pm2go")
	}
	t.Setenv("PM2GO_SERVICE_NAME", " pm2go-ci ")
	if windowsServiceName() != "pm2go-ci" {
		t.Fatal("override not used")
	}
}
