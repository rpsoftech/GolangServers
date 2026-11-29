package common

import (
	"strings"
	"testing"
)

func TestSanitizeRemote(t *testing.T) {
	cases := map[string]string{
		"":                               "",
		"https://github.com/org/app.git": "https://github.com/org/app.git",
		"https://user:pass@github.com/org/app.git":  "https://github.com/org/app.git",
		"https://ghp_token@github.com/org/app.git":  "https://github.com/org/app.git",
		"http://u:p@host:8080/r.git?token=abc#frag": "http://host:8080/r.git",
		"ssh://git:secret@host.example/org/app.git": "ssh://host.example/org/app.git",
		"git@github.com:org/app.git":                "git@github.com:org/app.git",
		"user:pw@host.example:org/app.git":          "host.example:org/app.git",
		"/srv/git/app.git":                          "/srv/git/app.git",
		"https://user:p%40ss@host/x.git":            "https://host/x.git",
		"https://user:pa ss@host/x.git":             "https://host/x.git", // unparseable url: userinfo still removed
	}
	for in, want := range cases {
		if got := SanitizeRemote(in); got != want {
			t.Errorf("SanitizeRemote(%q) = %q, want %q", in, got, want)
		}
	}
	long := "https://u:p@host/" + strings.Repeat("a", 1000)
	if got := SanitizeRemote(long); len(got) > 300 || strings.Contains(got, "u:p") {
		t.Errorf("long remote: %q", got)
	}
}

func TestGitInfoCleanLimitsFields(t *testing.T) {
	g := GitInfo{Revision: "abc", Subject: strings.Repeat("s", 1000), Author: strings.Repeat("a", 1000), Remote: "https://t@h/x"}.Clean()
	if len(g.Subject) != 300 || len(g.Author) != 200 || g.Remote != "https://h/x" {
		t.Fatalf("%+v", g)
	}
}
