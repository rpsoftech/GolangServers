package cli

import (
	"strings"
	"testing"
)

func TestHelpTextHidesUnsupportedOnWindows(t *testing.T) {
	linux := helpText("linux", usage)
	if linux != usage {
		t.Fatal("linux help must stay as written")
	}
	win := helpText("windows", usage)
	for _, gone := range []string{"--user", "--delegate", "systemd", "--listen \":8080\"", "--wait-ready", "--enable-linger"} {
		if strings.Contains(strings.ReplaceAll(win, "--user-session", ""), gone) { // --user-session is for Windows
			t.Errorf("windows help still shows %q", gone)
		}
	}
	for _, kept := range []string{"startup status", "unstartup", "--kill-timeout MS", "--max-memory-restart MB", "list | ls | status"} {
		if !strings.Contains(win, kept) {
			t.Errorf("windows help lost %q", kept)
		}
	}
}

func TestWindowsStartupRejectsSystemdOptions(t *testing.T) {
	for _, opt := range []string{"--user", "--enable-linger", "--delegate"} {
		_, err := parseWindowsStartup([]string{"daemon", opt}, true)
		if err == nil || !strings.Contains(err.Error(), "not supported on Windows") || !strings.Contains(err.Error(), opt) {
			t.Errorf("%s: err = %v", opt, err)
		}
	}
}
