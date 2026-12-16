package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStopCommandValidation(t *testing.T) {
	ok := AppConfig{Name: "a", Script: "x", StopCommand: "nginx -s quit"}
	if ps := ValidateApps("", []AppConfig{ok}, false); len(ps) != 0 {
		t.Fatalf("valid stop_command: %v", ps)
	}
	cases := map[string]AppConfig{
		"blank":   {Name: "a", Script: "x", StopCommand: "  \t"},
		"long":    {Name: "a", Script: "x", StopCommand: strings.Repeat("x", MaxStopCommand+1)},
		"nul":     {Name: "a", Script: "x", StopCommand: "a\x00b"},
		"monitor": {Name: "a", MonitorOnly: true, Match: &MonitorMatch{Exe: "a.exe"}, StopCommand: "a -stop"},
	}
	for name, c := range cases {
		if got := problemKeys(ValidateApps("", []AppConfig{c}, false)); got != "stop_command" {
			t.Errorf("%s: problem keys %q, want stop_command", name, got)
		}
	}
}

func TestStopCommandEcosystemKey(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"eco.json": `{"apps":[{"name":"a","script":"x","stop_command":"nginx -s quit"}]}`,
		"eco.yaml": "apps:\n  - name: a\n    script: x\n    stop_command: nginx -s quit\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		apps, warns, err := LoadEcosystemWarn(path, "")
		if err != nil || len(warns) != 0 || len(apps) != 1 || apps[0].StopCommand != "nginx -s quit" {
			t.Errorf("%s: apps %+v warnings %v err %v", name, apps, warns, err)
		}
	}
}
