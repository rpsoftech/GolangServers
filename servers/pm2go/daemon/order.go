package daemon

import (
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Start order between apps (depends_on). The graph and the cycle check are in
// common.StartOrder; this file holds the daemon side: validation, the gate a
// supervise loop waits at before its first start, and the ordering of
// reload and restart. See docs/knowledge-base/pm2go-health.md.

// depPollInterval is how often the gate looks at its dependencies.
var depPollInterval = 100 * time.Millisecond

// validateHealthAndOrder checks the health_check and depends_on blocks.
func validateHealthAndOrder(cfg *common.AppConfig) error {
	if cfg.HealthCheck != nil {
		if err := cfg.HealthCheck.Validate(); err != nil {
			return err
		}
	}
	return common.ValidateDependencies(cfg.Name, cfg.DependsOn)
}

// checkDependencyCycle refuses a config that would close a cycle with the
// apps that are already known.
func (m *Manager) checkDependencyCycle(cfg common.AppConfig) error {
	if len(cfg.DependsOn) == 0 {
		return nil
	}
	m.mu.Lock()
	seen := map[string]bool{cfg.Name: true}
	apps := []common.AppConfig{cfg}
	for _, p := range m.procs {
		c, _ := p.config()
		if !seen[c.Name] {
			seen[c.Name] = true
			apps = append(apps, c)
		}
	}
	m.mu.Unlock()
	_, err := common.StartOrder(apps)
	return err
}

// depStatus says whether the dependency is met. A non-empty fatal message
// means it can never be met (the check is not configured), so waiting is
// pointless.
func (m *Manager) depStatus(d common.Dependency) (met bool, why, fatal string) {
	m.mu.Lock()
	ps := m.byName(d.Name)
	m.mu.Unlock()
	if len(ps) == 0 {
		return false, "not started", ""
	}
	cond := d.ConditionOrDefault()
	for _, p := range ps {
		p.mu.Lock()
		status, hs, hc := p.status, p.hs.state, p.cfg.HealthCheck
		p.mu.Unlock()
		if cond == common.DepHealthy && hc == nil {
			return false, "", fmt.Sprintf("%q has no health_check, condition healthy cannot be met", d.Name)
		}
		// online already means ready for an app with wait_ready: it stays launching until it signals.
		if status != common.StatusOnline {
			return false, "status " + status, ""
		}
		if cond == common.DepHealthy && hs != common.HealthHealthy {
			if hs == "" {
				hs = common.HealthUnknown
			}
			return false, "health " + hs, ""
		}
	}
	return true, "", ""
}

// awaitDependencies blocks the first start of a process until every
// dependency is met. It returns false when the loop must end: the process
// was stopped, or a dependency timed out with on_timeout fail (the process is
// then errored). A process taken over from a previous daemon is already
// running and is not held back.
func (p *Proc) awaitDependencies(stopCh chan struct{}) bool {
	p.mu.Lock()
	deps := append([]common.Dependency{}, p.cfg.DependsOn...)
	adopted := p.adopted != nil
	name := p.cfg.Name
	p.mu.Unlock()
	if adopted || len(deps) == 0 {
		return true
	}
	for _, d := range deps {
		deadline := time.NewTimer(time.Duration(d.Timeout()) * time.Millisecond)
		poll := time.NewTicker(depPollInterval)
		var last string
		met := false
		for !met {
			ok, why, fatal := p.m.depStatus(d)
			if fatal != "" {
				deadline.Stop()
				poll.Stop()
				return p.dependencyFailed(name, fatal)
			}
			if ok {
				met = true
				break
			}
			if why != last {
				last = why
				p.mu.Lock()
				p.lastErr = fmt.Sprintf("waiting for %s (%s): %s", d.Name, d.ConditionOrDefault(), why)
				p.mu.Unlock()
				p.m.markDirty()
			}
			select {
			case <-stopCh:
				deadline.Stop()
				poll.Stop()
				p.mu.Lock()
				p.lastErr = ""
				p.mu.Unlock()
				p.setStatus(common.StatusStopped, "manual")
				return false
			case <-deadline.C:
				poll.Stop()
				msg := fmt.Sprintf("dependency %s not %s after %dms (%s)", d.Name, d.ConditionOrDefault(), d.Timeout(), last)
				if d.OnTimeoutOrDefault() == common.OnTimeoutStartAnyway {
					fmt.Fprintf(os.Stderr, "pm2go: %q: %s, starting anyway\n", name, msg)
					met = true
					continue
				}
				return p.dependencyFailed(name, msg)
			case <-poll.C:
			}
		}
		deadline.Stop()
		poll.Stop()
	}
	p.mu.Lock()
	p.lastErr = "" // the waiting note ends; a failure keeps its message
	p.mu.Unlock()
	return true
}

func (p *Proc) dependencyFailed(name, msg string) bool {
	fmt.Fprintf(os.Stderr, "pm2go: %q: %s\n", name, msg)
	p.mu.Lock()
	p.lastErr = msg
	p.unstable++
	p.mu.Unlock()
	p.setStatus(common.StatusErrored, "dependency_timeout")
	return false
}

// orderLevels groups the processes of ps by depth in depends_on: level 0
// holds apps without a dependency inside ps, level 1 the apps that need
// level 0, and so on. Dependencies outside ps do not count (they stay as
// they are). A single level means there is nothing to order.
func (m *Manager) orderLevels(ps []*Proc) [][]*Proc {
	byName := map[string][]*Proc{}
	var apps []common.AppConfig
	for _, p := range ps {
		c, _ := p.config()
		if _, ok := byName[c.Name]; !ok {
			apps = append(apps, c)
		}
		byName[c.Name] = append(byName[c.Name], p)
	}
	order, err := common.StartOrder(apps)
	if err != nil {
		return [][]*Proc{ps} // a cycle cannot exist in the table; stay safe and do not order
	}
	depth := map[string]int{}
	maxDepth := 0
	for _, a := range order {
		d := 0
		for _, dep := range a.DependsOn {
			if _, in := byName[dep.Name]; in && depth[dep.Name]+1 > d {
				d = depth[dep.Name] + 1
			}
		}
		depth[a.Name] = d
		maxDepth = max(maxDepth, d)
	}
	levels := make([][]*Proc, maxDepth+1)
	for _, a := range order {
		levels[depth[a.Name]] = append(levels[depth[a.Name]], byName[a.Name]...)
	}
	return levels
}

// reloadLevels orders the per-app groups of a reload by start order.
func (m *Manager) reloadLevels(groups map[string][]*Proc) [][][]*Proc {
	var all []*Proc
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		all = append(all, groups[n]...)
	}
	var out [][][]*Proc
	for _, level := range m.orderLevels(all) {
		seen := map[string]bool{}
		var gs [][]*Proc
		for _, p := range level {
			n := p.name()
			if !seen[n] {
				seen[n] = true
				gs = append(gs, groups[n])
			}
		}
		if len(gs) > 0 {
			out = append(out, gs)
		}
	}
	return out
}

// restartOrdered stops the processes in reverse start order (apps that
// depend on others first), then starts them in start order. Each start waits
// at its own dependency gate, so an app never comes up before its dependency.
func (m *Manager) restartOrdered(ps []*Proc, levels [][]*Proc) []common.ProcessInfo {
	for i := len(levels) - 1; i >= 0; i-- {
		parallel(levels[i], func(p *Proc) { p.Stop() })
	}
	for _, level := range levels {
		for _, p := range level {
			p.mu.Lock()
			p.restarts++
			p.mu.Unlock()
			p.Start()
		}
	}
	m.markDirty()
	return m.infos(ps)
}
