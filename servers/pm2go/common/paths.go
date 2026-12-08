package common

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
)

// Home returns the state directory: $PMGO_HOME, on Windows %ProgramData%\pm2go,
// elsewhere ~/.pm2go. The Windows service runs as LocalSystem, whose profile is
// not where an administrator's shell looks, so every Windows shell and the
// service share one machine-wide directory (docs/knowledge-base/pm2go-windows.md).
func Home() string {
	return homeDir(runtime.GOOS, os.Getenv, os.UserHomeDir)
}

func homeDir(goos string, getenv func(string) string, userHome func() (string, error)) string {
	if h := getenv("PMGO_HOME"); h != "" {
		return h
	}
	if goos == "windows" {
		if pd := getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "pm2go")
		}
	}
	u, err := userHome()
	if err != nil {
		return filepath.Join(os.TempDir(), "pm2go")
	}
	return filepath.Join(u, ".pm2go")
}

func LogsDir() string       { return filepath.Join(Home(), "logs") }
func SocketPath() string    { return filepath.Join(Home(), "rpc.sock") }
func SDKSocketPath() string { return filepath.Join(Home(), "sdk.sock") }
func PidFile() string       { return filepath.Join(Home(), "pm2go.pid") }
func DumpFile() string      { return filepath.Join(Home(), "dump.json") }
func StateFile() string     { return filepath.Join(Home(), "state.json") }
func DaemonLogFile() string { return filepath.Join(Home(), "pm2go.log") }

func EnsureDirs() error {
	if err := os.MkdirAll(LogsDir(), 0o755); err != nil {
		return err
	}
	return nil
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// SafeName makes a process name usable as a file name.
func SafeName(name string) string { return unsafeName.ReplaceAllString(name, "_") }
