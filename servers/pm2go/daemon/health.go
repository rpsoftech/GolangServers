package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Health checks run in the daemon, one goroutine per Proc (an instance is
// checked on its own). The goroutine lives as long as the supervise loop
// (it is started by Proc.Start and ends with the loop's context), so a check
// can never block Stop or a daemon shutdown: every probe runs under that
// context and is cut short when it ends. See docs/knowledge-base/pm2go-health.md.

const (
	maxConcurrentProbes = 16       // probes running at once in the daemon
	httpBodyLimit       = 64 << 10 // bytes of a response read and thrown away
	healthDetailLimit   = 160      // characters of a failure kept for the dashboard
)

// healthState is the per-process health data, guarded by Proc.mu.
type healthState struct {
	state  string // healthy, unhealthy, unknown; "" without a check
	detail string
}

// healthMachine is the pure state machine behind a check: it sees the result
// of every probe with the time it ran and returns what to do. It has no
// clock, so tests drive it with made-up times.
type healthMachine struct {
	cfg       common.HealthCheck
	startedAt time.Time   // start of the current run of the app, the start period counts from here
	state     string      // healthy, unhealthy, unknown
	fails     int         // consecutive failures after the start period
	restarts  []time.Time // restarts requested by the check, for the cap
	requested bool        // a restart was requested for this run, wait for the new run
	capNoted  bool        // the cap event for this run was reported
}

// healthStep is what one probe result changes.
type healthStep struct {
	state     string // the new state
	changed   bool
	restart   bool   // ask the supervisor for a soft restart (reason "health")
	capped    bool   // wanted a restart but the cap stopped it (reported once per run)
	eventType string // "" or the reason of the health event: healthy, unhealthy
}

func newHealthMachine(cfg common.HealthCheck, startedAt time.Time, restarts []time.Time) *healthMachine {
	return &healthMachine{cfg: cfg, startedAt: startedAt, state: common.HealthUnknown, restarts: restarts}
}

func (h *healthMachine) observe(now time.Time, ok bool) healthStep {
	prev := h.state
	step := healthStep{state: prev}
	if ok {
		h.fails = 0
		h.state = common.HealthHealthy
		if prev == common.HealthUnhealthy {
			step.eventType = "healthy"
		}
	} else if now.Sub(h.startedAt) >= time.Duration(h.cfg.StartPeriodMs)*time.Millisecond {
		h.fails++
		if h.fails >= h.cfg.RetriesOrDefault() {
			h.state = common.HealthUnhealthy
			if prev != common.HealthUnhealthy {
				step.eventType = "unhealthy"
			}
		}
	}
	step.state, step.changed = h.state, h.state != prev
	if h.state == common.HealthUnhealthy && h.cfg.ActionOrDefault() == common.ActionRestart && !h.requested {
		if h.capReached(now) {
			if !h.capNoted {
				h.capNoted = true
				step.capped = true
			}
		} else {
			h.requested = true
			h.restarts = append(h.restarts, now)
			step.restart = true
		}
	}
	return step
}

// capReached drops restarts older than the window and reports whether the
// cap is used up.
func (h *healthMachine) capReached(now time.Time) bool {
	win := time.Duration(h.cfg.RestartWindowMs()) * time.Millisecond
	kept := h.restarts[:0]
	for _, t := range h.restarts {
		if now.Sub(t) < win {
			kept = append(kept, t)
		}
	}
	h.restarts = kept
	return len(h.restarts) >= h.cfg.RestartCapOrDefault()
}

// healthLoop probes the process until ctx ends. Started by Proc.Start when
// the app has a health_check.
func (p *Proc) healthLoop(ctx context.Context, cfg common.HealthCheck) {
	t := time.NewTimer(time.Duration(cfg.Interval()) * time.Millisecond)
	defer t.Stop()
	var hm *healthMachine
	var restarts []time.Time // survives restarts: the cap counts across runs
	lastPID := 0
	p.setHealth(common.HealthUnknown, "")
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(time.Duration(cfg.Interval()) * time.Millisecond)

		p.mu.Lock()
		online := p.status == common.StatusOnline && p.pid > 0
		pid, started := p.pid, p.startedAt
		p.mu.Unlock()
		if !online {
			if lastPID != 0 {
				lastPID = 0
				p.setHealth(common.HealthUnknown, "")
			}
			continue
		}
		if pid != lastPID || hm == nil { // a new run: grace period and failure count start again
			if hm != nil {
				restarts = hm.restarts
			}
			hm, lastPID = newHealthMachine(cfg, started, restarts), pid
			p.setHealth(common.HealthUnknown, "")
		}
		okProbe, detail := p.m.runProbe(ctx, p, cfg)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		same := p.pid == pid
		p.mu.Unlock()
		if !same {
			continue // the run ended while probing, the result is stale
		}
		step := hm.observe(time.Now(), okProbe)
		if okProbe {
			detail = ""
		}
		p.setHealth(step.state, detail)
		if cfg.ActionOrDefault() != common.ActionNone && step.eventType != "" {
			p.emit("health", step.eventType)
		}
		if step.capped {
			p.emit("health", "restart_cap")
		}
		if step.restart {
			p.emit("health", "restart")
			p.requestRestart("health")
		}
	}
}

