package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/utility/updater"
)

// Over-the-air updates of the pm2go binary itself. The design, the security
// rules and the failure handling are in docs/knowledge-base/pm2go-ota.md.

const (
	// maxPendingAttempts: a new binary that was started this many times
	// without reaching the health gate is rolled back at its next start.
	maxPendingAttempts = 2
	selfTestTimeout    = 15 * time.Second
	historyKeep        = 10
	maxErrorLen        = 300
	// autoRetryAfter is how long automatic updates wait after a failed install.
	autoRetryAfter = time.Hour
)

// pendingUpdate is update-pending.json: an installed update that has not
// passed the health gate yet.
type pendingUpdate struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Channel   string `json:"channel"`
	StartedAt int64  `json:"started_at"`
	Attempts  int    `json:"attempts"`
}

// updateState is update-state.json: what survives a restart besides the
// pending file.
type updateState struct {
	LastCheck  int64                  `json:"last_check,omitempty"`
	Latest     int                    `json:"latest,omitempty"`
	CheckError string                 `json:"check_error,omitempty"`
	LastState  string                 `json:"last_state,omitempty"` // failed or rolled_back, empty = fine
	LastError  string                 `json:"last_error,omitempty"`
	FinishedAt int64                  `json:"finished_at,omitempty"`
	Blocked    int                    `json:"blocked_version,omitempty"`
	History    []common.UpdateHistory `json:"history,omitempty"`
}

// UpdaterDeps are the parts of the environment the updater uses; tests
// replace them. Zero values select the production behaviour.
type UpdaterDeps struct {
	Version  string // running version ("dev" or a number)
	BuildEnv string // release channel of this build, default updater.BuildEnv
	ExePath  string // the binary that is replaced, default: the running executable
	Now      func() time.Time
	// Client reaches the release source, default: system roots, or the CA
	// file of update.json.
	Client *http.Client
	// Restart is called after a new binary was swapped in. Run installs the
	// real one (shut down, exec or exit); it must return quickly.
	Restart func()
	// SelfTest runs the new binary; default runSelfTest.
	SelfTest  func(ctx context.Context, path string, want int) error
	FreeBytes func(dir string) (uint64, error)
	// CommitDelay is how long a daemon without a hub must run before the
	// update counts as healthy; HubWait is how long a linked daemon waits for
	// its hub before it gives up waiting and commits anyway.
	CommitDelay, HubWait time.Duration
	// CheckUnit overrides the systemd unit check (tests).
	CheckUnit func() error
}

// Updater owns the update state of one daemon.
type Updater struct {
	d UpdaterDeps

	opMu sync.Mutex // one operation (check, apply, rollback) at a time

	mu        sync.Mutex
	state     string // in-memory phase: idle, downloading, installing, restarting
	onChange  func(common.UpdateStatus)
	started   time.Time
	loaded    bool
	hubSeen   bool
	linked    bool
	wrChecked time.Time
	wrOK      bool
}

