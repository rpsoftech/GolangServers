package daemon

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Parts of Windows supervision that need no Win32 call, so they build and are
// tested on every OS. The Win32 parts are in job_windows.go, ctrlbreak_windows.go
// and procinfo_windows.go. See docs/knowledge-base/pm2go-windows.md.

// unsupportedOnWindows lists the options a Windows host cannot honour, as one
// error that names every offending key. goos is a parameter so the check runs
// in tests on any OS; production passes runtime.GOOS.
func unsupportedOnWindows(goos string, cfg common.AppConfig) error {
	if goos != "windows" || cfg.IsMonitor() {
		return nil
	}
	var keys []string
	add := func(on bool, key, why string) {
		if on {
			keys = append(keys, key+" ("+why+")")
		}
	}
	add(cfg.Listen != "" || cfg.ListenNetwork != "", "listen", "a shared listening socket needs inherited descriptors, which Windows cannot pass")
	add(cfg.WaitReady, "wait_ready", "readiness is reported through an inherited descriptor")
	add(cfg.UID != "" || cfg.GID != "", "uid/gid", "dropping to another user is Linux only; use run_as to run as another Windows account")
	add(cfg.MemoryLimit != "" || cfg.CPULimit != 0 || cfg.PidsLimit != 0, "memory_limit/cpu_limit/pids_limit", "cgroup limits are Linux only; max_memory_restart works on Windows")
	if len(keys) == 0 {
		return nil
	}
	return fmt.Errorf("%q: not supported on Windows: %s", cfg.Name, strings.Join(keys, "; "))
}

// platformUnsupported is unsupportedOnWindows for the running OS.
func platformUnsupported(cfg common.AppConfig) error {
	if err := unsupportedOnWindows(runtime.GOOS, cfg); err != nil {
		return err
	}
	if err := userSessionPreflight(cfg); err != nil {
		return err
	}
	return runAsPreflight(cfg) // run_as: right system, credential stored
}

// windowsInterpreter picks the program that runs a script by its extension:
// batch files through cmd.exe, PowerShell scripts through powershell.exe.
// Other files (including .exe) run directly.
func windowsInterpreter(script string) (exe string, pre []string) {
	switch strings.ToLower(filepath.Ext(script)) {
	case ".bat", ".cmd":
		return "cmd.exe", []string{"/d", "/c"}
	case ".ps1":
		return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File"}
	}
	return "", nil
}

// windowsExitNames names the NTSTATUS codes a crashed Windows program exits
// with, so a crash shows as "0xC0000005 (access violation)" and not 3221225477.
var windowsExitNames = map[uint32]string{
	0xC0000005: "access violation",
	0xC0000094: "integer divide by zero",
	0xC00000FD: "stack overflow",
	0xC000001D: "illegal instruction",
	0xC0000135: "a required DLL was not found",
	0xC0000142: "DLL initialisation failed",
	0xC0000374: "heap corruption",
	0xC0000409: "stack buffer overrun (fast fail)",
	0xC000013A: "stopped by Ctrl+C or Ctrl+Break",
	0xC0000017: "not enough memory",
	0xC0000022: "access denied",
	0x40010004: "debugger terminated the process",
}

// exitNamesOn is true on Windows; tests switch it to check the naming on any OS.
var exitNamesOn = runtime.GOOS == "windows"

// exitCodeName describes a Windows exit code: the name for a well-known
// status, the hex form for any other status code (high bit set), and "" for an
// ordinary small exit code.
func exitCodeName(code int) string {
	if !exitNamesOn || code < 0 || code <= 0xFFFF {
		return ""
	}
	u := uint32(code)
	if name, ok := windowsExitNames[u]; ok {
		return fmt.Sprintf("0x%08X (%s)", u, name)
	}
	return fmt.Sprintf("0x%08X", u)
}

// procParent is one row of a process snapshot.
type procParent struct{ pid, parent int }

// descendantsOf returns root and every process below it, children after their
// parents. A parent id that was reused by an unrelated process cannot be told
// apart here; the Job Object is the exact answer and this walk is only the
// fallback when a process could not be put in a job.
func descendantsOf(root int, all []procParent) []int {
	kids := map[int][]int{}
	for _, p := range all {
		if p.pid != p.parent {
			kids[p.parent] = append(kids[p.parent], p.pid)
		}
	}
	out := []int{root}
	seen := map[int]bool{root: true}
	for i := 0; i < len(out); i++ {
		for _, k := range kids[out[i]] {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// fsRetry runs op again when it fails with an error the platform treats as
// transient. Antivirus scanners and indexers open files for a short time on
// Windows and make rename, remove and truncate fail with a sharing violation.
// It waits 20 ms, doubling up to 500 ms, for at most 16 tries (about 6 s).
func fsRetry(op func() error) error {
	return retryWith(op, isTransientFSError, 16, 20*time.Millisecond, 500*time.Millisecond)
}

func retryWith(op func() error, transient func(error) bool, tries int, first, ceiling time.Duration) error {
	delay := first
	var err error
	for i := 0; i < tries; i++ {
		if err = op(); err == nil || !transient(err) {
			return err
		}
		if i < tries-1 {
			time.Sleep(delay)
			delay = min(delay*2, ceiling)
		}
	}
	return err
}

// escapeWinArg quotes one argument by the rules every Windows C runtime uses
// to split a command line: backslashes only count before a quote.
func escapeWinArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		switch c {
		case '\\':
			slashes++
			b.WriteRune(c)
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			b.WriteRune(c)
			slashes = 0
		default:
			slashes = 0
			b.WriteRune(c)
		}
	}
	b.WriteString(strings.Repeat(`\`, slashes)) // the closing quote must not be escaped
	b.WriteByte('"')
	return b.String()
}

// batchCmdLine is the command line that runs a batch file through cmd.exe.
// The whole line after /c is wrapped in one more pair of quotes, which /s tells
// cmd to strip; without that, cmd mangles a quoted path with spaces.
func batchCmdLine(script string, args []string) string {
	parts := []string{escapeWinArg(script)}
	for _, a := range args {
		parts = append(parts, escapeWinArg(a))
	}
	return `/d /s /c "` + strings.Join(parts, " ") + `"`
}

// isBatchScript is true for .bat and .cmd files.
func isBatchScript(script string) bool {
	e := strings.ToLower(filepath.Ext(script))
	return e == ".bat" || e == ".cmd"
}
