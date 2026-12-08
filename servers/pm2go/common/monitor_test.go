package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func problemKeys(ps []Problem) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.Key)
	}
	return strings.Join(s, ",")
}

func TestMonitorValidation(t *testing.T) {
	ok := AppConfig{Name: "a", MonitorOnly: true, Match: &MonitorMatch{Exe: "a.exe"}}
	if ps := ValidateApps("", []AppConfig{ok}, false); len(ps) != 0 {
		t.Fatalf("valid monitor entry: %v", ps)
	}
	if ps := ValidateApps("", []AppConfig{{Name: "s", MonitorService: "Spooler"}}, false); len(ps) != 0 {
		t.Fatalf("valid service entry: %v", ps)
	}
	cases := map[string]struct {
		cfg  AppConfig
		keys string
	}{
		"no match":           {AppConfig{Name: "a", MonitorOnly: true}, "match"},
		"exe with path":      {AppConfig{Name: "a", MonitorOnly: true, Match: &MonitorMatch{Exe: `C:\x\a.exe`}}, "match.exe"},
		"bad regexp":         {AppConfig{Name: "a", MonitorOnly: true, Match: &MonitorMatch{Cmdline: "("}}, "match.cmdline"},
		"both":               {AppConfig{Name: "a", MonitorOnly: true, MonitorService: "x", Match: &MonitorMatch{Exe: "a"}}, "monitor_service,match"},
		"match without flag": {AppConfig{Name: "a", Script: "x", Match: &MonitorMatch{Exe: "a"}}, "match"},
		"service with match": {AppConfig{Name: "a", MonitorService: "x", Match: &MonitorMatch{Exe: "a"}}, "match"},
		"service name":       {AppConfig{Name: "a", MonitorService: `a\b`}, "monitor_service"},
		"supervision option": {AppConfig{Name: "a", MonitorOnly: true, Match: &MonitorMatch{Exe: "a"}, Watch: true, Instances: 3}, "instances,watch"},
	}
	for name, c := range cases {
		got := problemKeys(ValidateApps("", []AppConfig{c.cfg}, false))
		for _, want := range strings.Split(c.keys, ",") {
			if !strings.Contains(got, want) {
				t.Errorf("%s: problems %q lack %q", name, got, want)
			}
		}
	}
	// a normal app still needs a script
	if got := problemKeys(ValidateApps("", []AppConfig{{Name: "a"}}, false)); !strings.Contains(got, "script") {
		t.Fatalf("normal app without script: %q", got)
	}
}

func TestMonitorEcosystemYAML(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "eco.yaml")
	y := `apps:
  - name: billing
    monitor_only: true
    match:
      exe: billing.exe
      cmdline: "--prod"
  - monitor_service: Spooler
    name: spooler
  - monitor_only: true
    match:
      pid_file: C:\ProgramData\app\app.pid
      exe: Worker.exe
`
	if err := os.WriteFile(f, []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	apps, warns, err := LoadEcosystemWarn(f, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 0 {
		t.Fatalf("known keys must not warn: %v", warns)
	}
	if len(apps) != 3 || !apps[0].MonitorOnly || apps[0].Match.Exe != "billing.exe" || apps[0].Match.Cmdline != "--prod" {
		t.Fatalf("apps = %+v", apps)
	}
	if apps[1].MonitorService != "Spooler" || !apps[1].IsMonitor() || apps[1].MonitorKind() != "service" {
		t.Fatalf("service app = %+v", apps[1])
	}
	if apps[2].Name != "Worker" || apps[2].Match.PidFile != `C:\ProgramData\app\app.pid` {
		t.Fatalf("name must come from match.exe: %+v", apps[2])
	}
	if ps := ValidateApps(f, apps, false); len(ps) != 0 {
		t.Fatalf("problems: %v", ps)
	}
}

func TestHomeDir(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	home := func() (string, error) { return "/home/u", nil }
	if got := homeDir("windows", env(map[string]string{"ProgramData": `C:\ProgramData`}), home); got != filepath.Join(`C:\ProgramData`, "pm2go") {
		t.Errorf("windows default = %s", got)
	}
	if got := homeDir("windows", env(map[string]string{"PMGO_HOME": "/x", "ProgramData": "C:/pd"}), home); got != "/x" {
		t.Errorf("PMGO_HOME wins: %s", got)
	}
	if got := homeDir("windows", env(nil), home); got != filepath.Join("/home/u", ".pm2go") {
		t.Errorf("windows without ProgramData falls back to the profile: %s", got)
	}
	if got := homeDir("linux", env(map[string]string{"ProgramData": "C:/pd"}), home); got != filepath.Join("/home/u", ".pm2go") {
		t.Errorf("linux ignores ProgramData: %s", got)
	}
}
