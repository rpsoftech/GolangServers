//go:build !windows

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// fakeCreds replaces the credential layer: the daemon looks root, "deploy"
// is user 1234 with primary group 5678, and nothing is really switched. It
// records what would have been applied.
type fakeCreds struct {
	mu      sync.Mutex
	applied []credential
	chowned []string
}

func installFakeCreds(t *testing.T, euid int) *fakeCreds {
	t.Helper()
	f := &fakeCreds{}
	oldSup, oldEuid, oldLook, oldLookID, oldGrp, oldGrpID, oldList, oldChown, oldApply :=
		credSupported, credEuid, credLookup, credLookupID, credGroup, credGroupID, credGroupList, chownPath, applyCred
	t.Cleanup(func() {
		credSupported, credEuid, credLookup, credLookupID, credGroup, credGroupID, credGroupList, chownPath, applyCred =
			oldSup, oldEuid, oldLook, oldLookID, oldGrp, oldGrpID, oldList, oldChown, oldApply
	})
	deploy := &user.User{Uid: "1234", Gid: "5678", Username: "deploy", HomeDir: "/home/deploy"}
	credSupported = true
	credEuid = func() int { return euid }
	credLookup = func(n string) (*user.User, error) {
		if n == "deploy" {
			return deploy, nil
		}
		return nil, user.UnknownUserError(n)
	}
	credLookupID = func(id string) (*user.User, error) {
		if id == "1234" {
			return deploy, nil
		}
		return nil, user.UnknownUserIdError(0)
	}
	credGroup = func(n string) (*user.Group, error) {
		if n == "staff" {
			return &user.Group{Gid: "4242", Name: "staff"}, nil
		}
		return nil, user.UnknownGroupError(n)
	}
	credGroupID = func(id string) (*user.Group, error) {
		if id == "4242" {
			return &user.Group{Gid: "4242", Name: "staff"}, nil
		}
		return nil, user.UnknownGroupIdError(id)
	}
	credGroupList = func(*user.User) ([]string, error) { return []string{"5678", "77"}, nil }
	chownPath = func(p string, uid, gid int) error {
		f.mu.Lock()
		f.chowned = append(f.chowned, fmt.Sprintf("%s=%d:%d", filepath.Base(p), uid, gid))
		f.mu.Unlock()
		return nil
	}
	applyCred = func(_ *exec.Cmd, c *credential) error {
		f.mu.Lock()
		f.applied = append(f.applied, *c)
		f.mu.Unlock()
		return nil
	}
	return f
}

func readFileT(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestResolveCred(t *testing.T) {
	installFakeCreds(t, 0)
	cases := []struct {
		uid, gid     string
		uidN, gidN   uint32
		label        string
		groups       []uint32
		wantErr      string
		wantEnvHome  string
		wantNoUserEv bool
	}{
		{uid: "deploy", uidN: 1234, gidN: 5678, label: "deploy", groups: []uint32{5678, 77}, wantEnvHome: "/home/deploy"},
		{uid: "1234", uidN: 1234, gidN: 5678, label: "deploy", groups: []uint32{5678, 77}, wantEnvHome: "/home/deploy"},
		{uid: "deploy", gid: "staff", uidN: 1234, gidN: 4242, label: "deploy:staff", groups: []uint32{5678, 77, 4242}, wantEnvHome: "/home/deploy"},
		{uid: "deploy", gid: "4242", uidN: 1234, gidN: 4242, label: "deploy:staff", groups: []uint32{5678, 77, 4242}, wantEnvHome: "/home/deploy"},
		{uid: "999", uidN: 999, gidN: 999, label: "999", groups: []uint32{999}, wantNoUserEv: true},
		{gid: "staff", uidN: 0, gidN: 4242, label: "(daemon user):staff", groups: []uint32{4242}, wantNoUserEv: true},
		{uid: "ghost", wantErr: `uid "ghost"`},
		{uid: "deploy", gid: "nogroup", wantErr: `gid "nogroup"`},
	}
	for _, c := range cases {
		cred, err := resolveCred(common.AppConfig{UID: common.IDRef(c.uid), GID: common.IDRef(c.gid)})
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("uid=%q gid=%q: err = %v, want %q", c.uid, c.gid, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("uid=%q gid=%q: %v", c.uid, c.gid, err)
			continue
		}
		if cred.uid != c.uidN || cred.gid != c.gidN || cred.label != c.label || fmt.Sprint(cred.groups) != fmt.Sprint(c.groups) {
			t.Errorf("uid=%q gid=%q: got uid=%d gid=%d label=%q groups=%v", c.uid, c.gid, cred.uid, cred.gid, cred.label, cred.groups)
		}
		env := cred.env(map[string]bool{})
		if c.wantNoUserEv != (len(env) == 0) {
			t.Errorf("uid=%q: env = %v", c.uid, env)
		}
		if c.wantEnvHome != "" && env[0] != "HOME="+c.wantEnvHome {
			t.Errorf("uid=%q: env = %v", c.uid, env)
		}
	}
	if c, err := resolveCred(common.AppConfig{}); c != nil || err != nil {
		t.Fatalf("no uid and gid must mean no credential, got %v %v", c, err)
	}
	if env := (&credential{user: "u", home: "/h"}).env(map[string]bool{"HOME": true, "USER": true}); len(env) != 1 || env[0] != "LOGNAME=u" {
		t.Fatalf("keys the config sets are kept: %v", env)
	}
}

func TestResolveCredErrors(t *testing.T) {
	installFakeCreds(t, 1000)
	if _, err := resolveCred(common.AppConfig{UID: "deploy"}); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("non-root daemon: err = %v, want a root error", err)
	}
	credSupported = false
	if _, err := resolveCred(common.AppConfig{UID: "deploy"}); err == nil || !strings.Contains(err.Error(), "Linux") {
		t.Fatalf("unsupported platform: err = %v, want a Linux error", err)
	}
	if c, err := resolveCred(common.AppConfig{}); c != nil || err != nil {
		t.Fatal("an app without uid and gid must start everywhere")
	}
}

