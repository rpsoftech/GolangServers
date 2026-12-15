package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Windows service for the daemon and the agent (issue #225,
// docs/knowledge-base/pm2go-windows.md). This file holds what is the same on
// every OS and is unit tested everywhere: the service definition and the
// argument handling. The Service Control Manager calls are in
// winservice_windows.go.

// defaultWindowsServiceName is the name of the service `pm2go startup` registers.
// PM2GO_SERVICE_NAME overrides it (the CI test registers a throw-away service).
const defaultWindowsServiceName = "pm2go"

func windowsServiceName() string {
	if n := strings.TrimSpace(os.Getenv("PM2GO_SERVICE_NAME")); n != "" {
		return n
	}
	return defaultWindowsServiceName
}

// winServiceSpec is the service as it is registered.
type winServiceSpec struct {
	Name        string
	Display     string
	Description string
	Exe         string   // full path of pm2go.exe
	Args        []string // arguments after the exe
	Env         []string // KEY=VALUE written to the service's Environment value
	// Account is the Windows account the service runs as. Empty means LocalSystem.
	Account string
	// Restart delays after the first, second and every later failure; the failure
	// counter resets after ResetAfter.
	Restart    [3]time.Duration
	ResetAfter time.Duration
}

// newWinServiceSpec builds the definition. explicitHome is the PMGO_HOME the
// caller set on purpose; it is stored in the service environment so the service
// and the administrator's shell use the same directory. Without it both use
// %ProgramData%\pm2go.
func newWinServiceSpec(name, exe, explicitHome string) winServiceSpec {
	s := winServiceSpec{
		Name:        name,
		Display:     "pm2go process manager",
		Description: "pm2go daemon and agent: watches applications and services on this host and reports to the pm2go hub.",
		Exe:         exe,
		Args:        []string{"daemon", "--resurrect"},
		Restart:     [3]time.Duration{5 * time.Second, 5 * time.Second, 30 * time.Second},
		ResetAfter:  24 * time.Hour,
	}
	if explicitHome != "" {
		s.Env = []string{"PMGO_HOME=" + explicitHome}
	}
	return s
}

// BinaryPath is the command line stored in the service: every part is quoted
// when it has a space, so `C:\Program Files\pm2go\pm2go.exe` works.
func (s winServiceSpec) BinaryPath() string {
	parts := append([]string{s.Exe}, s.Args...)
	for i, p := range parts {
		if strings.ContainsAny(p, " \t\"") {
			parts[i] = `"` + strings.ReplaceAll(p, `"`, `\"`) + `"`
		}
	}
	return strings.Join(parts, " ")
}

var errNotWindows = errors.New("the Windows service is only available on Windows")

// errNotElevated is the message for a shell without administrator rights.
var errNotElevated = errors.New("pm2go startup needs an elevated shell: open PowerShell with \"Run as administrator\" and run the command again")

// windowsStartupAction is what `pm2go startup` or `unstartup` does on Windows.
type windowsStartupAction int

const (
	winInstall windowsStartupAction = iota
	winRemove
	winStatus
)

// parseWindowsStartup maps the arguments of startup and unstartup. The hub does
// not run on Windows.
func parseWindowsStartup(args []string, install bool) (windowsStartupAction, error) {
	for _, a := range args {
		switch a {
		case "--user", "--enable-linger", "--delegate":
			return 0, fmt.Errorf("startup %s is not supported on Windows: it installs a systemd user unit. On Windows `pm2go startup` registers one machine-wide service (run it from an elevated shell)", a)
		}
	}
	kind, rest := "daemon", args
	if len(args) > 0 {
		kind, rest = args[0], args[1:]
	}
	if kind == "status" && install {
		if len(rest) > 0 {
			return 0, errors.New("startup status takes no arguments on Windows")
		}
		return winStatus, nil
	}
	switch kind {
	case "daemon":
	case "hub":
		return 0, errors.New("the hub does not run on Windows: run it on Linux (the Windows service is the daemon and agent only)")
	default:
		return 0, fmt.Errorf("unknown target %q, want daemon", kind)
	}
	if len(rest) > 0 {
		return 0, fmt.Errorf("startup on Windows takes no options (got %q); the service always runs `daemon --resurrect` as LocalSystem", strings.Join(rest, " "))
	}
	if install {
		return winInstall, nil
	}
	return winRemove, nil
}

// cmdStartupWindows is startup (install=true) and unstartup on Windows.
func cmdStartupWindows(args []string, install bool) error {
	act, err := parseWindowsStartup(args, install)
	if err != nil {
		return err
	}
	name := windowsServiceName()
	switch act {
	case winStatus:
		return winServiceStatusCmd(name)
	case winRemove:
		return winServiceRemove(name)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return winServiceInstall(newWinServiceSpec(name, exe, os.Getenv("PMGO_HOME")))
}
