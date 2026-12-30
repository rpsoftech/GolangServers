package common

import (
	"strings"
	"testing"
)

func TestUserSessionValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  AppConfig
		want string // part of the problem, "" when valid
	}{
		{"bare name", AppConfig{UserSession: "Administrator"}, ""},
		{"domain", AppConfig{UserSession: `CORP\trader`}, ""},
		{"any", AppConfig{UserSession: "*"}, ""},
		{"password", AppConfig{UserSession: "admin:secret"}, "no password is needed"},
		{"service account", AppConfig{UserSession: `NT AUTHORITY\SYSTEM`}, "built-in"},
		{"blank", AppConfig{UserSession: " "}, "blank"},
		{"run_as", AppConfig{UserSession: "a", RunAs: "b"}, "run_as"},
		{"uid", AppConfig{UserSession: "a", UID: "b"}, "uid"},
		{"monitor", AppConfig{UserSession: "a", MonitorService: "x"}, "monitor"},
	} {
		tc.cfg.Name, tc.cfg.Script = "app", "app.exe"
		got := ""
		for _, p := range checkUserSession("", []AppConfig{tc.cfg}) {
			got += p.Msg
		}
		if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
