package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

const testPassword = "Sup3r-Secret-pw!"

// fakeSealer reverses the bytes after a check of the entropy: enough to prove
// that the plain text is not stored and that a file is bound to its account.
type fakeSealer struct{ fail error }

func (f fakeSealer) seal(plain, entropy []byte) ([]byte, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	out := append(append([]byte{}, entropy...), '|')
	for i := len(plain) - 1; i >= 0; i-- {
		out = append(out, plain[i]^0x5a)
	}
	return out, nil
}

func (f fakeSealer) open(sealed, entropy []byte) ([]byte, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	prefix := append(append([]byte{}, entropy...), '|')
	if !bytes.HasPrefix(sealed, prefix) {
		return nil, errors.New("wrong entropy")
	}
	body := sealed[len(prefix):]
	out := make([]byte, len(body))
	for i := range body {
		out[len(body)-1-i] = body[i] ^ 0x5a
	}
	return out, nil
}

func useFakeStore(t *testing.T, s credSealer) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "credentials")
	oldS, oldD, oldSec, oldG := runAsSealer, credDirFn, secureCredDir, runAsGOOS
	t.Cleanup(func() { runAsSealer, credDirFn, secureCredDir, runAsGOOS = oldS, oldD, oldSec, oldG })
	runAsSealer, credDirFn, secureCredDir, runAsGOOS = s, func() string { return dir }, func(string) error { return nil }, "windows"
	return dir
}

func TestCredentialStoreRoundTrip(t *testing.T) {
	dir := useFakeStore(t, fakeSealer{})
	if err := StoreCredential(`.\svcapp`, []byte(testPassword)); err != nil {
		t.Fatal(err)
	}
	if err := StoreCredential(`CORP\Deploy`, []byte("other-pw-1")); err != nil {
		t.Fatal(err)
	}
	a, _ := common.ParseAccount(`.\SVCAPP`) // the store ignores case
	pw, err := loadCredential(a)
	if err != nil || string(pw) != testPassword {
		t.Fatalf("load: %q %v", pw, err)
	}
	if ok, _ := HasCredential(`.\svcapp`); !ok {
		t.Fatal("HasCredential false after store")
	}
	names, err := ListCredentials()
	if err != nil || strings.Join(names, ",") != `.\svcapp,CORP\Deploy` {
		t.Fatalf("list: %v %v", names, err)
	}
	// no file holds the password or the other one in plain text
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if bytes.Contains(b, []byte(testPassword)) || bytes.Contains(b, []byte("other-pw-1")) {
			t.Fatalf("%s holds a plain password: %s", e.Name(), b)
		}
	}
	if had, err := DeleteCredential(`.\svcapp`); !had || err != nil {
		t.Fatalf("delete: %v %v", had, err)
	}
	if had, _ := DeleteCredential(`.\svcapp`); had {
		t.Fatal("second delete reported a credential")
	}
	if _, err := loadCredential(a); !errors.Is(err, ErrNoCredential) || !strings.Contains(err.Error(), "pm2go credential set") {
		t.Fatalf("load after delete: %v", err)
	}
}

