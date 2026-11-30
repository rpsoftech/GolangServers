package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// User-level systemd units (`pm2go startup --user`). See
// docs/knowledge-base/pm2go-user-units.md. Everything that talks to the
// system goes through the function variables below so tests use fakes and
// nothing runs systemctl outside Linux.

type userStartupOpts struct {
	user          bool
	enableLinger  bool
	forceDelegate bool // --delegate, see startup_delegate.go
}

var (
	// startupGOOS is the OS the command believes it runs on.
	startupGOOS = runtime.GOOS
	// runSystemctl runs a command and returns combined output. It is used for
	// systemctl, loginctl and journalctl.
	runSystemctl = func(name string, args ...string) (string, error) {
		out, err := exec.Command(name, args...).CombinedOutput()
		return string(out), err
	}
	// startupExe returns the resolved path of the running binary.
	startupExe = resolvedExecutable
	// startupUser returns the current user name and home directory.
	startupUser = func() (string, string, error) {
		u, err := user.Current()
		if err != nil {
			return "", "", err
		}
		return u.Username, u.HomeDir, nil
	}
	// userUnitDirFn returns the directory for user units.
	userUnitDirFn = userUnitDir
)

// parseUserFlags removes --user and --enable-linger from args. handled is true
// when the user code path owns the command: --user was given, or the command
// is `startup status`.
func parseUserFlags(args []string, install bool) (opts userStartupOpts, rest []string, handled bool) {
	for _, a := range args {
		switch a {
		case "--user":
			opts.user = true
		case "--enable-linger":
			opts.enableLinger = true
		default:
			rest = append(rest, a)
		}
	}
	isStatus := install && len(rest) > 0 && rest[0] == "status"
	return opts, rest, opts.user || opts.enableLinger || isStatus
}

func resolvedExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, nil
}

func userUnitDir(home string) string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "systemd", "user")
	}
	return filepath.Join(home, ".config", "systemd", "user")
}

// nonPersistentPath reports whether exe sits in a location that is cleared on
// reboot or is a temporary build directory.
func nonPersistentPath(exe string) bool {
	for _, p := range []string{"/tmp/", "/var/tmp/", "/dev/shm/", "/run/", os.TempDir() + "/"} {
		if strings.HasPrefix(exe, p) {
			return true
		}
	}
	return strings.Contains(exe, "/go-build")
}

func renderUserUnit(kind, exe, home string, extra []string, delegate bool) string {
	args := "daemon --resurrect"
	if kind == "hub" {
		args = strings.TrimSpace("hub " + strings.Join(extra, " "))
	}
	// Same KillMode rule as the system unit: the daemon keeps applications
	// alive across its own restart, the hub has no children.
	killMode := "process"
	if kind == "hub" {
		killMode = "control-group"
	}
	return fmt.Sprintf(`[Unit]
Description=pm2go %s (user)

[Service]
Type=simple
WorkingDirectory=%s
Environment=PMGO_HOME=%s
ExecStart=%s %s
Restart=always
RestartSec=3
KillMode=%s
TimeoutStopSec=30
LimitNOFILE=65536
%s
[Install]
WantedBy=default.target
`, kind, workingDir(home), common.Home(), exe, args, killMode, delegateLine(delegate))
}

// workingDir is the unit's WorkingDirectory: the user's home directory.
func workingDir(home string) string { return home }

const busHelp = `systemd user manager is not reachable (Failed to connect to bus).
This usually means the shell has no user session (plain ssh without PAM
systemd, su, sudo -u, a container). Try:
  export XDG_RUNTIME_DIR=/run/user/$(id -u)
  export DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus
and make sure the user manager runs (loginctl enable-linger $USER starts it
without a login; as root: systemctl start user@$(id -u)).
pm2go does not fall back to a system unit; run "sudo pm2go startup" for that.`

func isBusError(out string) bool {
	return strings.Contains(out, "Failed to connect to bus") || strings.Contains(out, "No medium found") ||
		strings.Contains(out, "Failed to get D-Bus connection")
}

