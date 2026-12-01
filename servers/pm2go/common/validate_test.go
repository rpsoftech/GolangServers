package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vapp(name string, mod func(*AppConfig)) AppConfig {
	a := AppConfig{Name: name, Script: "app.js"}
	if mod != nil {
		mod(&a)
	}
	return a
}

func TestValidateAppsTable(t *testing.T) {
	cases := []struct {
		name string
		apps []AppConfig
		want []string // substrings, one per expected problem; empty means valid
	}{
		{"valid", []AppConfig{vapp("a", nil), vapp("b", nil)}, nil},
		{"missing script", []AppConfig{vapp("a", func(a *AppConfig) { a.Script = "" })}, []string{"script is required"}},
		{"missing name", []AppConfig{{Script: ""}}, []string{"script is required", "name is required"}},
		{"duplicate name", []AppConfig{vapp("a", nil), vapp("a", nil)}, []string{"duplicate name"}},
		{"instances negative", []AppConfig{vapp("a", func(a *AppConfig) { a.Instances = -1 })}, []string{"instances"}},
		{"instances too many", []AppConfig{vapp("a", func(a *AppConfig) { a.Instances = MaxInstances + 1 })}, []string{"instances"}},
		{"negative number", []AppConfig{vapp("a", func(a *AppConfig) { a.KillTimeoutMs = -5 })}, []string{"kill_timeout"}},
		{"bad cron", []AppConfig{vapp("a", func(a *AppConfig) { a.CronRestart = "every day" })}, []string{"cron_restart"}},
		{"good cron", []AppConfig{vapp("a", func(a *AppConfig) { a.CronRestart = "0 3 * * *" })}, nil},
		{"listen no port", []AppConfig{vapp("a", func(a *AppConfig) { a.Listen = "localhost" })}, []string{"not host:port"}},
		{"listen bad port", []AppConfig{vapp("a", func(a *AppConfig) { a.Listen = ":99999" })}, []string{"port"}},
		{"listen unix empty", []AppConfig{vapp("a", func(a *AppConfig) { a.Listen = "unix:" })}, []string{"unix socket path is empty"}},
		{"listen network without listen", []AppConfig{vapp("a", func(a *AppConfig) { a.ListenNetwork = "tcp" })}, []string{"listen_network"}},
		{"listen bad network", []AppConfig{vapp("a", func(a *AppConfig) { a.Listen = ":80"; a.ListenNetwork = "udp" })}, []string{"not supported"}},
		{"port conflict", []AppConfig{
			vapp("a", func(a *AppConfig) { a.Listen = ":8080" }),
			vapp("b", func(a *AppConfig) { a.Listen = "127.0.0.1:8080" }),
		}, []string{"port 8080 conflicts"}},
		{"same port different hosts", []AppConfig{
			vapp("a", func(a *AppConfig) { a.Listen = "127.0.0.1:8080" }),
			vapp("b", func(a *AppConfig) { a.Listen = "127.0.0.2:8080" }),
		}, nil},
		{"unix conflict", []AppConfig{
			vapp("a", func(a *AppConfig) { a.Listen = "unix:/run/x.sock" }),
			vapp("b", func(a *AppConfig) { a.Listen = "unix:/run/x.sock" }),
		}, []string{"unix socket"}},
		{"depends on itself", []AppConfig{vapp("a", func(a *AppConfig) { a.DependsOn = []Dependency{{Name: "a"}} })}, []string{"depends_on"}},
		{"dependency cycle", []AppConfig{
			vapp("a", func(a *AppConfig) { a.DependsOn = []Dependency{{Name: "b"}} }),
			vapp("b", func(a *AppConfig) { a.DependsOn = []Dependency{{Name: "a"}} }),
		}, []string{"cycle"}},
		{"bad health check", []AppConfig{vapp("a", func(a *AppConfig) { a.HealthCheck = &HealthCheck{Type: "carrier-pigeon"} })}, []string{"health_check"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Blocking(ValidateApps("f.json", c.apps, false), false)
			var msgs []string
			for _, p := range got {
				msgs = append(msgs, p.String())
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %d problems, want %d:\n%s", len(got), len(c.want), strings.Join(msgs, "\n"))
			}
			for i, w := range c.want {
				if !strings.Contains(msgs[i], w) && !containsAny(msgs, w) {
					t.Errorf("no problem contains %q:\n%s", w, strings.Join(msgs, "\n"))
				}
			}
		})
	}
}

func containsAny(msgs []string, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}

func TestUnknownDependencyIsWarningUntilStrict(t *testing.T) {
	apps := []AppConfig{vapp("a", func(a *AppConfig) { a.DependsOn = []Dependency{{Name: "elsewhere"}} })}
	ps := ValidateApps("f.json", apps, false)
	if len(Blocking(ps, false)) != 0 {
		t.Fatalf("unknown dependency blocks a normal start: %v", ps)
	}
	if len(Blocking(ps, true)) != 1 {
		t.Fatalf("strict does not block on unknown dependency: %v", ps)
	}
}