func TestCredentialFileIsBoundToItsAccountAndDamageIsReported(t *testing.T) {
	useFakeStore(t, fakeSealer{})
	if err := StoreCredential(`.\one`, []byte(testPassword)); err != nil {
		t.Fatal(err)
	}
	one, _ := common.ParseAccount(`.\one`)
	two, _ := common.ParseAccount(`.\two`)
	data, err := os.ReadFile(credPath(one))
	if err != nil {
		t.Fatal(err)
	}
	// copied to the file of another account: refused, never opened as that account
	var f credFile
	_ = json.Unmarshal(data, &f)
	f.Key = two.Key()
	moved, _ := json.Marshal(f)
	if err := os.WriteFile(credPath(two), moved, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCredential(two); err == nil || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("a moved file must not open: %v", err)
	}
	for _, junk := range []string{"{", `{"key":"x"}`, `{"key":"` + one.Key() + `","sealed":"%%%"}`} {
		if err := os.WriteFile(credPath(one), []byte(junk), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadCredential(one); err == nil || !strings.Contains(err.Error(), "damaged") {
			t.Errorf("junk %q: %v", junk, err)
		}
	}
}

func TestStoreCredentialRefusals(t *testing.T) {
	useFakeStore(t, fakeSealer{})
	for name, c := range map[string]struct {
		account string
		pw      string
	}{
		"empty":    {`.\a`, ""},
		"nul":      {`.\a`, "a\x00b"},
		"long":     {`.\a`, strings.Repeat("x", maxPassword+1)},
		"badacct":  {`.\a:b`, "pw"},
		"builtin":  {`NT AUTHORITY\SYSTEM`, "pw"},
		"blankact": {"", "pw"},
	} {
		if err := StoreCredential(c.account, []byte(c.pw)); err == nil {
			t.Errorf("%s: stored", name)
		}
	}
	useFakeStore(t, fakeSealer{fail: errors.New("dpapi said no")})
	err := StoreCredential(`.\a`, []byte(testPassword))
	if err == nil || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("seal failure: %v", err)
	}
}

func TestStoreCredentialOutsideWindows(t *testing.T) {
	useFakeStore(t, nil) // no sealer, as on Linux and macOS
	if err := StoreCredential(`.\a`, []byte("pw")); !errors.Is(err, errRunAsPlatform) {
		t.Fatalf("err = %v", err)
	}
	if _, err := loadCredential(common.Account{Domain: ".", User: "a"}); !errors.Is(err, errRunAsPlatform) {
		t.Fatalf("load err = %v", err)
	}
}

func TestRunAsPreflight(t *testing.T) {
	has := func(set bool) func(string) (bool, error) {
		return func(string) (bool, error) { return set, nil }
	}
	cfg := common.AppConfig{Name: "api", RunAs: `.\svcapp`}
	if err := checkRunAs("windows", common.AppConfig{Name: "api"}, has(false)); err != nil {
		t.Fatalf("no run_as: %v", err)
	}
	if err := checkRunAs("windows", cfg, has(true)); err != nil {
		t.Fatalf("stored credential: %v", err)
	}
	err := checkRunAs("windows", cfg, has(false))
	if err == nil || !errors.Is(err, ErrNoCredential) || !strings.Contains(err.Error(), `pm2go credential set .\svcapp`) {
		t.Fatalf("missing credential: %v", err)
	}
	for _, goos := range []string{"linux", "darwin"} {
		err := checkRunAs(goos, cfg, has(true))
		if err == nil || !strings.Contains(err.Error(), "only supported on Windows") || !strings.Contains(err.Error(), "uid and gid") {
			t.Errorf("%s: %v", goos, err)
		}
	}
	if err := checkRunAs("windows", common.AppConfig{Name: "api", RunAs: "a:b"}, has(true)); err == nil {
		t.Fatal("bad account accepted")
	}
	// a monitor entry has no child, nothing to check
	if err := checkRunAs("linux", common.AppConfig{Name: "m", RunAs: `.\a`, MonitorOnly: true, Match: &common.MonitorMatch{Exe: "a.exe"}}, has(false)); err != nil {
		t.Fatalf("monitor entry: %v", err)
	}
}

