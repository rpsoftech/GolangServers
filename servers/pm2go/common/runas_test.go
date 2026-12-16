package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAccount(t *testing.T) {
	good := []struct{ in, domain, user, str string }{
		{`.\svc`, ".", "svc", `.\svc`},
		{`CORP\Deploy`, "CORP", "Deploy", `CORP\Deploy`},
		{`svc`, ".", "svc", `.\svc`},
		{`svc-app_1`, ".", "svc-app_1", `.\svc-app_1`},
		{`deploy@corp.example.com`, "", "deploy@corp.example.com", `deploy@corp.example.com`},
		{`corp.example.com\deploy`, "corp.example.com", "deploy", `corp.example.com\deploy`},
	}
	for _, c := range good {
		a, err := ParseAccount(c.in)
		if err != nil || a.Domain != c.domain || a.User != c.user || a.String() != c.str {
			t.Errorf("%q: %+v %v", c.in, a, err)
		}
	}
	if a, _ := ParseAccount(`CORP\Deploy`); a.Key() != `corp\deploy` {
		t.Errorf("key %q", a.Key())
	}
	bad := map[string]string{
		"":                              "blank",
		"   ":                           "blank",
		" svc":                          "start or end",
		`svc:Passw0rd`:                  "pm2go credential set",
		`.\svc:Passw0rd`:                "pm2go credential set",
		`\svc`:                          `DOMAIN\user`,
		`CORP\`:                         `DOMAIN\user`,
		`a\b\c`:                         "more than one",
		`@corp`:                         `DOMAIN\user`,
		`a@b@c`:                         `DOMAIN\user`,
		"a\x00b":                        "control",
		"a\tb":                          "control",
		`NT AUTHORITY\SYSTEM`:           "no password",
		`nt service\MSSQLSERVER`:        "no password",
		`svc*`:                          "invalid user name",
		`svc.`:                          "invalid user name",
		`CO/RP\svc`:                     "invalid domain",
		strings.Repeat("a", MaxRunAs+1): "longer",
		strings.Repeat("a", 105):        "user name longer",
	}
	for in, want := range bad {
		_, err := ParseAccount(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want %q", in, err, want)
		}
	}
}

func TestRunAsValidation(t *testing.T) {
	ok := AppConfig{Name: "a", Script: "x", RunAs: `.\svc`}
	if ps := ValidateApps("", []AppConfig{ok}, false); len(ps) != 0 {
		t.Fatalf("valid run_as: %v", ps)
	}
	cases := map[string]AppConfig{
		"blank":    {Name: "a", Script: "x", RunAs: " "},
		"password": {Name: "a", Script: "x", RunAs: `svc:secret`},
		"uid":      {Name: "a", Script: "x", RunAs: `.\svc`, UID: "1000"},
		"gid":      {Name: "a", Script: "x", RunAs: `.\svc`, GID: "1000"},
		"monitor":  {Name: "a", MonitorOnly: true, Match: &MonitorMatch{Exe: "a.exe"}, RunAs: `.\svc`},
	}
	for name, c := range cases {
		if got := problemKeys(ValidateApps("", []AppConfig{c}, false)); got != "run_as" {
			t.Errorf("%s: problem keys %q, want run_as", name, got)
		}
	}
	// the same answer on every OS: the hub validates configs for any agent
	for _, c := range cases {
		for _, p := range ValidateApps("", []AppConfig{c}, false) {
			if strings.Contains(p.String(), "secret") {
				t.Errorf("a problem text repeats the password: %s", p)
			}
		}
	}
}

func TestRunAsEcosystemKey(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"eco.json": `{"apps":[{"name":"a","script":"x","run_as":"CORP\\svc"}]}`,
		"eco.yaml": "apps:\n  - name: a\n    script: x\n    run_as: 'CORP\\svc'\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		apps, warns, err := LoadEcosystemWarn(path, "")
		if err != nil || len(warns) != 0 || len(apps) != 1 || apps[0].RunAs != `CORP\svc` {
			t.Errorf("%s: apps %+v warnings %v err %v", name, apps, warns, err)
		}
	}
}