func (p *Proc) setHealth(state, detail string) {
	p.mu.Lock()
	p.hs = healthState{state: state, detail: detail} // not persisted: markDirty is not needed
	p.mu.Unlock()
}

// fill adds the health fields to a ProcessInfo. Caller holds p.mu.
func (h healthState) fill(info *common.ProcessInfo) {
	info.Health, info.HealthDetail = h.state, h.detail
}

// runProbe runs one check under the daemon-wide concurrency limit. It
// returns whether the app is healthy and, on failure, a short reason.
func (m *Manager) runProbe(ctx context.Context, p *Proc, cfg common.HealthCheck) (bool, string) {
	select {
	case m.probeSem() <- struct{}{}:
		defer func() { <-m.probeSem() }()
	case <-ctx.Done():
		return false, "stopped"
	}
	pctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Timeout())*time.Millisecond)
	defer cancel()
	var err error
	switch cfg.Type {
	case common.HealthHTTP:
		err = probeHTTP(pctx, cfg)
	case common.HealthTCP:
		err = probeTCP(pctx, cfg)
	case common.HealthCommand:
		err = probeCommand(pctx, cfg, p)
	default:
		err = fmt.Errorf("unknown check type %q", cfg.Type)
	}
	if err != nil {
		return false, shortErr(err)
	}
	return true, ""
}

func shortErr(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if errors.Is(err, context.DeadlineExceeded) {
		s = "timeout"
	}
	if len(s) > healthDetailLimit {
		s = s[:healthDetailLimit]
	}
	return s
}

// loopbackOnly rejects connections to anything but this machine. It runs on
// the resolved address, so a name that resolves elsewhere cannot get through.
func loopbackOnly(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("address %s is not loopback (allow_remote is off)", host)
	}
	return nil
}

func checkDialer(cfg common.HealthCheck) *net.Dialer {
	d := &net.Dialer{}
	if !cfg.AllowRemote {
		d.Control = loopbackOnly
	}
	return d
}

func probeTCP(ctx context.Context, cfg common.HealthCheck) error {
	c, err := checkDialer(cfg).DialContext(ctx, "tcp", cfg.Address)
	if err != nil {
		return err
	}
	return c.Close()
}

func probeHTTP(ctx context.Context, cfg common.HealthCheck) error {
	tr := &http.Transport{
		Proxy:             nil, // checks talk to the app directly
		DialContext:       checkDialer(cfg).DialContext,
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.URL, nil)
	if err != nil {
		return err
	}
	if cfg.Host != "" {
		req.Host = cfg.Host
	}
	req.Header.Set("User-Agent", "pm2go-health/1")
	resp, err := client.Do(req)
	if err != nil {
		if inner := errors.Unwrap(err); inner != nil {
			err = inner // drop the "Get url:" prefix, the URL is known
		}
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, httpBodyLimit)) // the body is never kept
	if !cfg.StatusOK(resp.StatusCode) {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// limitedWriter keeps nothing but stops a noisy command from filling memory
// or a pipe: it counts and discards.
type limitedWriter struct{ n int }

func (w *limitedWriter) Write(b []byte) (int, error) { w.n += len(b); return len(b), nil }

func probeCommand(ctx context.Context, cfg common.HealthCheck, p *Proc) error {
	var cmd *exec.Cmd
	switch {
	case cfg.Shell:
		sh := scriptCommand(cfg.Command) // sh, or cmd.exe on Windows
		cmd = exec.CommandContext(ctx, sh.Path, sh.Args[1:]...)
		cmd.SysProcAttr = sh.SysProcAttr
	case len(cfg.Args) > 0:
		cmd = exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	default:
		f := strings.Fields(cfg.Command)
		cmd = exec.CommandContext(ctx, f[0], f[1:]...)
	}
	acfg, _ := p.config()
	cmd.Dir = acfg.Cwd
	cmd.Env = p.checkEnv()
	useEnvPath(cmd, cmd.Env)
	setProcAttr(cmd)
	cmd.Stdout, cmd.Stderr = &limitedWriter{}, &limitedWriter{}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			signalGroup(cmd.Process.Pid, true)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil { // killed by the timeout or by shutdown
			return ctx.Err()
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("exit status %d", ee.ExitCode())
		}
		return err
	}
	return nil
}

// checkEnv is the environment of a command check: the base environment of the
// app, its env files and env, and the PMGO_ variables. A bad env file does not
// fail the check here, the start reports it.
func (p *Proc) checkEnv() []string {
	cfg, base := p.config()
	env := append([]string{}, base...)
	if fe, err := loadEnvFiles(cfg.Cwd, cfg.EnvFile, func(string) {}); err == nil {
		env = append(env, fe...)
	}
	for k, v := range cfg.Env {
		env = append(env, k+"="+v)
	}
	return append(env,
		fmt.Sprintf("%s=%s", common.EnvName, cfg.Name),
		fmt.Sprintf("%s=%d", common.EnvID, p.id),
		fmt.Sprintf("%s=%d", common.EnvInstance, p.instance),
		fmt.Sprintf("%s=%s", common.EnvNamespace, cfg.Namespace),
	)
}

// probeSem is the daemon-wide limit on running probes.
func (m *Manager) probeSem() chan struct{} {
	m.probeOnce.Do(func() { m.probes = make(chan struct{}, maxConcurrentProbes) })
	return m.probes
}