// Start reports credential errors to the caller; nothing is silently ignored.
func TestStartRejectsBadCredentials(t *testing.T) {
	m := testManager(t)
	installFakeCreds(t, 1000)
	cfg := shell(t, "nonroot", "true")
	cfg.UID = "deploy"
	if _, err := m.Start(common.StartParams{Config: cfg}); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("err = %v", err)
	}
	if len(m.List()) != 0 {
		t.Fatal("a rejected app must not be added")
	}
	installFakeCreds(t, 0)
	cfg.UID = "ghost"
	if _, err := m.Start(common.StartParams{Config: cfg}); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("unknown user: err = %v", err)
	}
}

func TestStartAppliesCredentialAndEnv(t *testing.T) {
	m := testManager(t)
	fake := installFakeCreds(t, 0)
	cfg := shell(t, "asuser", `echo "home=$HOME user=$USER logname=$LOGNAME"`)
	cfg.UID, cfg.GID = "deploy", "staff"
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "asuser", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped })
	if i.User != "deploy:staff" {
		t.Errorf("User = %q, want deploy:staff", i.User)
	}
	out := readFileT(t, i.OutLog)
	if strings.TrimSpace(out) != "home=/home/deploy user=deploy logname=deploy" {
		t.Errorf("env = %q", out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.applied) != 1 || fake.applied[0].uid != 1234 || fake.applied[0].gid != 4242 {
		t.Errorf("applied = %+v", fake.applied)
	}
	sort.Strings(fake.chowned)
	if want := "asuser-error.log=1234:4242 asuser-out.log=1234:4242"; strings.Join(fake.chowned, " ") != want {
		t.Errorf("chowned = %v, want %s", fake.chowned, want)
	}
}

// The config wins over the user's HOME, and env files win over the daemon env.
func TestEnvPrecedenceAndRestartPicksUpEdits(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "envp", `echo "A=$A B=$B C=$C D=$D N=$PMGO_NAME"; sleep 30`)
	dir := cfg.Cwd
	f1, f2 := filepath.Join(dir, "one.env"), filepath.Join(dir, "two.env")
	os.WriteFile(f1, []byte("A=file1\nB=file1\nC=file1\n"), 0o600)
	os.WriteFile(f2, []byte("B=file2\nC=file2\n"), 0o600)
	cfg.EnvFile = common.StringList{"one.env", f2} // relative to cwd, then absolute
	cfg.Env = map[string]string{"C": "config", "PMGO_NAME": "forged"}
	if _, err := m.Start(common.StartParams{Config: cfg, CLIEnv: []string{"A=daemon", "D=daemon", "B=daemon", "PATH=" + os.Getenv("PATH")}}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "envp", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	want := "A=file1 B=file2 C=config D=daemon N=envp\n" // daemon < env_file < env < PMGO_*
	eventually(t, 10e9, "first env line", func() bool { return readFileT(t, i.OutLog) == want })

	os.WriteFile(f2, []byte("B=edited\nC=file2\n"), 0o600) // edit between restarts
	if _, err := m.Restart("envp"); err != nil {
		t.Fatal(err)
	}
	want += "A=file1 B=edited C=config D=daemon N=envp\n"
	eventually(t, 10e9, "env file edit applied after restart", func() bool { return readFileT(t, i.OutLog) == want })
}

