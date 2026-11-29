package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Git details are collected with the git binary in the app's working
// directory: no network, no hooks, a hard timeout. Results are cached per
// directory and refreshed in the background, so process snapshots never wait
// for git.
const (
	gitRefreshEvery = 60 * time.Second
	gitTimeout      = 10 * time.Second // for the whole collection of one directory
)

var gitCache = &gitInfoCache{ttl: gitRefreshEvery, collect: collectGit, m: map[string]*gitEntry{}}

// gitFor returns the cached git info of a working directory (nil when it is
// not a repository, git is missing, or the first collection is still running).
func gitFor(cwd string) *common.GitInfo { return gitCache.get(cwd) }

// refreshGit marks the directory stale and collects it again soon; used when a
// process (re)starts.
func refreshGit(cwd string) { gitCache.invalidate(cwd) }

type gitEntry struct {
	info  *common.GitInfo
	at    time.Time
	busy  bool // a collection is running
	stale bool // collect again as soon as possible
}

type gitInfoCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	collect func(dir string) *common.GitInfo
	m       map[string]*gitEntry
}

func gitKey(cwd string) string {
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			return wd
		}
		return "."
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		return abs
	}
	return cwd
}

func (c *gitInfoCache) get(cwd string) *common.GitInfo {
	k := gitKey(cwd)
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[k]
	if e == nil {
		e = &gitEntry{}
		c.m[k] = e
		c.startLocked(k, e)
	} else if !e.busy && (e.stale || time.Since(e.at) >= c.ttl) {
		c.startLocked(k, e)
	}
	if e.info == nil {
		return nil
	}
	cp := *e.info
	return &cp
}

func (c *gitInfoCache) invalidate(cwd string) {
	k := gitKey(cwd)
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[k]
	if e == nil {
		e = &gitEntry{}
		c.m[k] = e
	}
	e.stale = true
	if !e.busy {
		c.startLocked(k, e)
	}
}

// startLocked launches a background collection. Caller holds c.mu.
func (c *gitInfoCache) startLocked(k string, e *gitEntry) {
	e.busy, e.stale = true, false
	go func() {
		for {
			info := c.collect(k)
			c.mu.Lock()
			e.info, e.at = info, time.Now()
			if e.stale { // invalidated while collecting: the result may predate the change
				e.stale = false
				c.mu.Unlock()
				continue
			}
			e.busy = false
			c.mu.Unlock()
			return
		}
	}()
}

var (
	gitBinOnce sync.Once
	gitBin     string
)

// collectGit reads the checkout in dir. It returns nil, without logging, when
// git is not installed, dir is not inside a repository, or the repository has
// no commit.
func collectGit(dir string) *common.GitInfo {
	gitBinOnce.Do(func() { gitBin, _ = exec.LookPath("git") })
	if gitBin == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	run := func(args ...string) (string, bool) {
		full := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false",
			"-c", "core.askPass=", "-c", "credential.helper="}, args...)
		cmd := exec.CommandContext(ctx, gitBin, full...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_ASKPASS=", "SSH_ASKPASS=",
			"GIT_PAGER=cat", "LC_ALL=C")
		out, err := cmd.Output()
		if err != nil {
			return "", false
		}
		return strings.TrimRight(string(out), "\r\n"), true
	}
	rev, ok := run("rev-parse", "HEAD")
	if !ok || rev == "" {
		return nil
	}
	g := &common.GitInfo{Revision: rev}
	g.Branch, _ = run("rev-parse", "--abbrev-ref", "HEAD")
	if out, ok := run("log", "-1", "--format=%s%n%an%n%ct"); ok {
		parts := strings.SplitN(out, "\n", 3)
		g.Subject = parts[0]
		if len(parts) > 1 {
			g.Author = parts[1]
		}
		if len(parts) > 2 {
			if sec, err := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64); err == nil {
				g.CommittedAt = sec * 1000
			}
		}
	}
	if out, ok := run("config", "--get", "remote.origin.url"); ok {
		g.Remote = common.SanitizeRemote(out)
	}
	// Untracked files are ignored: log or build output next to the code must not make every app dirty.
	if out, ok := run("status", "--porcelain", "--untracked-files=no"); ok {
		g.Dirty = strings.TrimSpace(out) != ""
	}
	clean := g.Clean()
	return &clean
}
