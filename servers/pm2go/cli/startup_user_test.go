package cli

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/*.golden")

func TestRenderUnitGolden(t *testing.T) {
	t.Setenv("PMGO_HOME", "/home/alice/.pm2go")
	cases := map[string]string{
		"unit_daemon_system.golden": renderUnitMode("daemon", "/home/alice/.local/bin/pm2go", "alice", "/home/alice", nil, false),
		"unit_hub_system.golden":    renderUnitMode("hub", "/home/alice/.local/bin/pm2go", "alice", "/home/alice", []string{"--listen", ":9000"}, false),
		"unit_daemon_user.golden":   renderUnitMode("daemon", "/home/alice/.local/bin/pm2go", "alice", "/home/alice", nil, true),
		"unit_hub_user.golden":      renderUnitMode("hub", "/home/alice/.local/bin/pm2go", "alice", "/home/alice", []string{"--listen", ":9000"}, true),
	}
	for file, got := range cases {
		p := filepath.Join("testdata", file)
		if *updateGolden {
			if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		// Windows checkouts may convert golden files to CRLF.
		if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
			t.Errorf("%s differs:\n--- want\n%s\n--- got\n%s", file, want, got)
		}
	}
	u := cases["unit_daemon_user.golden"]
	if strings.Contains(u, "User=") || strings.Contains(u, "multi-user.target") {
		t.Error("user unit must have no User= and WantedBy=default.target")
	}
}

type fakeCall struct{ name, args string }

// fakeEnv installs fakes; reply maps "name args" prefixes to output and error.
func fakeEnv(t *testing.T, exe string, reply func(call string) (string, error)) *[]fakeCall {
	t.Helper()
	t.Setenv("PMGO_HOME", "/home/alice/.pm2go")
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := t.TempDir()
	var calls []fakeCall
	oG, oR, oE, oU, oD := startupGOOS, runSystemctl, startupExe, startupUser, userUnitDirFn
	t.Cleanup(func() { startupGOOS, runSystemctl, startupExe, startupUser, userUnitDirFn = oG, oR, oE, oU, oD })
	startupGOOS = "linux"
	startupExe = func() (string, error) { return exe, nil }
	startupUser = func() (string, string, error) { return "alice", dir, nil }
	userUnitDirFn = func(home string) string { return filepath.Join(home, "units") }
	runSystemctl = func(name string, args ...string) (string, error) {
		c := name + " " + strings.Join(args, " ")
		calls = append(calls, fakeCall{name, strings.Join(args, " ")})
		return reply(c)
	}
	return &calls
}

func joinCalls(c []fakeCall) string {
	var s []string
	for _, x := range c {
		s = append(s, x.name+" "+x.args)
	}
	return strings.Join(s, "\n")
}

func TestStartupUserEnableLingerOn(t *testing.T) {
	calls := fakeEnv(t, "/home/alice/.local/bin/pm2go", func(c string) (string, error) {
		if strings.HasPrefix(c, "loginctl show-user") {
			return "Linger=yes\n", nil
		}
		return "", nil
	})
	var err error
	out, _ := capture(t, func() { err = cmdStartup([]string{"daemon", "--user"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "installed and started pm2go-daemon.service", "lingering is on")
	contains(t, joinCalls(*calls), "systemctl --user daemon-reload", "systemctl --user enable --now pm2go-daemon.service")
	if strings.Contains(out, "warning") {
		t.Errorf("unexpected warning: %s", out)
	}
	_, home, _ := startupUser()
	b, err := os.ReadFile(filepath.Join(home, "units", "pm2go-daemon.service"))
	if err != nil || !strings.Contains(string(b), "ExecStart=/home/alice/.local/bin/pm2go daemon --resurrect") {
		t.Fatalf("%s %v", b, err)
	}
}

func TestStartupUserLingerOff(t *testing.T) {
	calls := fakeEnv(t, "/home/alice/.local/bin/pm2go", func(c string) (string, error) {
		if strings.HasPrefix(c, "loginctl show-user") {
			return "Linger=no\n", nil
		}
		return "", nil
	})
	var err error
	out, _ := capture(t, func() { err = cmdStartup([]string{"hub", "--user", "--listen", ":9"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "lingering is off", "not at boot", "loginctl enable-linger alice")
	if strings.Contains(joinCalls(*calls), "enable-linger") {
		t.Error("must not enable lingering without --enable-linger")
	}
	_, home, _ := startupUser()
	b, _ := os.ReadFile(filepath.Join(home, "units", "pm2go-hub.service"))
	contains(t, string(b), "ExecStart=/home/alice/.local/bin/pm2go hub --listen :9")
}

func TestStartupUserEnableLingerFlag(t *testing.T) {
	calls := fakeEnv(t, "/home/alice/.local/bin/pm2go", func(c string) (string, error) {
		if strings.HasPrefix(c, "loginctl show-user") {
			return "Linger=no\n", nil
		}
		return "", nil
	})
	var err error
	out, _ := capture(t, func() { err = cmdStartup([]string{"daemon", "--user", "--enable-linger"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "lingering enabled")
	contains(t, joinCalls(*calls), "loginctl enable-linger alice")

	// Without rights: warns, still succeeds.
	fakeEnv(t, "/home/alice/.local/bin/pm2go", func(c string) (string, error) {
		if strings.HasPrefix(c, "loginctl enable-linger") {
			return "Access denied", errors.New("exit 1")
		}
		if strings.HasPrefix(c, "loginctl show-user") {
			return "Linger=no\n", nil
		}
		return "", nil
	})
	out, _ = capture(t, func() { err = cmdStartup([]string{"daemon", "--user", "--enable-linger"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "enable-linger alice failed", "Access denied")
}

func TestStartupUserMissingBus(t *testing.T) {
	calls := fakeEnv(t, "/home/alice/.local/bin/pm2go", func(c string) (string, error) {
		return "Failed to connect to bus: No medium found", errors.New("exit 1")
	})
	var err error
	out, _ := capture(t, func() { err = cmdStartup([]string{"daemon", "--user"}, true) })
	if err == nil || !strings.Contains(err.Error(), "Failed to connect to bus") {
		t.Fatalf("err = %v", err)
	}
	contains(t, out, "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "does not fall back to a system unit")
	_, home, _ := startupUser()
	if _, e := os.Stat(filepath.Join(home, "units")); e == nil {
		t.Error("nothing may be written when the bus is missing")
	}
	for _, c := range *calls {
		if c.name == "systemctl" && !strings.HasPrefix(c.args, "--user") {
			t.Errorf("fell back to system systemctl: %v", c)
		}
	}
}

func TestStartupUserTempBinaryWarning(t *testing.T) {
	fakeEnv(t, "/tmp/build/pm2go", func(c string) (string, error) { return "Linger=yes", nil })
	var err error
	out, _ := capture(t, func() { err = cmdStartup([]string{"daemon", "--user"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "warning: /tmp/build/pm2go looks temporary")
}

func TestStartupUserRemove(t *testing.T) {
	calls := fakeEnv(t, "/home/alice/.local/bin/pm2go", func(c string) (string, error) { return "Linger=yes", nil })
	var err error
	capture(t, func() { err = cmdStartup([]string{"daemon", "--user"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	out, _ := capture(t, func() { err = cmdStartup([]string{"daemon", "--user"}, false) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "removed")
	contains(t, joinCalls(*calls), "systemctl --user disable --now pm2go-daemon.service")
	_, home, _ := startupUser()
	if _, e := os.Stat(filepath.Join(home, "units", "pm2go-daemon.service")); e == nil {
		t.Error("unit file still there")
	}
	// Removing again is fine.
	capture(t, func() { err = cmdStartup([]string{"daemon", "--user"}, false) })
	if err != nil {
		t.Fatal(err)
	}
}

func TestStartupStatus(t *testing.T) {
	calls := fakeEnv(t, "/x", func(c string) (string, error) {
		switch {
		case strings.Contains(c, "is-enabled"):
			return "enabled\n", nil
		case strings.Contains(c, "is-active"):
			return "active\n", nil
		case strings.HasPrefix(c, "journalctl"):
			return "Jan 01 pm2go[1]: started\n", nil
		}
		return "", nil
	})
	var err error
	out, _ := capture(t, func() { err = cmdStartup([]string{"status", "--user"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "pm2go-daemon.service (user)", "exists:  true", "enabled: enabled", "active:  active", "started")
	contains(t, joinCalls(*calls), "journalctl --user -u pm2go-daemon.service")

	fakeEnv(t, "/x", func(c string) (string, error) {
		if strings.Contains(c, "is-enabled") {
			return "Failed to get unit file state: No such file or directory", errors.New("exit 1")
		}
		if strings.Contains(c, "is-active") {
			return "inactive", errors.New("exit 3")
		}
		return "", errors.New("no journal")
	})
	out, _ = capture(t, func() { err = cmdStartup([]string{"status", "hub", "--user"}, true) })
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "pm2go-hub.service", "exists:  false", "active:  inactive", "journal: unavailable")
}

func TestStartupUserNotLinux(t *testing.T) {
	fakeEnv(t, "/x", func(string) (string, error) { t.Fatal("must not run anything"); return "", nil })
	startupGOOS = "darwin"
	if err := cmdStartup([]string{"--user"}, true); err == nil || !strings.Contains(err.Error(), "Linux only") {
		t.Fatalf("err = %v", err)
	}
}

func TestStartupUserBadTarget(t *testing.T) {
	fakeEnv(t, "/x", func(string) (string, error) { return "", nil })
	if err := cmdStartup([]string{"bogus", "--user"}, true); err == nil || !strings.Contains(err.Error(), "unknown target") {
		t.Fatalf("err = %v", err)
	}
	if err := cmdStartup([]string{"--enable-linger"}, true); err == nil {
		t.Fatal("--enable-linger without --user must fail")
	}
}

func TestNonPersistentPath(t *testing.T) {
	for p, want := range map[string]bool{"/tmp/x": true, "/var/tmp/x": true, "/dev/shm/x": true, "/run/user/1/x": true,
		"/home/a/.cache/go-build/ab/x": true, "/home/a/.local/bin/pm2go": false, "/usr/local/bin/pm2go": false} {
		if got := nonPersistentPath(p); got != want {
			t.Errorf("%s = %v", p, got)
		}
	}
}
