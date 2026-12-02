package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Rule types.
const (
	TypeSystemCPU     = "system_cpu"     // percent
	TypeSystemMemory  = "system_memory"  // percent
	TypeSystemDisk    = "system_disk"    // percent
	TypeSystemLoad    = "system_load"    // load1 per CPU core x100 (100 = one runnable task per core)
	TypeSystemMount   = "system_mount"   // percent used of one mount point (Rule.Mount, glob, empty = every mount)
	TypeProcFDs       = "proc_fds"       // open file descriptors of the busiest instance (hostmetrics.go)
	TypeProcCPU       = "proc_cpu"       // percent of one core, summed over instances
	TypeProcMemory    = "proc_memory"    // MB, summed over instances
	TypeProcStatus    = "proc_status"    // an instance is errored (crash loop gave up)
	TypeProcUnhealthy = "proc_unhealthy" // an instance fails its health check (state unhealthy)
	TypeRestartLoop   = "restart_loop"   // Count crashes within WindowS
	TypeLogErrors     = "log_errors"     // Count matching log lines within WindowS
	TypeServerOffl    = "server_offline"
	TypeDeployment    = "deployment"       // a process started running a new git revision within WindowS (default 60 s)
	TypeCustomMetric  = "custom_metric"    // an SDK metric of a process compared with Threshold
	TypeRouteLatency  = "route_latency"    // p95 latency (ms) of a route above Threshold over WindowS (tracing.go)
	TypeRouteErrors   = "route_error_rate" // share of 5xx responses of a route above Threshold percent over WindowS (tracing.go)
	TypeAgentOutdated = "agent_outdated"   // the host runs a pm2go older than the newest release, known for Threshold days
	TypeProtocolOld   = "protocol_old"     // the agent protocol is older than the hub minimum (version_skew.go)
	TypeUpdateFailed  = "update_failed"    // an update on the host failed or was rolled back within WindowS (default 24 h)
)

// Rule is one alert definition. Several rules of the same type with different
// levels give escalation: the highest firing level wins the notification.
type Rule struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Enabled        bool     `json:"enabled"`
	Level          string   `json:"level"`
	Type           string   `json:"type"`
	Server         string   `json:"server"`  // "" or "*" = all
	Process        string   `json:"process"` // "" or "*" = all
	Threshold      float64  `json:"threshold"`
	DurationS      int      `json:"duration_s"` // condition must hold this long before firing
	WindowS        int      `json:"window_s"`
	Count          int      `json:"count"`
	Pattern        string   `json:"pattern"`
	Stream         string   `json:"stream"`               // "", out, err
	Metric         string   `json:"metric,omitempty"`     // custom_metric: metric name
	Comparison     string   `json:"comparison,omitempty"` // custom_metric: ">" or "<"
	Route          string   `json:"route,omitempty"`      // route_latency, route_error_rate: route label, "" or "*" = every route
	Mount          string   `json:"mount,omitempty"`      // system_mount: mount point glob, "" or "*" = every mount
	RepeatS        int      `json:"repeat_s"`             // remind while still firing; 0 = never
	NotifyResolved bool     `json:"notify_resolved"`
	Chats          []string `json:"chats"` // Telegram chat ids (rules from before destinations); see Destinations
	// Destinations are alert channel ids. With Chats also empty the rule goes to every enabled channel whose minimum level allows it.
	Destinations []string `json:"destinations"`
	// Workflow fields (alert_ack.go, flap.go). All optional; zero values keep the old behaviour.
	Description string `json:"description,omitempty"`   // what the rule watches, shown in the UI and in messages
	RunbookURL  string `json:"runbook_url,omitempty"`   // http or https link to the runbook, appended to notifications
	FlapCount   int    `json:"flap_count,omitempty"`    // more than this many fire/resolve cycles in the window = flapping; 0 = 4, -1 = detection off
	FlapWindowS int    `json:"flap_window_s,omitempty"` // 0 = 1800
	// FlapNotifyCritical: a critical rule sends one reminder an hour while it flaps. nil = on.
	FlapNotifyCritical *bool `json:"flap_notify_critical,omitempty"`
	// log_pattern fields (alerts_logpattern.go). Pattern, Stream, Count and WindowS are shared with log_errors.
	MatchMode  string `json:"match_mode,omitempty"`  // contains (default) or regex
	IgnoreCase bool   `json:"ignore_case,omitempty"` // compare without regard to case
	Scope      string `json:"scope,omitempty"`       // process (default), namespace or host
	re         *regexp.Regexp
	needle     string // compiled plain-text matcher of a log_pattern rule
}