func TestRegisterValidator(t *testing.T) {
	old := Validators
	defer func() { Validators = old }()
	RegisterValidator(func(file string, apps []AppConfig) []Problem {
		return []Problem{{App: apps[0].Name, Key: "custom", Msg: "from plugin"}}
	})
	got := ValidateApps("f.json", []AppConfig{vapp("a", nil)}, false)
	if len(got) != 1 || got[0].Key != "custom" || got[0].File != "f.json" {
		t.Fatalf("got %v", got)
	}
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// A five-app file with three different problems: all three are reported with
// file, app and key, and the good apps are not mentioned.
func TestCheckEcosystemReportsEveryProblem(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ok.sh", "#!/bin/sh\n")
	file := writeFile(t, dir, "eco.json", `{"apps":[
	  {"name":"one","script":"ok.sh"},
	  {"name":"two","script":"missing.sh"},
	  {"name":"three","script":"ok.sh","cron_restart":"nonsense"},
	  {"name":"four","script":"ok.sh","instances":"many"},
	  {"name":"five","script":"ok.sh","cwd":"nodir"}
	]}`)
	res := CheckEcosystem(file, "", true)
	err := res.Err(false)
	if err == nil {
		t.Fatal("expected a validation error")
	}
	msg := err.Error()
	for _, want := range []string{`app "two"`, "script", `app "three"`, "cron_restart", `app "four"`, "instances", `app "five"`, "cwd", file} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, `app "one"`) {
		t.Errorf("valid app reported:\n%s", msg)
	}
	if len(res.Blocking(false)) != 5 {
		t.Errorf("got %d problems, want 5:\n%s", len(res.Blocking(false)), msg)
	}
}

func TestCheckEcosystemValidFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ok.sh", "")
	file := writeFile(t, dir, "eco.yaml", "apps:\n  - name: a\n    script: ok.sh\n    listen: \":8081\"\n  - script: ok.sh\n    name: b\n")
	res := CheckEcosystem(file, "", true)
	if err := res.Err(true); err != nil {
		t.Fatal(err)
	}
	if len(res.Apps) != 2 {
		t.Fatalf("apps = %d", len(res.Apps))
	}
}

func TestCheckEcosystemUnknownKeyIsWarningUntilStrict(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ok.sh", "")
	file := writeFile(t, dir, "eco.json", `{"apps":[{"name":"a","script":"ok.sh","instanses":2}]}`)
	res := CheckEcosystem(file, "", true)
	if err := res.Err(false); err != nil {
		t.Fatalf("warning blocks: %v", err)
	}
	if err := res.Err(true); err == nil || !strings.Contains(err.Error(), "instanses") {
		t.Fatalf("strict error = %v", err)
	}
}

func TestCheckEcosystemFileProblems(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct{ body, want string }{
		"syntax":  {`{"apps":[`, "parse"},
		"no apps": {`{"apps":[]}`, "no apps defined"},
	} {
		file := writeFile(t, dir, name+".json", tc.body)
		err := CheckEcosystem(file, "", true).Err(false)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	if err := CheckEcosystem(filepath.Join(dir, "nope.json"), "", true).Err(false); err == nil {
		t.Error("missing file: no error")
	}
}

func TestCheckEcosystemEnvFileAndProfile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ok.sh", "")
	file := writeFile(t, dir, "eco.json", `{"apps":[{"name":"a","script":"ok.sh","env_file":".env.missing","env_prod":{"A":"1"}}]}`)
	err := CheckEcosystem(file, "", true).Err(false)
	if err == nil || !strings.Contains(err.Error(), "env_file") {
		t.Fatalf("err = %v", err)
	}
	err = CheckEcosystem(file, "staging", true).Err(false)
	if err == nil || !strings.Contains(err.Error(), "env_staging") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckEcosystemDeployBlock(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "ok.sh", "")
	file := writeFile(t, dir, "eco.json", `{"apps":[{"name":"a","script":"ok.sh"}],"deploy":{"prod":{"host":"h1","path":"/"}}}`)
	err := CheckEcosystem(file, "", true).Err(false)
	if err == nil || !strings.Contains(err.Error(), "deploy.prod") {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptResolution(t *testing.T) {
	dir := t.TempDir()
	commandOnPath(t, "pm2go-test-cmd")
	writeFile(t, dir, "run.sh", "")
	cases := []struct {
		name string
		a    AppConfig
		ok   bool
	}{
		{"file in cwd", AppConfig{Name: "a", Script: "run.sh", Cwd: dir}, true},
		{"command in PATH", AppConfig{Name: "a", Script: "pm2go-test-cmd", Cwd: dir}, true},
		{"shell line", AppConfig{Name: "a", Script: "cd /nowhere && run", Cwd: dir}, true},
		{"missing", AppConfig{Name: "a", Script: "nothere.sh", Cwd: dir}, false},
		{"missing interpreter", AppConfig{Name: "a", Script: "run.sh", Interpreter: "no-such-interp", Cwd: dir}, false},
	}
	for _, c := range cases {
		got := Blocking(ValidateApps("", []AppConfig{c.a}, true), false)
		if (len(got) == 0) != c.ok {
			t.Errorf("%s: problems = %v", c.name, got)
		}
	}
}
