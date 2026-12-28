package daemon

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Finding the program of an app and the defaults of a Python app. See
// docs/knowledge-base/pm2go-python.md.

// envPath returns PATH of an environment (the last entry wins, as in exec).
// Windows calls the variable Path and ignores its case.
func envPath(goos string, env []string) string {
	path := ""
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if ok && (k == "PATH" || goos == "windows" && strings.EqualFold(k, "PATH")) {
			path = v
		}
	}
	return path
}

// lookPathEnv finds a bare program name in the PATH of env and returns "" when
// it is not there. Relative PATH entries are skipped, like os/exec does.
func lookPathEnv(name string, env []string) string {
	for _, dir := range filepath.SplitList(envPath(runtime.GOOS, env)) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return p
		}
	}
	return ""
}

// useEnvPath makes cmd run the program its own environment finds first.
// exec.Command searches the PATH of the daemon, which is the wrong one: the
// daemon is often a service with the machine PATH only, while Python and Node
// are installed for one user. The CLI checked the name with the user's PATH.
// The daemon's PATH stays the fallback.
func useEnvPath(cmd *exec.Cmd, env []string) {
	if len(cmd.Args) == 0 || filepath.Base(cmd.Args[0]) != cmd.Args[0] {
		return // a path, not a name
	}
	if p := lookPathEnv(cmd.Args[0], env); p != "" {
		cmd.Path, cmd.Err = p, nil
	}
}

// pythonNames are the programs tried for a .py script without an interpreter.
// The Windows installer creates python.exe (and the py launcher), never
// python3.exe.
func pythonNames(goos string) []string {
	if goos == "windows" {
		return []string{"python", "py", "python3"}
	}
	return []string{"python3", "python"}
}

// isStoreAlias is true for a program in ...\Microsoft\WindowsApps. Windows
// puts a python.exe there that only opens the Microsoft Store (exit code 9009).
func isStoreAlias(path string) bool {
	return strings.Contains(strings.ToLower(strings.ReplaceAll(path, "/", `\`)), `\microsoft\windowsapps\`)
}

// findPython picks the interpreter of a .py script: the first name found by
// look, a real install before a Store alias, else the first name so that the
// start fails with a clear "not found".
func findPython(goos string, look func(string) string) string {
	names := pythonNames(goos)
	alias := ""
	for _, n := range names {
		p := look(n)
		if p == "" {
			continue
		}
		if !isStoreAlias(p) {
			return p
		}
		if alias == "" {
			alias = p
		}
	}
	if alias != "" {
		return alias
	}
	return names[0]
}

// scriptInterpreter is the program that runs the script by its extension, or "".
func scriptInterpreter(script string, env []string) string {
	i := detectInterpreter(script)
	if i != pythonInterpreter {
		return i
	}
	return findPython(runtime.GOOS, func(name string) string {
		if p := lookPathEnv(name, env); p != "" {
			return p
		}
		p, err := exec.LookPath(name)
		if err != nil {
			return ""
		}
		return p
	})
}

// pythonProgram matches python, python3.10, pythonw, pypy3 and the py launcher.
var pythonProgram = regexp.MustCompile(`^(py|(python|pypy)[0-9.]*w?)$`)

// isPythonApp is true when the app is started through a Python interpreter.
func isPythonApp(cfg common.AppConfig) bool {
	prog := cfg.Interpreter
	if prog == "" {
		prog = cfg.Script
		if len(cfg.Args) == 0 { // may be a command line: python main.py
			if f := strings.Fields(cfg.Script); len(f) > 0 {
				prog = f[0]
			}
		}
		if strings.EqualFold(filepath.Ext(cfg.Script), ".py") {
			return true
		}
	}
	prog = strings.ToLower(strings.Trim(prog, `"'`))
	prog = strings.TrimSuffix(prog[strings.LastIndexAny(prog, `/\`)+1:], ".exe")
	return pythonProgram.MatchString(prog)
}

// interpreterEnv returns default variables for the app's interpreter. They come
// first in the environment, so every other source overrides them.
//
// Python buffers stdout in blocks when it is a file, so a long running script
// shows nothing in the log for a long time (PM2 sets PYTHONUNBUFFERED too). On
// Windows it also writes a file in the ANSI code page: print of any other
// character raises UnicodeEncodeError, and pm2go reads logs as UTF-8.
func interpreterEnv(goos string, cfg common.AppConfig) []string {
	if !isPythonApp(cfg) {
		return nil
	}
	env := []string{"PYTHONUNBUFFERED=1"}
	if goos == "windows" {
		env = append(env, "PYTHONIOENCODING=utf-8")
	}
	return env
}