func TestWindowsUidGidRefusalPointsToRunAs(t *testing.T) {
	err := unsupportedOnWindows("windows", common.AppConfig{Name: "a", Script: "x", UID: "1000"})
	if err == nil || !strings.Contains(err.Error(), "run_as") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveRunAsCredential(t *testing.T) {
	useFakeStore(t, fakeSealer{})
	c, err := resolveCred(common.AppConfig{Name: "a", RunAs: `corp\Deploy`, Env: map[string]string{"TEMP": `D:\t`}})
	if err != nil || c == nil {
		t.Fatalf("resolve: %v %v", c, err)
	}
	if c.winAccount != `corp\Deploy` || c.label != `corp\Deploy` || !c.explicit["TEMP"] {
		t.Fatalf("credential = %+v", c)
	}
	if got := c.env(map[string]bool{"APPDATA": true}); got != nil || !c.explicit["APPDATA"] {
		t.Fatalf("env = %v, explicit %v", got, c.explicit)
	}
	if err := c.chown("whatever"); err != nil {
		t.Fatalf("a Windows credential must not chown: %v", err)
	}
	runAsGOOS = "linux"
	if _, err := resolveCred(common.AppConfig{Name: "a", RunAs: `.\a`}); !errors.Is(err, errRunAsPlatform) {
		t.Fatalf("on linux: %v", err)
	}
}

func TestMergeUserEnv(t *testing.T) {
	env := []string{`Path=C:\Windows`, `USERPROFILE=C:\Windows\system32\config\systemprofile`, `temp=C:\Windows\TEMP`, `APPDATA=D:\mine`, "X=1"}
	user := []string{`USERPROFILE=C:\Users\svc`, `TEMP=C:\Users\svc\AppData\Local\Temp`, `APPDATA=C:\Users\svc\AppData\Roaming`, `Path=C:\other`, `COMPUTERNAME=H`}
	got := strings.Join(mergeUserEnv(env, user, map[string]bool{"appdata": true}), "\n")
	for _, want := range []string{`Path=C:\Windows`, `USERPROFILE=C:\Users\svc`, `TEMP=C:\Users\svc\AppData\Local\Temp`, `APPDATA=D:\mine`, "X=1"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	for _, bad := range []string{"systemprofile", `C:\Windows\TEMP`, `Roaming`, `C:\other`, "COMPUTERNAME"} {
		if strings.Contains(got, bad) {
			t.Errorf("unexpected %q in\n%s", bad, got)
		}
	}
}

// The password is not part of anything the daemon reports: the config, the
// process info (describe, jlist, the hub snapshot) and the errors.
func TestPasswordNeverInConfigInfoOrErrors(t *testing.T) {
	useFakeStore(t, fakeSealer{})
	if err := StoreCredential(`.\svcapp`, []byte(testPassword)); err != nil {
		t.Fatal(err)
	}
	cfg := common.AppConfig{Name: "api", Script: "x", RunAs: `.\svcapp`}
	m := NewManager()
	p := newProc(m, 1, 0, cfg, nil)
	info := p.info()
	if info.User != `.\svcapp` {
		t.Fatalf("user label = %q", info.User)
	}
	b, _ := json.Marshal(info)
	if bytes.Contains(b, []byte(testPassword)) || !bytes.Contains(b, []byte(`"run_as":".\\svcapp"`)) {
		t.Fatalf("info json: %s", b)
	}
	runAsSealer = fakeSealer{fail: errors.New("boom")}
	_, err := loadCredential(common.Account{Domain: ".", User: "svcapp"})
	if err == nil || strings.Contains(err.Error(), testPassword) {
		t.Fatalf("load error: %v", err)
	}
}

func TestStartBatchRefusesRunAsWithoutCredentialBeforeStartingAnything(t *testing.T) {
	useFakeStore(t, fakeSealer{})
	m := NewManager()
	a := common.AppConfig{Name: "ok", Script: "x"}
	b := common.AppConfig{Name: "needs", Script: "x", RunAs: `.\nobody`}
	ps := m.checkBatch([]common.AppConfig{a, b})
	if runtime.GOOS == "windows" {
		if len(ps) != 1 || ps[0].Key != "run_as" || !strings.Contains(ps[0].Msg, "pm2go credential set") {
			t.Fatalf("problems = %+v", ps)
		}
	} else if len(ps) != 1 || ps[0].Key != "run_as" || !strings.Contains(ps[0].Msg, "only supported on Windows") {
		t.Fatalf("problems = %+v", ps)
	}
	if len(m.List()) != 0 {
		t.Fatal("check created a process")
	}
}
