//go:build windows

package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

const sessionHelperEnv = "PMGO_SESSION_HELPER"

type sessionReport struct {
	Session          uint32
	Station, Desktop string
	User, Profile    string
}

// objectName names a window station or desktop.
func objectName(h uintptr) string {
	buf := make([]uint16, 128)
	var n uint32
	const uoiName = 2
	windows.NewLazySystemDLL("user32.dll").NewProc("GetUserObjectInformationW").Call(h, uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&n)))
	return windows.UTF16ToString(buf)
}

// runSessionHelper is the child of the user_session tests: it reports where it
// runs, prints one line, and leaves a file when it is asked to stop with
// Ctrl+Break. TestMain calls it. It must not wait in an init function: the Go
// runtime holds a console event back until every init has returned.
func runSessionHelper() {
	base := os.Getenv(sessionHelperEnv)
	if base == "" || len(os.Args) != 1 {
		return
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	user32 := windows.NewLazySystemDLL("user32.dll")
	st, _, _ := user32.NewProc("GetProcessWindowStation").Call()
	dt, _, _ := user32.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
	r := sessionReport{Station: objectName(st), Desktop: objectName(dt), Profile: os.Getenv("USERPROFILE")}
	r.Session, _ = sessionOf(os.Getpid())
	if u, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		r.User, _, _, _ = u.User.Sid.LookupAccount("")
	}
	b, _ := json.Marshal(r)
	os.Stdout.WriteString("hello from the session\n")
	_ = os.WriteFile(base+".tmp", b, 0o644)
	_ = os.Rename(base+".tmp", base+".json")
	select {
	case <-stop:
		_ = os.WriteFile(base+".bye", []byte("bye"), 0o644)
		os.Exit(0)
	case <-time.After(time.Hour):
		os.Exit(1)
	}
}

// sessionApp starts the helper with user_session and returns what it reported.
func sessionApp(t *testing.T, m *Manager, want string) (sessionReport, common.ProcessInfo, string) {
	t.Helper()
	dir := publicDir(t)
	exe := filepath.Join(dir, "app.exe")
	copyToPublic(t, winExe(t), exe)
	base := filepath.Join(dir, "app")
	autorestart := false
	cfg := common.AppConfig{Name: "desk", Script: exe, Cwd: dir, UserSession: want,
		Env: map[string]string{sessionHelperEnv: base}, Autorestart: &autorestart, KillTimeoutMs: 15_000}
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "app up in the session", func() bool {
		if i := winInfo(t, m, "desk"); i.Status == common.StatusErrored || i.Status == common.StatusStopped {
			t.Fatalf("the app did not start: status %s, exit %v, error %q", i.Status, i.ExitCode, i.Error)
		}
		return fileExists(base + ".json")
	})
	b, err := os.ReadFile(base + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var r sessionReport
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r, winInfo(t, m, "desk"), base
}

// From session 0 as LocalSystem, the situation of the pm2go service, to the
// desktop of the logged-in user. CI runs it through a scheduled task.
func TestWinUserSessionStartsOnTheDesktopOfTheUser(t *testing.T) {
	if own, err := sessionOf(os.Getpid()); err != nil || own != 0 {
		t.Skipf("runs in session %d (%v): this test needs session 0", own, err)
	}
	tok, _, err := sessionToken(common.AnyUserSession)
	if err != nil {
		t.Skipf("no user session on this host: %v", err)
	}
	u, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	name, domain, _, err := u.User.Sid.LookupAccount("")
	_ = tok.Close()
	if err != nil {
		t.Fatal(err)
	}
	m := winManager(t)
	useTestCtrlBreak(t)
	r, i, base := sessionApp(t, m, domain+`\`+name)
	t.Logf("report %+v", r)
	if r.Session == 0 || !strings.EqualFold(r.Station, "WinSta0") || !strings.EqualFold(r.Desktop, "Default") {
		t.Fatalf("the app is not on the user's desktop: %+v", r)
	}
	if !strings.EqualFold(r.User, name) || strings.Contains(strings.ToLower(r.Profile), "systemprofile") {
		t.Fatalf("the app ran as %q with profile %q, want %q", r.User, r.Profile, name)
	}
	winEventually(t, "output in the log", func() bool {
		b, _ := os.ReadFile(i.OutLog)
		return strings.Contains(string(b), "hello from the session")
	})
	if jobOf(i.PID) == nil {
		t.Error("the app is not in a job object")
	}
	if _, err := m.Stop("desk"); err != nil {
		t.Fatal(err)
	}
	if processAlive(i.PID) {
		t.Fatal("still running after stop")
	}
	if !fileExists(base + ".bye") {
		t.Error("the app was killed, it did not get Ctrl+Break")
	}
}

// A daemon started by hand in the user's own session needs no token.
func TestWinUserSessionOfTheDaemonItself(t *testing.T) {
	own, err := sessionOf(os.Getpid())
	if err != nil || own == 0 {
		t.Skipf("runs in session %d (%v)", own, err)
	}
	m := winManager(t)
	useTestCtrlBreak(t)
	r, _, base := sessionApp(t, m, common.AnyUserSession)
	if r.Session != own {
		t.Fatalf("session %d, want %d", r.Session, own)
	}
	if _, err := m.Stop("desk"); err != nil {
		t.Fatal(err)
	}
	if !fileExists(base + ".bye") {
		t.Error("the app was killed, it did not get Ctrl+Break")
	}
}

func TestWinUserSessionUnknownAccountIsAnError(t *testing.T) {
	_, _, err := sessionToken("pm2go-no-such-user")
	if err == nil || errors.Is(err, errNoUserSession) || !strings.Contains(err.Error(), "no account") {
		t.Fatalf("err = %v, want an error that waiting does not hide", err)
	}
}