func cmdStartupUser(opts userStartupOpts, args []string, install bool) error {
	if startupGOOS != "linux" {
		return errors.New("systemd units are Linux only")
	}
	kind := "daemon"
	var extra []string
	if len(args) > 0 {
		kind, extra = args[0], args[1:]
	}
	if install && kind == "status" {
		return cmdStartupStatus(opts.user, extra)
	}
	if kind != "daemon" && kind != "hub" {
		return fmt.Errorf("unknown target %q, want daemon or hub", kind)
	}
	if !opts.user {
		return errors.New("--enable-linger only applies with --user")
	}
	name := unitName(kind)
	username, home, err := startupUser()
	if err != nil {
		return err
	}
	path := filepath.Join(userUnitDirFn(home), name)

	// Probe the user manager first so a missing bus leaves nothing half done.
	if out, err := runSystemctl("systemctl", "--user", "show-environment"); err != nil {
		if isBusError(out) {
			fmt.Println(busHelp)
			return errors.New("systemctl --user: Failed to connect to bus")
		}
		return fmt.Errorf("systemctl --user: %v: %s", err, strings.TrimSpace(out))
	}

	if !install {
		if out, err := runSystemctl("systemctl", "--user", "disable", "--now", name); err != nil {
			fmt.Printf("warning: systemctl --user disable --now %s: %v: %s\n", name, err, strings.TrimSpace(out))
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		_, _ = runSystemctl("systemctl", "--user", "daemon-reload")
		fmt.Println("removed", path)
		return nil
	}

	exe, err := startupExe()
	if err != nil {
		return err
	}
	if nonPersistentPath(exe) {
		fmt.Printf("warning: %s looks temporary or non-persistent; the unit stops working when it is removed. Install pm2go under ~/.local/bin and rerun.\n", exe)
	}
	unit := renderUnitDelegate(kind, exe, username, home, extra, true, needDelegate(kind, opts.forceDelegate))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		return err
	}
	for _, c := range [][]string{{"daemon-reload"}, {"enable", "--now", name}} {
		a := append([]string{"--user"}, c...)
		if out, err := runSystemctl("systemctl", a...); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(a, " "), err, strings.TrimSpace(out))
		}
	}
	fmt.Println("installed and started", name, "in", path)
	lingerCheck(username, opts.enableLinger)
	return nil
}

// lingerCheck reports lingering and, with enable, turns it on. Without
// lingering a user unit starts only after the user logs in.
func lingerCheck(username string, enable bool) {
	out, err := runSystemctl("loginctl", "show-user", username, "-p", "Linger")
	if err == nil && strings.Contains(out, "Linger=yes") {
		fmt.Println("lingering is on: the unit starts at boot")
		return
	}
	if enable {
		if out, err := runSystemctl("loginctl", "enable-linger", username); err != nil {
			fmt.Printf("warning: loginctl enable-linger %s failed: %s\nRun as root: loginctl enable-linger %s\n", username, strings.TrimSpace(out), username)
			return
		}
		fmt.Println("lingering enabled: the unit starts at boot")
		return
	}
	fmt.Printf("lingering is off: the unit starts only after %s logs in, not at boot.\nEnable it with: loginctl enable-linger %s   (or rerun with --enable-linger)\n", username, username)
}

func cmdStartupStatus(userMode bool, args []string) error {
	kind := "daemon"
	if len(args) > 0 {
		kind = args[0]
	}
	if kind != "daemon" && kind != "hub" {
		return fmt.Errorf("unknown target %q, want daemon or hub", kind)
	}
	name := unitName(kind)
	var pre []string
	where := "system"
	if userMode {
		pre = []string{"--user"}
		where = "user"
		if out, err := runSystemctl("systemctl", "--user", "show-environment"); err != nil && isBusError(out) {
			fmt.Println(busHelp)
			return errors.New("systemctl --user: Failed to connect to bus")
		}
	}
	// is-enabled and is-active exit non-zero for "disabled" and "inactive";
	// the text on stdout is the answer.
	enabled, _ := runSystemctl("systemctl", append(append([]string{}, pre...), "is-enabled", name)...)
	active, _ := runSystemctl("systemctl", append(append([]string{}, pre...), "is-active", name)...)
	exists := !strings.Contains(enabled, "not-found") && !strings.Contains(enabled, "No such file")
	fmt.Printf("unit:    %s (%s)\nexists:  %v\nenabled: %s\nactive:  %s\n", name, where, exists, firstLine(enabled), firstLine(active))
	jargs := append(append([]string{}, pre...), "-u", name, "-n", "10", "--no-pager")
	if out, err := runSystemctl("journalctl", jargs...); err == nil {
		fmt.Printf("journal:\n%s", out)
	} else {
		fmt.Printf("journal: unavailable (%s)\n", firstLine(out))
	}
	return nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return "unknown"
	}
	return s
}
