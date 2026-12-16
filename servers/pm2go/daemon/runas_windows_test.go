//go:build windows

package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Real run_as tests (Windows CI job). The store tests need nothing special.
// The logon and token tests create a local user with `net user`, which needs
// an administrator, and start a process with CreateProcessAsUser, which needs
// SeAssignPrimaryTokenPrivilege: a runner that does not hold it skips that
// test and says why (the privilege is part of LocalSystem, see the docs).

const runasHelperEnv = "PMGO_RUNAS_HELPER"

// A child started without arguments and with PMGO_RUNAS_HELPER set records who
// it runs as and waits for Ctrl+Break. init runs before TestMain, so the helper
// modes of winsup_windows_test.go stay untouched.
func init() {
	base := os.Getenv(runasHelperEnv)
	if base == "" || len(os.Args) != 1 {
		return
	}
	who := "?"
	if tu, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		if acct, dom, _, err := tu.User.Sid.LookupAccount(""); err == nil {
			who = dom + `\` + acct
		}
	}
	_ = os.WriteFile(base+".user", []byte(who), 0o644)
	_ = os.WriteFile(base+".profile", []byte(os.Getenv("USERPROFILE")), 0o644)
	_ = os.WriteFile(base+".up", []byte("up"), 0o644)
	time.Sleep(time.Hour) // ended by Ctrl+Break, the job or a kill (select {} would end with a deadlock error)
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func TestWinCredentialStoreSealsWithDPAPIAndRestrictsTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "credentials")
	oldDir := credDirFn
	credDirFn = func() string { return dir }
	t.Cleanup(func() { credDirFn = oldDir })

	pw := "Pw-" + randHex(t, 6)
	if err := StoreCredential(`.\svcapp`, []byte(pw)); err != nil {
		t.Fatal(err)
	}
	a, _ := common.ParseAccount(`.\svcapp`)
	got, err := loadCredential(a)
	if err != nil || string(got) != pw {
		t.Fatalf("load: %q %v", got, err)
	}
	raw, _ := os.ReadFile(credPath(a))
	if strings.Contains(string(raw), pw) {
		t.Fatal("the file holds the plain password")
	}
	// bound to the account: another entropy does not open it
	sealed, err := runAsSealer.seal([]byte(pw), []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runAsSealer.open(sealed, []byte("two")); err == nil {
		t.Fatal("DPAPI opened a blob with the wrong entropy")
	}
	// the directory has a protected DACL with SYSTEM and Administrators only
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	ctl, _, _ := sd.Control()
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if ctl&windows.SE_DACL_PROTECTED == 0 || dacl.AceCount != 2 {
		t.Fatalf("directory DACL: protected=%v aces=%d, want protected with 2 entries", ctl&windows.SE_DACL_PROTECTED != 0, dacl.AceCount)
	}
}

// localUser creates a local account for the test and removes it afterwards.
func localUser(t *testing.T) (name, password string) {
	t.Helper()
	name, password = "pm2gort"+randHex(t, 3), "Pw!"+randHex(t, 8)+"Aa1"
	if out, err := exec.Command("net", "user", name, password, "/add", "/y").CombinedOutput(); err != nil {
		t.Skipf("cannot create a local user (needs an administrator): %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("net", "user", name, "/delete").Run() })
	// A plain local user may not log on as a batch job. Performance Log Users
	// holds that right in the default policy (the same step an operator takes).
	if out, err := exec.Command("net", "localgroup", "Performance Log Users", name, "/add").CombinedOutput(); err != nil {
		t.Skipf("cannot give the test user the batch logon right: %v: %s", err, out)
	}
	return name, password
}

func TestWinLogonErrorsNameTheCauseAndNeverThePassword(t *testing.T) {
	name, pw := localUser(t)
	a := common.Account{Domain: ".", User: name}
	tok, err := logonUser(a, []byte(pw))
	if err != nil {
		t.Skipf("logon of a fresh local account failed on this runner: %v", err)
	}
	_ = tok.Close()
	wrong := "Wrong-" + randHex(t, 6)
	_, err = logonUser(a, []byte(wrong))
	if err == nil || !strings.Contains(err.Error(), "wrong") {
		t.Fatalf("wrong password: %v", err)
	}
	if strings.Contains(err.Error(), wrong) || strings.Contains(err.Error(), pw) {
		t.Fatalf("the error holds a password: %v", err)
	}
}

// publicDir is a directory every account can use: the test binary and the
// files it writes must be reachable for the new user.
func publicDir(t *testing.T) string {
	t.Helper()
	root := os.Getenv("PUBLIC")
	if root == "" {
		t.Skip("no PUBLIC directory")
	}
	dir := filepath.Join(root, "pm2go-runas-"+randHex(t, 4))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if out, err := exec.Command("icacls", dir, "/grant", "*S-1-1-0:(OI)(CI)F").CombinedOutput(); err != nil {
		t.Skipf("cannot open %s to every account: %v: %s", dir, err, out)
	}
	return dir
}

func copyToPublic(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
}

func TestWinRunAsStartsAsTheAccountAndStops(t *testing.T) {
	name, pw := localUser(t)
	m := winManager(t) // PMGO_HOME in a temp dir: the credential store lives there
	if err := StoreCredential(name, []byte(pw)); err != nil {
		t.Fatal(err)
	}
	useTestCtrlBreak(t)
	dir := publicDir(t)
	exe := filepath.Join(dir, "app.exe")
	copyToPublic(t, winExe(t), exe)
	base := filepath.Join(dir, "app")
	autorestart := false
	cfg := common.AppConfig{Name: "asuser", Script: exe, Cwd: dir, RunAs: `.\` + name,
		Env:         map[string]string{runasHelperEnv: base},
		Autorestart: &autorestart, KillTimeoutMs: 4000,
		StopCommand: `whoami > "` + base + `.stopwho"`}
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	var started bool
	winEventually(t, "app up as the account", func() bool {
		if fileExists(base + ".up") {
			started = true
			return true
		}
		i := winInfo(t, m, "asuser")
		if strings.Contains(i.Error, "SeAssignPrimaryTokenPrivilege") {
			t.Skipf("this runner does not hold the privilege to start a process as another account: %q", i.Error)
		}
		if i.Status == common.StatusErrored {
			t.Fatalf("the app did not start: status %s, error %q", i.Status, i.Error)
		}
		return false
	})
	if !started {
		t.Fatal("not started")
	}
	who, _ := os.ReadFile(base + ".user")
	if !strings.HasSuffix(strings.ToLower(string(who)), `\`+strings.ToLower(name)) {
		t.Fatalf("the app ran as %q, want the account %q", who, name)
	}
	// The profile of a fresh account does not exist yet and is not loaded, so
	// the path is the default one; what matters is that it is not the daemon's.
	if prof, _ := os.ReadFile(base + ".profile"); len(prof) == 0 || strings.Contains(strings.ToLower(string(prof)), "systemprofile") {
		t.Fatalf("USERPROFILE of the app is %q, want the account's, not the daemon's", prof)
	}
	info := winInfo(t, m, "asuser")
	if info.User != `.\`+name {
		t.Fatalf("user label %q", info.User)
	}
	if b, _ := json_(info); strings.Contains(b, pw) {
		t.Fatal("process info holds the password")
	}
	pid := info.PID
	if _, err := m.Stop("asuser"); err != nil {
		t.Fatal(err)
	}
	if processAlive(pid) {
		t.Fatal("app still running after stop")
	}
	if b, _ := os.ReadFile(base + ".stopwho"); !strings.Contains(strings.ToLower(string(b)), strings.ToLower(name)) {
		t.Fatalf("the stop command ran as %q, want the account %q", b, name)
	}
	// restart works with the stored credential
	_ = os.Remove(base + ".up")
	if _, err := m.Restart("asuser"); err != nil {
		t.Fatal(err)
	}
	winEventually(t, "app up again", func() bool { return fileExists(base + ".up") })
	if _, err := m.Stop("asuser"); err != nil {
		t.Fatal(err)
	}
}

func TestWinRunAsWithoutAStoredCredentialIsRefusedAtStart(t *testing.T) {
	m := winManager(t)
	cfg, _ := winCfg(t, "nocred", "sleep", nil)
	cfg.RunAs = `.\nobody`
	_, err := m.Start(common.StartParams{Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "pm2go credential set") {
		t.Fatalf("err = %v", err)
	}
	if len(m.List()) != 0 {
		t.Fatal("a refused app must not be added")
	}
}

func json_(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}