func (r *Rule) Validate() error {
	if strings.TrimSpace(r.Name) == "" {
		return errors.New("name is required")
	}
	if !validLevel(r.Level) {
		return fmt.Errorf("level must be info, warning or critical")
	}
	switch r.Type {
	case TypeSystemCPU, TypeSystemMemory, TypeSystemDisk, TypeSystemLoad, TypeProcCPU, TypeProcMemory, TypeSystemMount, TypeProcFDs:
		if r.Threshold <= 0 {
			return errors.New("threshold must be > 0")
		}
		if r.Type == TypeSystemMount {
			if _, err := path.Match(r.Mount, "/"); err != nil {
				return fmt.Errorf("mount: %w", err)
			}
		}
	case TypeRestartLoop, TypeLogErrors:
		if r.Count <= 0 || r.WindowS <= 0 {
			return errors.New("count and window_s must be > 0")
		}
		if r.Type == TypeLogErrors && r.Pattern != "" {
			if _, err := regexp.Compile(r.Pattern); err != nil {
				return fmt.Errorf("pattern: %w", err)
			}
		}
	case TypeLogPattern:
		if err := r.validateLogPattern(); err != nil {
			return err
		}
	case TypeCustomMetric:
		if strings.TrimSpace(r.Metric) == "" || len(r.Metric) > 200 {
			return errors.New("metric is required (at most 200 characters)")
		}
		if r.Comparison != ">" && r.Comparison != "<" {
			return errors.New(`comparison must be ">" or "<"`)
		}
	case TypeRouteLatency, TypeRouteErrors:
		if err := r.validateRoute(); err != nil {
			return err
		}
	case TypeProcStatus, TypeProcUnhealthy, TypeServerOffl, TypeBackupStale, TypeBackupFailed, TypeProtocolOld:
	case TypeAgentOutdated:
		if r.Threshold < 0 {
			return errors.New("threshold (days) must be >= 0")
		}
	case TypeUpdateFailed:
		if r.WindowS < 0 {
			return errors.New("window_s must be >= 0")
		}
	case TypeDeployment:
		if r.WindowS < 0 {
			return errors.New("window_s must be >= 0")
		}
	default:
		return fmt.Errorf("unknown type %q", r.Type)
	}
	if r.Stream != "" && r.Stream != "out" && r.Stream != "err" {
		return errors.New("stream must be out, err or empty")
	}
	if r.DurationS < 0 || r.RepeatS < 0 {
		return errors.New("duration_s and repeat_s must be >= 0")
	}
	return r.validateWorkflow()
}

func matches(pattern, s string) bool { return pattern == "" || pattern == "*" || pattern == s }

// AlertState is one tracked (rule, server, process) condition.
type AlertState struct {
	RuleID    int64   `json:"rule_id"`
	RuleName  string  `json:"rule_name"`
	Level     string  `json:"level"`
	Type      string  `json:"type"`
	Server    string  `json:"server"`
	Process   string  `json:"process"`
	State     string  `json:"state"` // pending, firing
	Since     int64   `json:"since"` // unix ms the condition became true
	FiredAt   int64   `json:"fired_at,omitempty"`
	Value     float64 `json:"value"`
	Detail    string  `json:"detail"`
	Suppress  bool    `json:"suppressed"` // a higher level alert covers this one
	lastNote  time.Time
	notified  bool
	histID    int64 // alert_history row of the firing record, 0 = none yet
	silRec    bool  // a silenced firing record was written
	falseFrom time.Time
	rule      *Rule
	AlertWorkflow
}

const recoverAfter = 10 * time.Second

// Engine evaluates rules against registry state on a timer.
type Engine struct {
	store *Store
	reg   *Registry
	notif *Dispatcher
	sil   *Silences
	now   func() time.Time

	mu     sync.Mutex
	rules  []*Rule
	states map[string]*AlertState
	flaps  map[string]*flapState // flap.go, guarded by mu

	lpMu          sync.Mutex // log_pattern read positions and budgets (alerts_logpattern.go)
	lpProcs       map[string]*lpProc
	lpBudgets     map[string]*lpBudget
	lpLinesPerSec int // 0 = logBudgetPerSecond; tests lower it

	tick atomic.Int64 // unix nanoseconds of the last Evaluate, for the heartbeat health check
}

