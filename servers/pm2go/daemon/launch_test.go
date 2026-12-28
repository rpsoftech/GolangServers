package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// fakeProgram makes an empty program that LookPath accepts.
func fakeProgram(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A program that only the user's PATH has must be found although the daemon (a
// service) does not have it in its own PATH.
func TestProgramIsFoundInTheAppsPath(t *testing.T) {
	daemonDir, userDir := t.TempDir(), t.TempDir()
	t.Setenv("PATH", daemonDir)
	want := fakeProgram(t, userDir, "tool")
	env := []string{"PATH=" + daemonDir, "PATH=relative" + string(os.PathListSeparator) + userDir}

	cmd := exec.Command("tool", "x")
	if cmd.Err == nil {
		t.Fatal("the test needs a program the daemon cannot find")
	}
	useEnvPath(cmd, env)
	if cmd.Err != nil || !strings.EqualFold(cmd.Path, want) {
		t.Fatalf("Path = %q err = %v, want %q", cmd.Path, cmd.Err, want)
	}

	// the app's PATH wins over the daemon's, and the daemon's is the fallback
	inDaemon := fakeProgram(t, daemonDir, "tool")
	cmd = exec.Command("tool")
	if useEnvPath(cmd, env); !strings.EqualFold(cmd.Path, want) {
		t.Fatalf("Path = %q, want the one of the app %q", cmd.Path, want)
	}
	cmd = exec.Command("tool")
	if useEnvPath(cmd, nil); cmd.Err != nil || !strings.EqualFold(cmd.Path, inDaemon) {
		t.Fatalf("fallback Path = %q err = %v, want %q", cmd.Path, cmd.Err, inDaemon)
	}
}

func TestEnvPathNameOnWindows(t *testing.T) {
	env := []string{`PATH=C:\a`, `Path=C:\b`}
	if got := envPath("windows", env); got != `C:\b` {
		t.Errorf("windows: %q", got)
	}
	if got := envPath("linux", env); got != `C:\a` {
		t.Errorf("linux: %q", got)
	}
}

func TestFindPython(t *testing.T) {
	const store = `C:\Users\x\AppData\Local\Microsoft\WindowsApps\python.exe`
	for _, c := range []struct {
		name, goos string
		have       map[string]string
		want       string
	}{
		{"windows has no python3", "windows", map[string]string{"python": `C:\Python310\python.exe`}, `C:\Python310\python.exe`},
		{"launcher before the Store alias", "windows", map[string]string{"python": store, "py": `C:\Windows\py.exe`}, `C:\Windows\py.exe`},
		{"only the Store alias", "windows", map[string]string{"python": store}, store},
		{"nothing on windows", "windows", nil, "python"},
		{"python3 first elsewhere", "linux", map[string]string{"python": "/usr/bin/python", "python3": "/usr/bin/python3"}, "/usr/bin/python3"},
		{"nothing on linux", "linux", nil, "python3"},
	} {
		if got := findPython(c.goos, func(n string) string { return c.have[n] }); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPythonAppsAreRecognised(t *testing.T) {
	for _, c := range []struct {
		cfg  common.AppConfig
		want bool
	}{
		{common.AppConfig{Script: "./main.py"}, true},
		{common.AppConfig{Script: "main.py", Interpreter: `C:\Users\A B\Python310\python.exe`}, true},
		{common.AppConfig{Script: "main.py", Interpreter: "/opt/venv/bin/python3.12"}, true},
		{common.AppConfig{Script: "main", Interpreter: "pythonw.exe"}, true},
		{common.AppConfig{Script: "python main.py"}, true},
		{common.AppConfig{Script: "py", Args: []string{"-3", "main.py"}}, true},
		{common.AppConfig{Script: "main.js"}, false},
		{common.AppConfig{Script: "main.js", Interpreter: "node"}, false},
		{common.AppConfig{Script: "python-exporter"}, false},
	} {
		if got := isPythonApp(c.cfg); got != c.want {
			t.Errorf("%q %q %q: %v", c.cfg.Interpreter, c.cfg.Script, c.cfg.Args, got)
		}
	}
	py := common.AppConfig{Script: "main.py"}
	if got := interpreterEnv("windows", py); !slices.Equal(got, []string{"PYTHONUNBUFFERED=1", "PYTHONIOENCODING=utf-8"}) {
		t.Errorf("windows env %q", got)
	}
	if got := interpreterEnv("linux", py); !slices.Equal(got, []string{"PYTHONUNBUFFERED=1"}) {
		t.Errorf("linux env %q", got)
	}
}

// pythonForTest returns a real Python. The Windows CI runner has one, so a
// missing Python fails there instead of skipping the test silently.
func pythonForTest(t *testing.T) string {
	t.Helper()
	p := scriptInterpreter("x.py", os.Environ())
	if out, err := exec.Command(p, "-c", "print(1)").CombinedOutput(); err != nil {
		if runtime.GOOS == "windows" && os.Getenv("CI") != "" {
			t.Fatalf("no working Python (%s): %v %s", p, err, out)
		}
		t.Skipf("no Python: %v", err)
	}
	return p
}

// A real Python script that stays up must show its output at once, also text
// outside the ANSI code page, when only the user's PATH has Python.
func TestPythonOutputReachesTheLogWhileRunning(t *testing.T) {
	py := pythonForTest(t)
	userPath := filepath.Dir(py)
	for _, mode := range []string{"default", "name", "full path"} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t)
			env := []string{"PATH=" + userPath}
			for _, kv := range os.Environ() {
				if k, _, _ := strings.Cut(kv, "="); !strings.EqualFold(k, "PATH") && !strings.HasPrefix(k, "PYTHON") {
					env = append(env, kv)
				}
			}
			t.Setenv("PATH", t.TempDir()) // the daemon has no Python
			dir := filepath.Join(t.TempDir(), "my app")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			src := "import time, sys\nprint('ready \u20b9 \U0001F680')\nprint('warn \u20b9', file=sys.stderr)\ntime.sleep(120)\n"
			if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := common.AppConfig{Name: "Py Server", Script: "./main.py", Cwd: dir}
			switch mode {
			case "name":
				cfg.Interpreter = strings.TrimSuffix(filepath.Base(py), ".exe")
			case "full path":
				cfg.Interpreter = py
			}
			if _, err := m.Start(common.StartParams{Config: cfg, CLIEnv: env}); err != nil {
				t.Fatal(err)
			}
			i := waitFor(t, m, "Py Server", func(i common.ProcessInfo) bool {
				return i.Status == common.StatusOnline || i.Status == common.StatusErrored
			})
			eventually(t, generous, "output in the logs, error: "+i.Error, func() bool {
				return strings.TrimSpace(readFileT(t, i.OutLog)) == "ready \u20b9 \U0001F680" &&
					strings.TrimSpace(readFileT(t, i.ErrLog)) == "warn \u20b9"
			})
			if i, _ := m.Describe("Py Server"); i[0].Status != common.StatusOnline || i[0].Restarts != 0 {
				t.Fatalf("status %s restarts %d", i[0].Status, i[0].Restarts)
			}
		})
	}
}

// The app's own setting wins over the default.
func TestPythonDefaultsCanBeOverridden(t *testing.T) {
	m := testManager(t)
	p := newProc(m, 1, 0, common.AppConfig{Name: "x", Script: "main.py", Env: map[string]string{"PYTHONUNBUFFERED": ""}}, nil)
	if got := renderEnv(childEnv(p), true); !slices.Contains(got, "PYTHONUNBUFFERED=") {
		t.Fatalf("env %q", got)
	}
}
