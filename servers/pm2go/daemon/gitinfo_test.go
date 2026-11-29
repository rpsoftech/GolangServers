package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func gitAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

// gitRun runs git in dir with a fixed identity and no global config.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=Ada Dev", "GIT_AUTHOR_EMAIL=ada@example.com",
		"GIT_COMMITTER_NAME=Ada Dev", "GIT_COMMITTER_EMAIL=ada@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) string {
	t.Helper()
	gitAvailable(t)
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	commitFile(t, dir, "a.txt", "one", "first commit")
	return dir
}

func commitFile(t *testing.T, dir, name, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", name)
	gitRun(t, dir, "commit", "-q", "-m", msg)
}

func TestCollectGitReadsCheckout(t *testing.T) {
	dir := newRepo(t)
	gitRun(t, dir, "remote", "add", "origin", "https://user:s3cret-token@example.com/org/app.git?x=1")
	want := gitRun(t, dir, "rev-parse", "HEAD")
	g := collectGit(dir)
	if g == nil {
		t.Fatal("no git info for a repository")
	}
	if g.Revision != want || g.Branch != "main" || g.Subject != "first commit" || g.Author != "Ada Dev" {
		t.Fatalf("unexpected info: %+v", g)
	}
	if g.CommittedAt == 0 || time.Since(time.UnixMilli(g.CommittedAt)) > time.Hour {
		t.Fatalf("committed_at = %d", g.CommittedAt)
	}
	if g.Dirty {
		t.Fatal("clean checkout reported dirty")
	}
	if strings.Contains(g.Remote, "s3cret") || strings.Contains(g.Remote, "user") || g.Remote != "https://example.com/org/app.git" {
		t.Fatalf("remote not sanitized: %q", g.Remote)
	}
}

func TestCollectGitDirtyAndNewCommit(t *testing.T) {
	dir := newRepo(t)
	first := collectGit(dir)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if g := collectGit(dir); !g.Dirty || g.Revision != first.Revision {
		t.Fatalf("modified tracked file: %+v", g)
	}
	// untracked files (logs, build output) do not make a checkout dirty
	gitRun(t, dir, "checkout", "-q", "a.txt")
	if err := os.WriteFile(filepath.Join(dir, "debug.log"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if g := collectGit(dir); g.Dirty {
		t.Fatalf("untracked file made the checkout dirty: %+v", g)
	}
	commitFile(t, dir, "b.txt", "two", "second commit")
	g := collectGit(dir)
	if g.Revision == first.Revision || g.Subject != "second commit" {
		t.Fatalf("new commit not seen: %+v", g)
	}
}

func TestCollectGitQuietOutsideRepo(t *testing.T) {
	gitAvailable(t)
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir)) // never find a repository above the temp dir
	if g := collectGit(dir); g != nil {
		t.Fatalf("plain directory: %+v", g)
	}
	empty := t.TempDir()
	gitRun(t, empty, "init", "-q")
	if g := collectGit(empty); g != nil {
		t.Fatalf("repository without commits: %+v", g)
	}
	if g := collectGit(filepath.Join(dir, "missing")); g != nil {
		t.Fatalf("missing directory: %+v", g)
	}
}

func TestCollectGitWithoutGitBinary(t *testing.T) {
	old := gitBin
	defer func() { gitBin = old }()
	gitBinOnce.Do(func() {}) // keep the lookup from overwriting the value below
	gitBin = ""
	if g := collectGit(t.TempDir()); g != nil {
		t.Fatalf("no git binary: %+v", g)
	}
}

// A repository may configure code that git runs on status (fsmonitor) or on
// commit (hooks). Collection must not run any of it.
func TestCollectGitDoesNotRunRepoCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir := newRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "config", "core.fsmonitor", script)
	gitRun(t, dir, "config", "core.hooksPath", filepath.Dir(script))
	if g := collectGit(dir); g == nil {
		t.Fatal("no git info")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("repository code ran during collection")
	}
}

func TestGitCacheRefreshesOnInvalidateAndTTL(t *testing.T) {
	var calls atomic.Int32
	c := &gitInfoCache{ttl: time.Hour, m: map[string]*gitEntry{}, collect: func(dir string) *common.GitInfo {
		return &common.GitInfo{Revision: "rev" + string(rune('0'+calls.Add(1)))}
	}}
	waitRev := func(want string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if g := c.get("/some/dir"); g != nil && g.Revision == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("revision %s never appeared", want)
	}
	if g := c.get("/some/dir"); g != nil && g.Revision != "rev1" {
		t.Fatalf("first get = %+v", g)
	}
	waitRev("rev1")
	for i := 0; i < 20; i++ { // a fresh entry is served from cache
		c.get("/some/dir")
	}
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("collected %d times within the ttl, want 1", n)
	}
	c.invalidate("/some/dir")
	waitRev("rev2")
	c.mu.Lock()
	c.ttl = time.Nanosecond
	c.mu.Unlock()
	c.get("/some/dir")
	waitRev("rev3")
}

// Starting an app in a repository shows its revision; a new commit plus a restart shows the new one.
func TestProcessInfoCarriesGitRevision(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	dir := newRepo(t)
	m := testManager(t)
	if _, err := m.Start(common.StartParams{Config: common.AppConfig{Name: "gitapp", Script: "sleep 60", Cwd: dir}}); err != nil {
		t.Fatal(err)
	}
	first := gitRun(t, dir, "rev-parse", "HEAD")
	deadline := time.Now().Add(20 * time.Second)
	wait := func(rev string) common.ProcessInfo {
		for time.Now().Before(deadline) {
			infos, _ := m.Describe("gitapp")
			if len(infos) > 0 && infos[0].Git != nil && infos[0].Git.Revision == rev {
				return infos[0]
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("revision %s never reported", rev)
		return common.ProcessInfo{}
	}
	if g := wait(first).Git; g.Branch != "main" {
		t.Fatalf("branch = %q", g.Branch)
	}
	commitFile(t, dir, "c.txt", "three", "third commit")
	second := gitRun(t, dir, "rev-parse", "HEAD")
	if _, err := m.Restart("gitapp"); err != nil {
		t.Fatal(err)
	}
	if g := wait(second).Git; g.Subject != "third commit" {
		t.Fatalf("subject = %q", g.Subject)
	}
}