func NewEngine(store *Store, reg *Registry, n *Dispatcher) (*Engine, error) {
	e := &Engine{store: store, reg: reg, notif: n, sil: NewSilences(store), now: time.Now, states: map[string]*AlertState{}}
	if err := e.loadRules(); err != nil {
		return nil, err
	}
	if len(e.rules) == 0 {
		if err := e.seedDefaults(); err != nil {
			return nil, err
		}
	}
	if err := e.ensureProtocolRule(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Engine) loadRules() error {
	rows, err := e.store.db.Query(`SELECT id, body FROM alert_rules ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var rules []*Rule
	for rows.Next() {
		var id int64
		var body string
		if err := rows.Scan(&id, &body); err != nil {
			return err
		}
		var r Rule
		if json.Unmarshal([]byte(body), &r) != nil {
			continue
		}
		r.ID = id
		compileRule(&r)
		rules = append(rules, &r)
	}
	e.mu.Lock()
	e.rules = rules
	e.mu.Unlock()
	return rows.Err()
}

func compileRule(r *Rule) {
	if r.Type == TypeLogPattern {
		compileLogPattern(r)
		return
	}
	p := r.Pattern
	if p == "" {
		p = errorLine.String()
	}
	r.re, _ = regexp.Compile(p)
}

func (e *Engine) seedDefaults() error {
	defs := []Rule{
		{Name: "Process crashed and gave up", Level: "critical", Type: TypeProcStatus, NotifyResolved: true},
		{Name: "Restart loop", Level: "warning", Type: TypeRestartLoop, Count: 3, WindowS: 300, NotifyResolved: true},
		{Name: "Restart loop (severe)", Level: "critical", Type: TypeRestartLoop, Count: 10, WindowS: 300, NotifyResolved: true},
		{Name: "Process CPU high", Level: "warning", Type: TypeProcCPU, Threshold: 80, DurationS: 300, RepeatS: 1800, NotifyResolved: true},
		{Name: "Process CPU very high", Level: "critical", Type: TypeProcCPU, Threshold: 95, DurationS: 120, RepeatS: 900, NotifyResolved: true},
		{Name: "Server memory high", Level: "warning", Type: TypeSystemMemory, Threshold: 85, DurationS: 300, RepeatS: 1800, NotifyResolved: true},
		{Name: "Server memory critical", Level: "critical", Type: TypeSystemMemory, Threshold: 95, DurationS: 120, RepeatS: 900, NotifyResolved: true},
		{Name: "Server CPU high", Level: "warning", Type: TypeSystemCPU, Threshold: 85, DurationS: 600, RepeatS: 1800, NotifyResolved: true},
		{Name: "Disk filling up", Level: "warning", Type: TypeSystemDisk, Threshold: 85, DurationS: 60, RepeatS: 3600, NotifyResolved: true},
		{Name: "Disk almost full", Level: "critical", Type: TypeSystemDisk, Threshold: 95, DurationS: 60, RepeatS: 900, NotifyResolved: true},
		{Name: "Server offline", Level: "critical", Type: TypeServerOffl, DurationS: 60, RepeatS: 900, NotifyResolved: true},
		{Name: "Error burst", Level: "warning", Type: TypeLogErrors, Count: 10, WindowS: 60, NotifyResolved: true},
		{Name: "Error flood", Level: "critical", Type: TypeLogErrors, Count: 100, WindowS: 60, NotifyResolved: true},
	}
	for _, d := range defs {
		d.Enabled = true
		if _, err := e.AddRule(d); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) Rules() []Rule {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Rule, len(e.rules))
	for i, r := range e.rules {
		out[i] = *r
	}
	return out
}

func (e *Engine) AddRule(r Rule) (Rule, error) {
	if err := r.Validate(); err != nil {
		return r, err
	}
	b, _ := json.Marshal(r)
	res, err := e.store.db.Exec(`INSERT INTO alert_rules(body) VALUES(?)`, string(b))
	if err != nil {
		return r, err
	}
	r.ID, _ = res.LastInsertId()
	compileRule(&r)
	e.mu.Lock()
	e.rules = append(e.rules, &r)
	e.mu.Unlock()
	return r, nil
}

func (e *Engine) UpdateRule(id int64, r Rule) (Rule, error) {
	r.ID = id
	if err := r.Validate(); err != nil {
		return r, err
	}
	b, _ := json.Marshal(r)
	res, err := e.store.db.Exec(`UPDATE alert_rules SET body=? WHERE id=?`, string(b), id)
	if err != nil {
		return r, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return r, errors.New("rule not found")
	}
	compileRule(&r)
	e.mu.Lock()
	for i, old := range e.rules {
		if old.ID == id {
			e.rules[i] = &r
		}
	}
	e.dropStates(id)
	e.mu.Unlock()
	return r, nil
}

func (e *Engine) DeleteRule(id int64) error {
	if _, err := e.store.db.Exec(`DELETE FROM alert_rules WHERE id=?`, id); err != nil {
		return err
	}
	e.mu.Lock()
	kept := e.rules[:0]
	for _, r := range e.rules {
		if r.ID != id {
			kept = append(kept, r)
		}
	}
	e.rules = kept
	e.dropStates(id)
	e.mu.Unlock()
	return nil
}

// dropStates forgets live state of a rule. Caller holds e.mu.
func (e *Engine) dropStates(id int64) {
	for k, s := range e.states {
		if s.RuleID == id {
			delete(e.states, k)
		}
	}
	e.dropFlaps(id)
}

// Active returns pending and firing alerts, most severe first.
func (e *Engine) Active() []AlertState {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]AlertState, 0, len(e.states))
	for _, s := range e.states {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if levelRank[out[i].Level] != levelRank[out[j].Level] {
			return levelRank[out[i].Level] > levelRank[out[j].Level]
		}
		return out[i].Since > out[j].Since
	})
	return out
}

type observation struct {
	server, proc string
	hit          bool
	value        float64
	detail       string
}

// Run evaluates on a ticker until stop closes.
func (e *Engine) Run(every time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			e.Evaluate()
		}
	}
}

// Evaluate runs one pass over all enabled rules.
func (e *Engine) Evaluate() {
	e.tick.Store(time.Now().UnixNano())
	e.mu.Lock()
	rules := make([]*Rule, 0, len(e.rules))
	for _, r := range e.rules {
		if r.Enabled {
			rules = append(rules, r)
		}
	}
	e.mu.Unlock()
	servers := e.reg.States()
	now := e.now()
	seen := map[string]bool{}
	for _, r := range rules {
		for _, o := range e.observe(r, servers, now) {
			key := fmt.Sprintf("%d|%s|%s", r.ID, o.server, o.proc)
			seen[key] = true
			e.apply(r, key, o, now)
		}
	}
	// states whose rule vanished or is disabled, or whose target disappeared
	e.mu.Lock()
	var gone []*AlertState
	for k, s := range e.states {
		if !seen[k] {
			gone = append(gone, s)
		}
	}
	e.mu.Unlock()
	for _, s := range gone {
		key := fmt.Sprintf("%d|%s|%s", s.RuleID, s.Server, s.Process)
		e.apply(s.rule, key, observation{server: s.Server, proc: s.Process, hit: false}, now)
	}
	e.markSuppression()
}

func (e *Engine) observe(r *Rule, servers []ServerState, now time.Time) []observation {
	if r.Type == TypeBackupStale || r.Type == TypeBackupFailed { // hub-wide, backup_alerts.go
		return e.observeBackup(r, now)
	}
	var out []observation
	for _, sv := range servers {
		if !matches(r.Server, sv.Name) {
			continue
		}
		switch r.Type {
		case TypeServerOffl:
			ago := now.Sub(time.UnixMilli(sv.LastSeen))
			hit := !sv.Online && ago > 0
			out = append(out, observation{server: sv.Name, hit: hit, value: ago.Seconds(),
				detail: fmt.Sprintf("no data for %s", ago.Round(time.Second))})
			continue
		case TypeProtocolOld: // needs the hello only, not a snapshot
			out = append(out, observeProtocol(r, sv))
			continue
		}
		if !sv.Online || sv.Snapshot == nil {
			continue // offline hosts are covered by the offline rule
		}
		sy := sv.Snapshot.System
		switch r.Type {
		case TypeSystemCPU:
			out = append(out, observation{server: sv.Name, hit: sy.CPU > r.Threshold, value: sy.CPU,
				detail: fmt.Sprintf("CPU %.1f%% (threshold %.0f%%)", sy.CPU, r.Threshold)})
		case TypeSystemMemory:
			out = append(out, observation{server: sv.Name, hit: sy.MemPercent > r.Threshold, value: sy.MemPercent,
				detail: fmt.Sprintf("memory %.1f%% of %s (threshold %.0f%%)", sy.MemPercent, humanBytes(sy.MemTotal), r.Threshold)})
		case TypeSystemDisk:
			out = append(out, observation{server: sv.Name, hit: sy.DiskPct > r.Threshold, value: sy.DiskPct,
				detail: fmt.Sprintf("disk %.1f%% of %s (threshold %.0f%%)", sy.DiskPct, humanBytes(sy.DiskTotal), r.Threshold)})
		case TypeSystemLoad:
			per := sy.Load1 / float64(max(1, sy.CPUCount)) * 100
			out = append(out, observation{server: sv.Name, hit: per > r.Threshold, value: per,
				detail: fmt.Sprintf("load1 %.2f on %d cores (%.0f%% per core, threshold %.0f%%)", sy.Load1, sy.CPUCount, per, r.Threshold)})
		case TypeSystemMount:
			out = append(out, observeMounts(r, sv)...)
		case TypeProcCPU, TypeProcMemory, TypeProcStatus, TypeProcUnhealthy, TypeRestartLoop, TypeLogErrors, TypeProcFDs:
			out = append(out, e.observeProcs(r, sv, now)...)
		case TypeLogPattern:
			out = append(out, e.observeLogPattern(r, sv, now)...)
		case TypeDeployment:
			out = append(out, e.observeDeployments(r, sv.Name, now)...)
		case TypeCustomMetric:
			out = append(out, e.observeCustom(r, sv)...)
		case TypeAgentOutdated, TypeUpdateFailed:
			out = append(out, e.observeUpdates(r, sv, now)...)
		case TypeRouteLatency, TypeRouteErrors:
			out = append(out, e.observeRoutes(r, sv, now)...)
		}
	}
	return out
}

type agg struct {
	cpu        float64
	mem        int64
	errored    int
	unhealthy  int
	fds        int
	lastDetail string
	count      int
}

func (e *Engine) observeProcs(r *Rule, sv ServerState, now time.Time) []observation {
	byName := map[string]*agg{}
	for _, p := range sv.Snapshot.Processes {
		if !matches(r.Process, p.Name) {
			continue
		}
		a := byName[p.Name]
		if a == nil {
			a = &agg{}
			byName[p.Name] = a
		}
		a.cpu += p.CPU
		a.mem += p.MemoryB
		a.fds = max(a.fds, p.Fds)
		a.count++
		if p.Status == common.StatusErrored {
			a.errored++
		}
		if p.Health == common.HealthUnhealthy {
			a.unhealthy++
			a.lastDetail = p.HealthDetail
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []observation
	for _, n := range names {
		a := byName[n]
		o := observation{server: sv.Name, proc: n}
		switch r.Type {
		case TypeProcCPU:
			o.hit, o.value = a.cpu > r.Threshold, a.cpu
			o.detail = fmt.Sprintf("CPU %.1f%% across %d instance(s) (threshold %.0f%%)", a.cpu, a.count, r.Threshold)
		case TypeProcMemory:
			mb := float64(a.mem) / (1 << 20)
			o.hit, o.value = mb > r.Threshold, mb
			o.detail = fmt.Sprintf("memory %.0f MB across %d instance(s) (threshold %.0f MB)", mb, a.count, r.Threshold)
		case TypeProcFDs:
			o.hit, o.value = float64(a.fds) > r.Threshold, float64(a.fds)
			o.detail = fmt.Sprintf("%d open file descriptors in the busiest of %d instance(s) (threshold %.0f)", a.fds, a.count, r.Threshold)
		case TypeProcStatus:
			o.hit, o.value = a.errored > 0, float64(a.errored)
			o.detail = fmt.Sprintf("%d of %d instance(s) errored", a.errored, a.count)
		case TypeProcUnhealthy:
			o.hit, o.value = a.unhealthy > 0, float64(a.unhealthy)
			o.detail = fmt.Sprintf("%d of %d instance(s) unhealthy", a.unhealthy, a.count)
			if a.unhealthy > 0 && a.lastDetail != "" {
				o.detail += ": " + a.lastDetail
			}
		case TypeRestartLoop:
			c := e.reg.CrashCount(sv.Name, n, time.Duration(r.WindowS)*time.Second)
			o.hit, o.value = c >= r.Count, float64(c)
			o.detail = fmt.Sprintf("%d crashes in %s (threshold %d)", c, time.Duration(r.WindowS)*time.Second, r.Count)
		case TypeLogErrors:
			c := 0
			for _, l := range e.reg.LogsSince(sv.Name, n, now.Add(-time.Duration(r.WindowS)*time.Second)) {
				if r.Stream != "" && l.Stream != r.Stream {
					continue
				}
				if r.re != nil && r.re.MatchString(l.Line) {
					c++
				}
			}
			o.hit, o.value = c >= r.Count, float64(c)
			o.detail = fmt.Sprintf("%d matching log lines in %s (threshold %d)", c, time.Duration(r.WindowS)*time.Second, r.Count)
		}
		out = append(out, o)
	}
	return out
}

// apply advances the state machine for one (rule, target).
func (e *Engine) apply(r *Rule, key string, o observation, now time.Time) {
	e.mu.Lock()
	s := e.states[key]
	if o.hit {
		if s == nil {
			s = &AlertState{RuleID: r.ID, RuleName: r.Name, Level: r.Level, Type: r.Type,
				Server: o.server, Process: o.proc, State: "pending", Since: now.UnixMilli(), rule: r}
			s.Key = key
			e.states[key] = s
		}
		s.falseFrom = time.Time{}
		s.Value, s.Detail, s.rule, s.RuleName, s.Level = o.value, o.detail, r, r.Name, r.Level
		s.RunbookURL, s.Description = safeRunbook(r.RunbookURL), r.Description
		if s.State == "pending" && now.Sub(time.UnixMilli(s.Since)) >= time.Duration(r.DurationS)*time.Second {
			s.State, s.FiredAt = "firing", now.UnixMilli()
			e.flapFired(s, key, now)
		}
		e.mu.Unlock()
		return
	}
	if s == nil {
		e.mu.Unlock()
		return
	}
	if s.State == "pending" {
		delete(e.states, key)
		e.mu.Unlock()
		return
	}
	if s.falseFrom.IsZero() {
		s.falseFrom = now
	}
	if now.Sub(s.falseFrom) < recoverAfter {
		e.mu.Unlock()
		return
	}
	delete(e.states, key)
	rule := s.rule
	notified := s.notified
	st := *s
	flap := e.flapResolved(&st, key, now) // an acknowledgement ends with the alert (the state is gone)
	e.mu.Unlock()
	notify := rule != nil && rule.NotifyResolved && notified && !flap.quiet
	silenced := notify && silencedBy(e.sil.Current(now), now, st.RuleName, st.Server, st.Process, st.Level)
	id := e.record(st, "resolved", silenced)
	if notify && !silenced {
		e.notif.Notify(Message{State: StateResolved, Level: st.Level, Rule: st.RuleName, Server: st.Server, Process: st.Process,
			Detail: fmt.Sprintf("was firing for %s", now.Sub(time.UnixMilli(st.FiredAt)).Round(time.Second)), Time: now,
			Runbook: safeRunbook(rule.RunbookURL), Description: rule.Description},
			Route{Destinations: rule.Destinations, Chats: rule.Chats, HistoryID: id})
	}
	e.flapAnnounce(&st, flap, now)
}

// markSuppression flags lower-level firing alerts covered by a higher one for
// the same target and type, then sends due notifications and reminders.
func (e *Engine) markSuppression() {
	now := e.now()
	type send struct {
		p       *AlertState
		s       AlertState
		rule    *Rule
		rem     bool
		silent  bool   // only write the silenced history row
		flapRem string // set: a flapping reminder with this detail (flap.go)
	}
	var sends []send
	sils := e.sil.Current(now)
	e.mu.Lock()
	e.flapExits(now)
	top := map[string]int{}
	for _, s := range e.states {
		if s.State != "firing" {
			continue
		}
		g := s.Type + "|" + s.Server + "|" + s.Process
		if levelRank[s.Level] > top[g] {
			top[g] = levelRank[s.Level]
		}
	}
	for _, s := range e.states {
		if s.State != "firing" {
			s.Suppress = false
			continue
		}
		g := s.Type + "|" + s.Server + "|" + s.Process
		s.Suppress = levelRank[s.Level] < top[g]
		if s.Suppress || s.rule == nil {
			continue
		}
		silenced := silencedBy(sils, now, s.RuleName, s.Server, s.Process, s.Level)
		s.expireAck(now)
		if s.Flapping { // flap.go: no firing messages while flapping, only the critical hourly reminder
			if x, ok := e.flapReminder(s, now, silenced); ok {
				sends = append(sends, send{p: s, s: *s, rule: s.rule, rem: true, flapRem: x})
			}
			continue
		}
		if !s.notified {
			if silenced { // keep it unsent so it goes out when the silence ends and the alert still fires
				if !s.silRec {
					s.silRec = true
					sends = append(sends, send{p: s, s: *s, silent: true})
				}
				continue
			}
			s.notified, s.lastNote = true, now
			sends = append(sends, send{p: s, s: *s, rule: s.rule})
			s.flapExit = false // the copy in the send keeps it for the message text
		} else if s.rule.RepeatS > 0 && !silenced && !s.Acked && now.Sub(s.lastNote) >= time.Duration(s.rule.RepeatS)*time.Second {
			s.lastNote = now
			sends = append(sends, send{p: s, s: *s, rule: s.rule, rem: true})
		}
	}
	e.mu.Unlock()
	for _, x := range sends {
		if x.silent {
			id := e.record(x.s, "firing", true)
			e.mu.Lock()
			x.p.histID = id
			e.mu.Unlock()
			continue
		}
		detail := x.s.Detail
		hist := x.s.histID
		switch {
		case x.flapRem != "":
			detail = x.flapRem + ": " + detail
		case x.s.flapExit:
			detail = "no longer flapping, still firing: " + detail
		case x.rem:
			detail = fmt.Sprintf("still firing after %s: %s", now.Sub(time.UnixMilli(x.s.FiredAt)).Round(time.Second), detail)
		case x.s.silRec:
			detail = "silence ended, still firing: " + detail
		}
		if hist == 0 && !x.rem && x.flapRem == "" {
			hist = e.record(x.s, "firing", false)
			e.mu.Lock()
			x.p.histID = hist
			e.mu.Unlock()
		}
		e.notif.Notify(Message{State: StateFiring, Level: x.s.Level, Rule: x.s.RuleName, Server: x.s.Server, Process: x.s.Process,
			Detail: detail, Time: now, Runbook: safeRunbook(x.rule.RunbookURL), Description: x.rule.Description, AlertKey: x.s.Key},
			Route{Destinations: x.rule.Destinations, Chats: x.rule.Chats, HistoryID: hist})
	}
}

// record writes one alert_history row and returns its id (0 on failure).
// silenced marks a transition that was not sent because a silence matched.
func (e *Engine) record(s AlertState, state string, silenced bool) int64 {
	res, err := e.store.db.Exec(`INSERT INTO alert_history(ts,rule_id,rule_name,level,server,proc,state,message,value,notified,silenced) VALUES(?,?,?,?,?,?,?,?,?,0,?)`,
		e.now().UnixMilli(), s.RuleID, s.RuleName, s.Level, s.Server, s.Process, state, s.Detail, s.Value, b2i(silenced))
	if err != nil {
		log.Printf("record alert: %v", err)
		return 0
	}
	id, _ := res.LastInsertId()
	return id
}

func humanBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
	}
	return fmt.Sprintf("%d B", b)
}

// History returns recent alert transitions, newest first.
func (e *Engine) History(limit int) ([]map[string]any, error) {
	rows, err := e.store.db.Query(`SELECT id,ts,rule_id,rule_name,level,server,proc,state,message,value,COALESCE(notified,0),notify_error,silenced FROM alert_history ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, ts, ruleID, notified, silenced int64
		var name, level, server, proc, state, msg, nerr string
		var val float64
		if err := rows.Scan(&id, &ts, &ruleID, &name, &level, &server, &proc, &state, &msg, &val, &notified, &nerr, &silenced); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "ts": ts, "rule_id": ruleID, "rule_name": name, "level": level,
			"server": server, "process": proc, "state": state, "message": msg, "value": val, "notified": notified > 0, "notified_count": notified,
			"notify_error": nerr, "silenced": silenced == 1})
	}
	return out, rows.Err()
}