func TestMissingEnvFileShowsInStatus(t *testing.T) {
	m := testManager(t)
	cfg := shell(t, "noenv", "sleep 30")
	cfg.EnvFile = common.StringList{"missing.env"}
	cfg.MaxRestarts = 2
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "noenv", func(i common.ProcessInfo) bool { return i.Status == common.StatusErrored })
	if !strings.Contains(i.Error, "missing.env") || i.PID != 0 {
		t.Fatalf("Error = %q pid=%d, want the env file error and no process", i.Error, i.PID)
	}
	// Creating the file and starting again clears the error.
	os.WriteFile(filepath.Join(cfg.Cwd, "missing.env"), []byte("X=1\n"), 0o600)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i = waitFor(t, m, "noenv", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if i.Error != "" {
		t.Fatalf("Error = %q after a successful start", i.Error)
	}
}

func collectLogs(m *Manager) (get func() []common.LogLine) {
	var mu sync.Mutex
	var lines []common.LogLine
	m.SetHooks(nil, func(l common.LogLine) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	return func() []common.LogLine { mu.Lock(); defer mu.Unlock(); return append([]common.LogLine{}, lines...) }
}

const chatty = `i=0; while [ $i -lt 25 ]; do echo "inst$PMGO_INSTANCE_ID line$i"; echo "oops$PMGO_INSTANCE_ID line$i" >&2; i=$((i+1)); done`

func TestMergeLogsThreeInstancesEveryLineOnce(t *testing.T) {
	m := testManager(t)
	get := collectLogs(m)
	cfg := shell(t, "web", chatty)
	cfg.Instances, cfg.MergeLogs = 3, true
	cfg.Autorestart = new(bool)
	infos, err := m.Start(common.StartParams{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range infos {
		if filepath.Base(i.OutLog) != "web-out.log" || filepath.Base(i.ErrLog) != "web-error.log" || i.OutLog != infos[0].OutLog {
			t.Fatalf("merged logs must share one file pair, got %s and %s", i.OutLog, i.ErrLog)
		}
	}
	for n := 0; n < 3; n++ {
		waitFor(t, m, "web", func(common.ProcessInfo) bool { return true }) // first instance only; wait for all below
	}
	eventually(t, 20e9, "all instances stopped", func() bool {
		for _, i := range m.List() {
			if i.Status != common.StatusStopped {
				return false
			}
		}
		return true
	})
	for _, stream := range []string{"out", "err"} {
		var got []string
		for _, l := range get() {
			if l.Stream != stream {
				continue
			}
			if l.Name != "web" || l.Instance != -1 {
				t.Fatalf("line %+v must be attributed to the app with instance -1", l)
			}
			got = append(got, l.Line)
		}
		prefix := map[string]string{"out": "inst", "err": "oops"}[stream]
		var want []string
		for n := 0; n < 3; n++ {
			for k := 0; k < 25; k++ {
				want = append(want, fmt.Sprintf("%s%d line%d", prefix, n, k))
			}
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: got %d lines, want %d, each exactly once\n got: %v", stream, len(got), len(want), got)
		}
	}
	// The file holds the same 75 lines.
	file := strings.Fields(strings.TrimSpace(readFileT(t, infos[0].OutLog)))
	if n := len(file); n != 3*25*2 { // "instN lineK" is two fields
		t.Fatalf("file has %d fields, want %d", n, 3*25*2)
	}
}

// Without merge_logs every instance has its own files and its own attribution.
func TestSeparateLogsKeepInstances(t *testing.T) {
	m := testManager(t)
	get := collectLogs(m)
	cfg := shell(t, "split", chatty)
	cfg.Instances = 2
	cfg.Autorestart = new(bool)
	infos, err := m.Start(common.StartParams{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if infos[0].OutLog == infos[1].OutLog || filepath.Base(infos[1].OutLog) != "split-1-out.log" {
		t.Fatalf("default stays per instance, got %s and %s", infos[0].OutLog, infos[1].OutLog)
	}
	eventually(t, 20e9, "all instances stopped", func() bool {
		for _, i := range m.List() {
			if i.Status != common.StatusStopped {
				return false
			}
		}
		return true
	})
	perInst := map[int]int{}
	for _, l := range get() {
		if l.Stream == "out" {
			perInst[l.Instance]++
		}
	}
	if perInst[0] != 25 || perInst[1] != 25 || len(perInst) != 2 {
		t.Fatalf("lines per instance = %v, want 25 each", perInst)
	}
}

// An explicit out_file shared by several instances is followed once, too.
func TestSharedExplicitFileFollowedOnce(t *testing.T) {
	m := testManager(t)
	get := collectLogs(m)
	cfg := shell(t, "shared", `echo "hello from $PMGO_INSTANCE_ID"`)
	cfg.Instances = 3
	cfg.OutFile = filepath.Join(t.TempDir(), "all.log")
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20e9, "all stopped", func() bool {
		for _, i := range m.List() {
			if i.Status != common.StatusStopped {
				return false
			}
		}
		return true
	})
	n := 0
	for _, l := range get() {
		if l.Stream == "out" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("got %d out lines, want 3", n)
	}
}

// time and log_date_format never touch the files.
func TestTimestampsDoNotChangeFiles(t *testing.T) {
	var files [2]string
	for n, withTime := range []bool{false, true} {
		m := testManager(t)
		cfg := shell(t, "stamp", `printf 'one\ntwo\n'; echo err >&2`)
		cfg.Time, cfg.Autorestart = withTime, new(bool)
		if withTime {
			cfg.LogDateFormat = "15:04:05.000"
		}
		if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
			t.Fatal(err)
		}
		i := waitFor(t, m, "stamp", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped })
		files[n] = readFileT(t, i.OutLog) + "|" + readFileT(t, i.ErrLog)
		m.StopAll()
	}
	if files[0] != "one\ntwo\n|err\n" || files[0] != files[1] {
		t.Fatalf("log files differ with time on: %q vs %q", files[0], files[1])
	}
}

// The credential is part of the stored config, so a respawn after the daemon
// adopted the child resolves it again.
func TestCredentialSurvivesStateAndAdoption(t *testing.T) {
	m := testManager(t)
	installFakeCreds(t, 0)
	rec, _ := orphan(t, "adopted", "sleep 30")
	rec.Config.UID, rec.Config.GID = "deploy", "staff"
	rec.Config.EnvFile = common.StringList{"x.env"}
	writeState(t, 6, rec)
	if n := m.Adopt(); n != 1 {
		t.Fatalf("adopted %d", n)
	}
	i := waitFor(t, m, "adopted", func(i common.ProcessInfo) bool { return i.Status == common.StatusOnline })
	if i.Config.UID != "deploy" || i.Config.GID != "staff" || i.User != "deploy:staff" || len(i.Config.EnvFile) != 1 {
		t.Fatalf("adopted config lost its options: %+v user=%q", i.Config, i.User)
	}
}

// One real switch of user and group. It needs a Linux daemon running as root,
// for example `docker run --rm -v $PWD:/src -w /src golang go test ./servers/pm2go/daemon -run RealCredential`.
func TestRealCredentialRunsAsOtherUser(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("needs Linux and root")
	}
	m := testManager(t)
	home := os.Getenv("PMGO_HOME")
	os.Chmod(home, 0o755) // the unprivileged user must reach its working directory and the files
	cfg := shell(t, "real", `echo "uid=$(id -u) gid=$(id -g)"`)
	os.Chmod(cfg.Cwd, 0o755)
	cfg.UID, cfg.GID = "65534", "65534"
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatal(err)
	}
	i := waitFor(t, m, "real", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped })
	if got := strings.TrimSpace(readFileT(t, i.OutLog)); got != "uid=65534 gid=65534" {
		t.Fatalf("child ran as %q (error: %s)", got, i.Error)
	}
	st, err := os.Stat(i.OutLog)
	if err != nil {
		t.Fatal(err)
	}
	if uid := fileUID(st); uid != 65534 {
		t.Fatalf("log file is owned by %d, want 65534", uid)
	}
}

// The log files must exist when they are given to the app's user: chown of a
// missing file failed the first start of every uid/gid app.
func TestLogFilesExistBeforeChown(t *testing.T) {
	m := testManager(t)
	installFakeCreds(t, 0)
	var mu sync.Mutex
	var missing []string
	chownPath = func(p string, uid, gid int) error {
		if _, err := os.Stat(p); err != nil {
			mu.Lock()
			missing = append(missing, filepath.Base(p))
			mu.Unlock()
			return err
		}
		return nil
	}
	cfg := shell(t, "firstrun", `echo hi`)
	cfg.UID = "deploy"
	cfg.Autorestart = new(bool)
	if _, err := m.Start(common.StartParams{Config: cfg}); err != nil {
		t.Fatalf("first start of a uid app: %v", err)
	}
	waitFor(t, m, "firstrun", func(i common.ProcessInfo) bool { return i.Status == common.StatusStopped })
	mu.Lock()
	defer mu.Unlock()
	if len(missing) != 0 {
		t.Fatalf("chown ran before the files existed: %v", missing)
	}
}