// NewUpdater fills the defaults of deps.
func NewUpdater(d UpdaterDeps) *Updater {
	if d.Version == "" {
		d.Version = "dev"
	}
	if d.BuildEnv == "" {
		d.BuildEnv = updater.BuildEnv
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.ExePath == "" {
		d.ExePath = executablePath()
	}
	if d.SelfTest == nil {
		d.SelfTest = runSelfTest
	}
	if d.FreeBytes == nil {
		d.FreeBytes = freeBytes
	}
	if d.CommitDelay <= 0 {
		d.CommitDelay = 20 * time.Second
	}
	if d.HubWait <= 0 {
		d.HubWait = 10 * time.Minute
	}
	if d.CheckUnit == nil {
		d.CheckUnit = checkUnitKillMode
	}
	u := &Updater{d: d, state: common.UpdateIdle, started: d.Now()}
	if l, err := common.LoadLink(); err == nil && l.HubURL != "" {
		u.linked = true
	}
	return u
}

// executablePath is the path the binary was started from. It is read once:
// after a swap /proc/self/exe reports "(deleted)".
func executablePath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	p = strings.TrimSuffix(p, " (deleted)")
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// otaOverride lets a test build (-ldflags "-X ...daemon.otaOverride=1") run the
// update path on a development laptop. Release builds never set it.
var otaOverride string

// otaSupported is false where the restart and adoption machinery does not
// exist (everything but Linux). Tests set it to run on a laptop.
var otaSupported = runtime.GOOS == "linux" || otaOverride != ""

// ExecInstalled starts the binary at the install path in place of this
// process (or returns when a supervisor will do it). Used after Recover
// asked for a restart.
func (u *Updater) ExecInstalled() error { return execSelf(u.d.ExePath) }

func (u *Updater) running() int { return updater.ParseVersion(u.d.Version) }

func (u *Updater) published() bool { return u.d.BuildEnv != "" }

// OnChange registers the function that receives every status change.
func (u *Updater) OnChange(f func(common.UpdateStatus)) {
	u.mu.Lock()
	u.onChange = f
	u.mu.Unlock()
}

func (u *Updater) notify() {
	u.mu.Lock()
	f := u.onChange
	u.mu.Unlock()
	if f != nil {
		f(u.Status())
	}
}

func (u *Updater) setPhase(s string) {
	u.mu.Lock()
	u.state = s
	u.mu.Unlock()
	u.notify()
}

// ---- files ----

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSONAtomic writes v to path through a temp file in the same directory.
func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	name := f.Name()
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(name)
		return errors.Join(werr, cerr)
	}
	if err := os.Chmod(name, mode); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// LoadUpdateConfig reads update.json. A missing or unreadable file means the
// defaults (notify); the second result tells whether the file was damaged.
func LoadUpdateConfig() (common.UpdateConfig, error) {
	var c common.UpdateConfig
	err := readJSON(common.UpdateConfigFile(), &c)
	if err != nil && !os.IsNotExist(err) {
		c = common.UpdateConfig{}
	} else if err != nil {
		err = nil
	}
	if p, verr := c.UpdatePolicy.Validate(); verr == nil {
		c.UpdatePolicy = p
	} else {
		c.UpdatePolicy = common.UpdatePolicy{Mode: common.UpdateModeNotify}
		if err == nil {
			err = verr
		}
	}
	return c, err
}

func (u *Updater) loadState() updateState {
	var s updateState
	_ = readJSON(common.UpdateStateFile(), &s)
	return s
}

func (u *Updater) saveState(s updateState) {
	if len(s.History) > historyKeep {
		s.History = s.History[len(s.History)-historyKeep:]
	}
	if err := writeJSONAtomic(common.UpdateStateFile(), s, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "pm2go: write update state:", err)
	}
}

// mutateState reads, changes and writes the state file under one lock.
func (u *Updater) mutateState(f func(*updateState)) {
	u.mu.Lock()
	s := u.loadState()
	f(&s)
	u.saveState(s)
	u.mu.Unlock()
}

func readPending() *pendingUpdate {
	var p pendingUpdate
	if readJSON(common.UpdatePendingFile(), &p) != nil || p.To == "" {
		return nil
	}
	return &p
}

// ---- status ----

// Status builds the status of this host.
func (u *Updater) Status() common.UpdateStatus {
	cfg, _ := LoadUpdateConfig()
	u.mu.Lock()
	phase := u.state
	s := u.loadState()
	u.mu.Unlock()
	st := common.UpdateStatus{
		Version: u.d.Version, VersionNum: u.running(), Channel: u.channel(cfg), Published: u.published(),
		OS: runtime.GOOS, Arch: runtime.GOARCH, Commit: buildCommit(),
		Mode: cfg.Mode, Window: cfg.Window, MinInterval: cfg.Interval().String(),
		State: phase, Latest: s.Latest, CheckedAt: s.LastCheck, CheckError: s.CheckError,
		FinishedAt: s.FinishedAt, History: s.History, Blocked: s.Blocked,
	}
	st.Available = s.Latest > st.VersionNum && s.Latest != s.Blocked && st.Published
	if phase == common.UpdateIdle && s.LastState != "" {
		st.State, st.Error = s.LastState, s.LastError
	}
	if p := readPending(); p != nil {
		st.Pending, st.From = true, p.From
	}
	if _, err := os.Stat(u.d.ExePath + ".prev"); err == nil {
		st.CanRollback = true
	}
	st.Writable = u.writable()
	return st
}

