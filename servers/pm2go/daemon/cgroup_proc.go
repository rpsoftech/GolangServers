package daemon

import (
	"fmt"
	"os"
	"sync"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Glue between Proc and the cgroup of cgroup.go. Locking: Proc.mu guards
// p.cg, cgroup.refs, cgroup.seen and p.lim; file access happens outside it
// where it can.

// limitState is what pm2go reports about limit hits, cumulative per Proc.
type limitState struct {
	current     int64
	oom         int64
	throttled   int64
	throttledUs int64
	evented     bool // a cpu_throttled event was sent since the cgroup was created
}

// onExit state of a child: the hook runs once, when the process has exited and
// before the supervisor learns about it, so the final counters are read first.
type exitHook struct {
	mu     sync.Mutex
	fn     func()
	exited bool
}

func (h *exitHook) set(fn func()) {
	h.mu.Lock()
	if h.exited {
		h.mu.Unlock()
		fn()
		return
	}
	h.fn = fn
	h.mu.Unlock()
}

func (h *exitHook) run() {
	h.mu.Lock()
	fn := h.fn
	h.fn, h.exited = nil, true
	h.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// cgroupPrecheck fails when limits are configured but cannot be applied.
func cgroupPrecheck(cfg common.AppConfig) error {
	if !cfg.HasLimits() {
		return nil
	}
	l, err := limitsOf(cfg)
	if err != nil {
		return err
	}
	if !cgEnv.supported {
		return fmt.Errorf("cannot apply limits to %q: %s", cfg.Name, cgEnv.reason)
	}
	if err := cgEnv.precheck(l); err != nil {
		return fmt.Errorf("cannot apply limits to %q: %w", cfg.Name, err)
	}
	return nil
}

// cgroupFor returns the app's cgroup (nil without limits) and counts a user
// of it. Caller holds p.mu.
func (p *Proc) cgroupFor() (*cgroup, error) {
	if !p.cfg.HasLimits() {
		return nil, nil
	}
	if p.cg != nil {
		p.cg.refs++
		return p.cg, nil
	}
	g, err := cgEnv.newCgroup(p.cfg, p.instance)
	if err != nil {
		return nil, fmt.Errorf("limits for %q: %w", p.cfg.Name, err)
	}
	g.refs = 1
	p.cg = g
	p.lim.evented = false
	return g, nil
}

// cgroupReleased drops one user of g after a child ended (or failed to
// start). The last user reads the final counters and removes the leaf.
func (p *Proc) cgroupReleased(g *cgroup) {
	if g == nil {
		return
	}
	p.pollCgroup(g)
	p.mu.Lock()
	g.refs--
	last := g.refs <= 0
	if last && p.cg == g {
		p.cg = nil
		p.lim.current = 0
	}
	p.mu.Unlock()
	if last {
		if err := g.remove(); err != nil {
			fmt.Fprintf(os.Stderr, "pm2go: %q: cgroup %s not removed: %v\n", p.name(), g.dir, err)
		}
	}
}

// pollCgroup reads the counters of g and emits an event for new hits.
func (p *Proc) pollCgroup(g *cgroup) {
	s := g.stats()
	p.mu.Lock()
	dOOM := s.oom - g.seenOOM()
	dThr := s.throttled - g.seenThrottled()
	dUs := s.throttledUs - g.seenThrottledUs()
	g.baseOOM, g.baseThrottled, g.baseThrottledUs = s.oom, s.throttled, s.throttledUs
	if dOOM > 0 {
		p.lim.oom += dOOM
	}
	if dThr > 0 {
		p.lim.throttled += dThr
	}
	if dUs > 0 {
		p.lim.throttledUs += dUs
	}
	p.lim.current = s.current
	throttleEvent := dThr > 0 && !p.lim.evented
	if throttleEvent {
		p.lim.evented = true
	}
	p.mu.Unlock()
	if dOOM > 0 {
		p.emit("limit", "oom_kill")
	}
	if throttleEvent {
		p.emit("limit", "cpu_throttled")
	}
}

// pollLimits is called by the sampler for every process.
func (p *Proc) pollLimits() {
	p.mu.Lock()
	g := p.cg
	p.mu.Unlock()
	if g != nil {
		p.pollCgroup(g)
	}
}

// adoptCgroup finds the cgroup of an adopted child again.
func (p *Proc) adoptCgroup(c *child) {
	if !p.cfg.HasLimits() {
		return
	}
	g := cgEnv.openCgroup(p.cfg, p.instance)
	if g == nil {
		fmt.Fprintf(os.Stderr, "pm2go: %q: limits are configured but the process is not in a cgroup of ours; they apply from the next start\n", p.cfg.Name)
		return
	}
	g.refs = 1
	p.mu.Lock()
	p.cg = g
	p.mu.Unlock()
	c.cg = g
	c.exit.set(func() { p.cgroupReleased(g) })
}

// limitInfo fills ProcessInfo.Limits. Caller holds p.mu.
func (p *Proc) limitInfo() *common.LimitInfo {
	if !p.cfg.HasLimits() {
		return nil
	}
	li := &common.LimitInfo{MemoryCurrent: p.lim.current, OOMKills: p.lim.oom,
		Throttled: p.lim.throttled, ThrottledMs: p.lim.throttledUs / 1000}
	if p.cg != nil {
		li.Cgroup = p.cg.dir
	}
	return li
}
