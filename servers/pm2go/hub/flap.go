package hub

import (
	"fmt"
	"time"
)

// Flapping detection (issue #136). A rule and target that fire and resolve
// more than flapCount times within flapWindow are marked flapping: one
// "flapping" message goes out, further firing and resolved messages are held
// until the pair has been stable for the whole window, and the alert stays
// visible in Active. A critical rule sends one reminder an hour meanwhile, so
// flapping never hides an outage. All state is guarded by Engine.mu.

const (
	defaultFlapCount  = 4
	defaultFlapWindow = 30 * time.Minute
	flapRemindEvery   = time.Hour
	maxFlapWindowS    = 7 * 24 * 3600
)

func (r *Rule) flapN() int {
	if r.FlapCount == 0 {
		return defaultFlapCount
	}
	return r.FlapCount
}

func (r *Rule) flapWindow() time.Duration {
	if r.FlapWindowS <= 0 {
		return defaultFlapWindow
	}
	return time.Duration(r.FlapWindowS) * time.Second
}

func (r *Rule) flapEnabled() bool { return r.FlapCount >= 0 }

func (r *Rule) flapCritical() bool { return r.FlapNotifyCritical == nil || *r.FlapNotifyCritical }

type flapState struct {
	resolves   []time.Time // resolve times inside the window
	window     time.Duration
	flapping   bool
	since      time.Time // flapping started
	lastEvent  time.Time // last fire or resolve
	lastRemind time.Time
	rule       string
	server     string
	process    string
	level      string
}

type flapResult struct {
	quiet   bool // hold the resolved message
	started bool // this resolve tipped the pair into flapping
	changes int
	window  time.Duration
}

// FlapInfo describes one flapping rule and target for the API.
type FlapInfo struct {
	Key     string `json:"key"`
	Rule    string `json:"rule"`
	Level   string `json:"level"`
	Server  string `json:"server"`
	Process string `json:"process"`
	Since   int64  `json:"since"`
	Changes int    `json:"changes"` // fire/resolve cycles inside the window
	Until   int64  `json:"until"`   // stable at this time if nothing changes
	Firing  bool   `json:"firing"`
}

func (e *Engine) flapOf(key string) *flapState {
	if e.flaps == nil {
		e.flaps = map[string]*flapState{}
	}
	return e.flaps[key]
}

// flapFired is called when a state starts firing. Caller holds e.mu.
func (e *Engine) flapFired(s *AlertState, key string, now time.Time) {
	if fs := e.flapOf(key); fs != nil {
		fs.lastEvent = now
		if fs.flapping {
			s.Flapping = true
		}
	}
}

// flapResolved records a resolve and says whether its message is held.
// Caller holds e.mu; s is the copy of the resolved state.
func (e *Engine) flapResolved(s *AlertState, key string, now time.Time) flapResult {
	r := s.rule
	if r == nil || !r.flapEnabled() || s.FiredAt == 0 {
		return flapResult{}
	}
	fs := e.flapOf(key)
	if fs == nil {
		fs = &flapState{}
		e.flaps[key] = fs
	}
	fs.window, fs.lastEvent = r.flapWindow(), now
	fs.rule, fs.server, fs.process, fs.level = s.RuleName, s.Server, s.Process, s.Level
	kept := fs.resolves[:0]
	for _, t := range fs.resolves {
		if now.Sub(t) < fs.window {
			kept = append(kept, t)
		}
	}
	fs.resolves = append(kept, now)
	res := flapResult{changes: len(fs.resolves), window: fs.window}
	if fs.flapping {
		res.quiet = true
		return res
	}
	if len(fs.resolves) > r.flapN() {
		fs.flapping, fs.since, fs.lastRemind = true, now, now
		res.quiet, res.started = true, true
	}
	return res
}

// flapAnnounce sends the single "flapping" message. It runs after the lock is released.
func (e *Engine) flapAnnounce(s *AlertState, res flapResult, now time.Time) {
	if !res.started || s.rule == nil {
		return
	}
	detail := fmt.Sprintf("fired and resolved %d times within %s. Firing and resolved messages are held until it has been stable for %s; it stays in the active list",
		res.changes, res.window.Round(time.Second), res.window.Round(time.Second))
	silenced := silencedBy(e.sil.Current(now), now, s.RuleName, s.Server, s.Process, s.Level)
	hs := *s
	hs.Detail = detail
	id := e.record(hs, "flapping", silenced)
	if silenced {
		return
	}
	e.notif.Notify(Message{State: StateFlapping, Level: s.Level, Rule: s.RuleName, Server: s.Server, Process: s.Process, Detail: detail, Time: now,
		Runbook: safeRunbook(s.rule.RunbookURL), Description: s.rule.Description},
		Route{Destinations: s.rule.Destinations, Chats: s.rule.Chats, HistoryID: id})
}

// flapExits ends flapping for pairs that were stable for their window and
// drops bookkeeping that no longer matters. A still firing alert is then sent
// by the normal path. Caller holds e.mu.
func (e *Engine) flapExits(now time.Time) {
	for k, fs := range e.flaps {
		if now.Sub(fs.lastEvent) < fs.window {
			continue
		}
		if fs.flapping {
			if s := e.states[k]; s != nil {
				s.Flapping, s.flapExit = false, true
			}
		}
		delete(e.flaps, k)
	}
}

// flapReminder returns the detail of the hourly reminder a critical rule
// sends while it flaps. Caller holds e.mu.
func (e *Engine) flapReminder(s *AlertState, now time.Time, silenced bool) (string, bool) {
	fs := e.flapOf(s.Key)
	if fs == nil || s.rule == nil || s.Level != "critical" || !s.rule.flapCritical() || s.Acked || silenced {
		return "", false
	}
	if now.Sub(fs.lastRemind) < flapRemindEvery {
		return "", false
	}
	fs.lastRemind = now
	return fmt.Sprintf("still flapping (%d cycles in %s)", len(fs.resolves), fs.window.Round(time.Second)), true
}

// dropFlaps forgets the flapping state of a rule. Caller holds e.mu.
func (e *Engine) dropFlaps(ruleID int64) {
	prefix := fmt.Sprintf("%d|", ruleID)
	for k := range e.flaps {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(e.flaps, k)
		}
	}
}

// Flapping lists the rule and target pairs that are flapping now, whether or not they fire at the moment.
func (e *Engine) Flapping() []FlapInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []FlapInfo{}
	for k, fs := range e.flaps {
		if !fs.flapping {
			continue
		}
		s := e.states[k]
		out = append(out, FlapInfo{Key: k, Rule: fs.rule, Level: fs.level, Server: fs.server, Process: fs.process, Since: fs.since.UnixMilli(),
			Changes: len(fs.resolves), Until: fs.lastEvent.Add(fs.window).UnixMilli(), Firing: s != nil && s.State == "firing"})
	}
	return out
}