func (u *Updater) channel(cfg common.UpdateConfig) string {
	if cfg.Channel != "" {
		return cfg.Channel
	}
	return u.d.BuildEnv
}

func buildCommit() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" && len(s.Value) >= 7 {
			return s.Value[:7]
		}
	}
	return ""
}

// writable reports whether the directory of the binary accepts new files. The
// answer is cached for 30 s.
func (u *Updater) writable() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.wrChecked.IsZero() && u.d.Now().Sub(u.wrChecked) < 30*time.Second {
		return u.wrOK
	}
	u.wrOK = checkWritable(filepath.Dir(u.d.ExePath)) == nil
	u.wrChecked = u.d.Now()
	return u.wrOK
}

func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".pm2go-write-test-*")
	if err != nil {
		return fmt.Errorf("cannot write to %s (%s). Fix: make the directory writable for the daemon user (sudo chown <user> %s), "+
			"or install pm2go under ~/.local/bin and run `pm2go startup` from there", dir, scrubOSError(err), dir)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

func scrubOSError(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

var urlRE = regexp.MustCompile(`https?://[^\s"')]+`)

// scrub makes an error text safe to store, show and send to the hub: URLs
// (they may carry credentials or tokens) are replaced and the length is
// capped.
func scrub(err error) string {
	if err == nil {
		return ""
	}
	s := urlRE.ReplaceAllString(err.Error(), "<url>")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxErrorLen {
		s = s[:maxErrorLen]
	}
	return s
}

// ---- policy ----

// SetPolicy validates and stores the policy fields. kv_base_url and ca_file
// of the file are kept as they are.
func (u *Updater) SetPolicy(p common.UpdatePolicy) (common.UpdateStatus, error) {
	p, err := p.Validate()
	if err != nil {
		return common.UpdateStatus{}, err
	}
	u.opMu.Lock()
	defer u.opMu.Unlock()
	cfg, _ := LoadUpdateConfig()
	cfg.UpdatePolicy = p
	if err := writeJSONAtomic(common.UpdateConfigFile(), cfg, 0o600); err != nil {
		return common.UpdateStatus{}, err
	}
	u.notify()
	return u.Status(), nil
}

// ---- release source ----

func httpClientWithPool(pool *x509.CertPool) *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
}

func (u *Updater) source(cfg common.UpdateConfig, channel string) (updater.Config, error) {
	c := updater.Config{
		Component: updater.PM2GoProjectName, Env: channel, KVBaseURL: cfg.KVBaseURL,
		HTTPClient: u.d.Client, RequireHTTPS: true,
	}
	if c.HTTPClient == nil && cfg.CAFile != "" {
		pool, err := common.CAPool(cfg.CAFile)
		if err != nil {
			return c, fmt.Errorf("ca_file: %w", err)
		}
		c.HTTPClient = httpClientWithPool(pool)
	}
	return c, nil
}

// precheck holds the cheap conditions every apply needs.
func (u *Updater) precheck(p common.UpdateParams, cfg common.UpdateConfig) (channel string, err error) {
	if p.Channel != "" && !common.ValidChannel(p.Channel) {
		return "", fmt.Errorf("channel must be one of %s", strings.Join(common.UpdateChannels, ", "))
	}
	if p.Version < 0 {
		return "", errors.New("version must be a positive number")
	}
	if !otaSupported {
		return "", fmt.Errorf("over-the-air updates are supported on Linux only (this is %s)", runtime.GOOS)
	}
	channel = p.Channel
	if channel == "" {
		channel = u.channel(cfg)
	}
	if !u.published() {
		// A hand-built or manually installed binary has no channel. A person at
		// the CLI may put it on one explicitly; the hub never may.
		if p.Remote || !p.Force || p.Channel == "" {
			return "", errors.New("this is a development build (no release channel): it never updates itself; " +
				"to move it onto a channel run `pm2go update apply --channel <PRODUCTION|STAGING|DEVELOP> --force`")
		}
	} else if channel != u.d.BuildEnv && !p.Force {
		return "", fmt.Errorf("channel %s differs from this build's channel %s: version numbers are not comparable, use force", channel, u.d.BuildEnv)
	}
	if cfg.Mode == common.UpdateModeOff && p.Remote {
		return "", errors.New("updates are turned off on this host (mode off)")
	}
	if readPending() != nil {
		return "", errors.New("the previous update has not been confirmed yet; wait for it or run `pm2go update rollback`")
	}
	if err := checkWritable(filepath.Dir(u.d.ExePath)); err != nil {
		return "", err
	}
	if err := u.d.CheckUnit(); err != nil {
		return "", err
	}
	return channel, nil
}

// Check asks the release source for the newest version on the channel.
func (u *Updater) Check(ctx context.Context, channel string) (common.UpdateStatus, error) {
	u.opMu.Lock()
	defer u.opMu.Unlock()
	return u.checkLocked(ctx, channel)
}

func (u *Updater) checkLocked(ctx context.Context, channel string) (common.UpdateStatus, error) {
	cfg, _ := LoadUpdateConfig()
	if channel != "" && !common.ValidChannel(channel) {
		return u.Status(), fmt.Errorf("channel must be one of %s", strings.Join(common.UpdateChannels, ", "))
	}
	if !u.published() && channel == "" {
		return u.Status(), errors.New("this is a development build (no release channel); it never updates itself")
	}
	if channel == "" {
		channel = u.channel(cfg)
	}
	if cfg.Mode == common.UpdateModeOff {
		return u.Status(), errors.New("updates are turned off on this host (mode off)")
	}
	uc, err := u.source(cfg, channel)
	if err != nil {
		return u.Status(), err
	}
	// Latest verifies the signature of a release that is newer than this
	// binary, so a bad signature never shows up as an available update.
	rel, _, err := updater.Latest(ctx, uc, u.running())
	now := u.d.Now().UnixMilli()
	if err != nil {
		u.mutateState(func(s *updateState) { s.LastCheck, s.CheckError = now, scrub(err) })
		u.notify()
		return u.Status(), fmt.Errorf("check failed: %s", scrub(err))
	}
	u.mutateState(func(s *updateState) { s.LastCheck, s.Latest, s.CheckError = now, rel.Version, "" })
	u.notify()
	return u.Status(), nil
}

// ApplyAsync validates the request now and runs the install in the
// background; the result shows in the status. The hub uses it so a slow
// download does not hold the command channel.
func (u *Updater) ApplyAsync(p common.UpdateParams) error {
	if !u.opMu.TryLock() {
		return errors.New("another update operation is running")
	}
	cfg, _ := LoadUpdateConfig()
	channel, err := u.precheck(p, cfg)
	if err != nil {
		u.opMu.Unlock()
		return err
	}
	u.setPhase(common.UpdateDownloading) // before the reply: no stale "failed" status can follow it
	go func() {
		defer u.opMu.Unlock()
		_ = u.run(context.Background(), p, cfg, channel)
	}()
	return nil
}

// Apply installs the newest release and returns when the new binary is in
// place and the restart was requested.
func (u *Updater) Apply(ctx context.Context, p common.UpdateParams) error {
	if !u.opMu.TryLock() {
		return errors.New("another update operation is running")
	}
	defer u.opMu.Unlock()
	cfg, _ := LoadUpdateConfig()
	channel, err := u.precheck(p, cfg)
	if err != nil {
		return err
	}
	return u.run(ctx, p, cfg, channel)
}

// fail records a failed apply.
func (u *Updater) fail(action, to string, err error) error {
	msg := scrub(err)
	now := u.d.Now().UnixMilli()
	u.mutateState(func(s *updateState) {
		s.LastState, s.LastError, s.FinishedAt = common.UpdateFailed, msg, now
		s.History = append(s.History, common.UpdateHistory{TS: now, Action: action, From: u.d.Version, To: to, Error: msg})
	})
	u.setPhase(common.UpdateIdle)
	return errors.New(msg)
}

func (u *Updater) run(ctx context.Context, p common.UpdateParams, cfg common.UpdateConfig, channel string) error {
	exe := u.d.ExePath
	newPath, prevPath := exe+".new", exe+".prev"
	uc, err := u.source(cfg, channel)
	if err != nil {
		return u.fail("apply", "", err)
	}
	dir := filepath.Dir(exe)
	uc.BeforeDownload = func(n int64) error {
		need := uint64(128 << 20)
		if n > 0 {
			need = uint64(n)*3 + 16<<20
		}
		free, err := u.d.FreeBytes(dir)
		if err == nil && free < need {
			return fmt.Errorf("not enough free disk space in %s: %d MiB free, %d MiB needed", dir, free>>20, need>>20)
		}
		return nil
	}
	u.setPhase(common.UpdateDownloading)

	cur := u.running()
	if p.Force {
		cur = -1 // fetch and verify even an equal or lower version
	}
	rel, newer, err := updater.Latest(ctx, uc, cur)
	if err != nil {
		return u.fail("apply", "", err)
	}
	if !newer {
		u.setPhase(common.UpdateIdle)
		return fmt.Errorf("already up to date (running v%d, newest on %s is v%d)", u.running(), channel, rel.Version)
	}
	to := strconv.Itoa(rel.Version)
	if p.Version != 0 && rel.Version != p.Version {
		return u.fail("apply", to, fmt.Errorf("the newest release on %s is v%d, not v%d", channel, rel.Version, p.Version))
	}
	if rel.Version == u.loadState().Blocked && !p.Force {
		return u.fail("apply", to, fmt.Errorf("v%d was rolled back on this host before; force it to try again", rel.Version))
	}
	if err := updater.Fetch(ctx, uc, rel, newPath); err != nil {
		os.Remove(newPath)
		return u.fail("apply", to, err)
	}

	u.setPhase(common.UpdateInstalling)
	// Self-test: runs only now, after Fetch verified signature and hash.
	if err := u.d.SelfTest(ctx, newPath, rel.Version); err != nil {
		os.Remove(newPath)
		return u.fail("apply", to, fmt.Errorf("self-test of the new binary failed: %w", err))
	}
	// Keep the current binary. A hard link leaves the running inode alone.
	os.Remove(prevPath)
	if err := os.Link(exe, prevPath); err != nil {
		if err := copyFile(exe, prevPath); err != nil {
			os.Remove(newPath)
			return u.fail("apply", to, fmt.Errorf("keep the old binary: %w", err))
		}
	}
	pend := pendingUpdate{From: u.d.Version, To: to, Channel: channel, StartedAt: u.d.Now().UnixMilli()}
	if err := writeJSONAtomic(common.UpdatePendingFile(), pend, 0o600); err != nil {
		os.Remove(newPath)
		return u.fail("apply", to, err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		os.Remove(common.UpdatePendingFile())
		os.Remove(newPath)
		return u.fail("apply", to, fmt.Errorf("install the new binary: %w", err))
	}
	u.mutateState(func(s *updateState) { s.LastState, s.LastError, s.Latest = "", "", rel.Version })
	u.setPhase(common.UpdateRestarting)
	if u.d.Restart != nil {
		u.d.Restart()
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, in, 0o755)
}

// Rollback restores the previous binary and restarts.
func (u *Updater) Rollback(ctx context.Context, remote bool) error {
	if !u.opMu.TryLock() {
		return errors.New("another update operation is running")
	}
	defer u.opMu.Unlock()
	if !otaSupported {
		return fmt.Errorf("over-the-air updates are supported on Linux only (this is %s)", runtime.GOOS)
	}
	if err := u.d.CheckUnit(); err != nil {
		return err
	}
	cur := u.d.Version
	if err := u.restorePrev(); err != nil {
		return err
	}
	now := u.d.Now().UnixMilli()
	os.Remove(common.UpdatePendingFile())
	u.mutateState(func(s *updateState) {
		s.LastState, s.LastError, s.FinishedAt = common.UpdateRolledBack, "rolled back by request", now
		s.History = append(s.History, common.UpdateHistory{TS: now, Action: "rollback", From: cur, OK: true})
	})
	u.setPhase(common.UpdateRestarting)
	if u.d.Restart != nil {
		u.d.Restart()
	}
	return nil
}

// restorePrev moves pm2go.prev over the binary (atomic rename).
func (u *Updater) restorePrev() error {
	prev := u.d.ExePath + ".prev"
	if _, err := os.Stat(prev); err != nil {
		return errors.New("there is no previous version to roll back to")
	}
	if err := os.Rename(prev, u.d.ExePath); err != nil {
		return fmt.Errorf("restore the previous binary: %w", err)
	}
	return nil
}

// ---- start-up recovery and health gate ----

// Recover runs at the start of the daemon, before anything is opened. It
// returns true when it restored the previous binary and the caller must
// start that one (execSelf).
func (u *Updater) Recover() (restart bool, err error) {
	p := readPending()
	if p == nil {
		return false, nil
	}
	if p.To != u.d.Version {
		// The old binary is running: the swap never happened or was undone.
		os.Remove(common.UpdatePendingFile())
		return false, nil
	}
	if p.Attempts >= maxPendingAttempts {
		if err := u.restorePrev(); err != nil {
			// Nothing to go back to: keep running, report loudly.
			os.Remove(common.UpdatePendingFile())
			u.recordRollback(p, fmt.Errorf("v%s did not start healthy and there is no previous version: %w", p.To, err), false)
			return false, err
		}
		os.Remove(common.UpdatePendingFile())
		u.recordRollback(p, fmt.Errorf("v%s did not become healthy after %d starts, rolled back to v%s", p.To, p.Attempts, p.From), true)
		return true, nil
	}
	p.Attempts++
	if err := writeJSONAtomic(common.UpdatePendingFile(), p, 0o600); err != nil {
		return false, err
	}
	return false, nil
}

func (u *Updater) recordRollback(p *pendingUpdate, cause error, rolled bool) {
	now := u.d.Now().UnixMilli()
	state := common.UpdateFailed
	if rolled {
		state = common.UpdateRolledBack
	}
	to, _ := strconv.Atoi(p.To)
	u.mutateState(func(s *updateState) {
		s.LastState, s.LastError, s.FinishedAt, s.Blocked = state, scrub(cause), now, to
		s.History = append(s.History, common.UpdateHistory{TS: now, Action: "auto_rollback", From: p.To, To: p.From, OK: rolled, Error: scrub(cause)})
	})
}

// MarkLoaded tells the gate that state is loaded, children are adopted and
// the RPC socket serves.
func (u *Updater) MarkLoaded() { u.mu.Lock(); u.loaded = true; u.mu.Unlock() }

// NoteHubConnected tells the gate that the agent reached the hub.
func (u *Updater) NoteHubConnected() { u.mu.Lock(); u.hubSeen = true; u.mu.Unlock() }

// EvaluateGate commits a pending update when the gate conditions hold. It
// returns true when no update is pending any more.
func (u *Updater) EvaluateGate() bool {
	p := readPending()
	if p == nil {
		return true
	}
	if p.To != u.d.Version {
		return false
	}
	u.mu.Lock()
	age := u.d.Now().Sub(u.started)
	ok := u.loaded && ((u.linked && (u.hubSeen || age >= u.d.HubWait)) || (!u.linked && age >= u.d.CommitDelay))
	u.mu.Unlock()
	if !ok {
		return false
	}
	os.Remove(common.UpdatePendingFile())
	now := u.d.Now().UnixMilli()
	u.mutateState(func(s *updateState) {
		s.LastState, s.LastError, s.FinishedAt = "", "", now
		s.History = append(s.History, common.UpdateHistory{TS: now, Action: "apply", From: p.From, To: p.To, OK: true})
	})
	u.setPhase(common.UpdateIdle)
	return true
}

// RunGate polls the gate until the update is committed or ctx ends.
func (u *Updater) RunGate(ctx context.Context, every time.Duration) {
	for !u.EvaluateGate() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// ---- automatic updates ----

// AutoTick is one pass of the automatic update loop: check at most every
// min_interval, apply in auto mode inside the window. It returns what it did
// ("", "checked", "applied") for tests.
func (u *Updater) AutoTick(ctx context.Context) string {
	cfg, _ := LoadUpdateConfig()
	if cfg.Mode == common.UpdateModeOff || !u.published() {
		return ""
	}
	s := u.loadState()
	now := u.d.Now()
	did := ""
	if s.LastCheck == 0 || now.Sub(time.UnixMilli(s.LastCheck)) >= cfg.Interval() {
		if _, err := u.Check(ctx, ""); err == nil {
			did = "checked"
		}
		s = u.loadState()
	}
	if cfg.Mode != common.UpdateModeAuto || s.Latest <= u.running() || s.Latest == s.Blocked {
		return did
	}
	if in, err := common.InWindow(now, cfg.Window); err != nil || !in {
		return did
	}
	// A failed install is not retried at once: every try downloads the release again
	// and adds a history row, so a bad release would repeat every minute all window long.
	if s.LastState == common.UpdateFailed && now.Sub(time.UnixMilli(s.FinishedAt)) < autoRetryAfter {
		return did
	}
	if err := u.Apply(ctx, common.UpdateParams{Version: s.Latest}); err == nil {
		return "applied"
	}
	return did
}

// RunAuto calls AutoTick every minute until ctx ends.
func (u *Updater) RunAuto(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			u.AutoTick(ctx)
		}
	}
}

// ---- self test ----

// runSelfTest executes the verified new binary with fixed arguments. Nothing
// the hub or the user sent reaches these arguments.
func runSelfTest(ctx context.Context, path string, want int) error {
	ctx, cancel := context.WithTimeout(ctx, selfTestTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version", "--json").Output()
	if err != nil {
		return fmt.Errorf("version: %w", err)
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return fmt.Errorf("version output is not JSON: %w", err)
	}
	if v.Version != strconv.Itoa(want) {
		return fmt.Errorf("the binary reports version %q, expected %d", v.Version, want)
	}
	if err := exec.CommandContext(ctx, path, "daemon", "--check").Run(); err != nil {
		return fmt.Errorf("daemon --check: %w", err)
	}
	return nil
}

// SelfCheck is `pm2go daemon --check`: it reads the files a daemon reads at
// start and opens nothing.
func SelfCheck() error {
	for _, f := range []struct {
		path string
		v    any
	}{
		{common.LinkFile(), &common.LinkConfig{}},
		{common.UpdateConfigFile(), &common.UpdateConfig{}},
		{common.UpdatePendingFile(), &pendingUpdate{}},
		{common.UpdateStateFile(), &updateState{}},
	} {
		if err := readJSON(f.path, f.v); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("%s: %w", filepath.Base(f.path), err)
		}
	}
	return nil
}
