package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Health states reported in ProcessInfo.Health. See docs/knowledge-base/pm2go-health.md.
const (
	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
	HealthUnknown   = "unknown"
)

// Health check types and actions.
const (
	HealthHTTP    = "http"
	HealthTCP     = "tcp"
	HealthCommand = "command"

	ActionRestart = "restart"
	ActionAlert   = "alert"
	ActionNone    = "none"
)

// Defaults of the health_check block.
const (
	DefaultHealthIntervalMs   = 10000
	DefaultHealthTimeoutMs    = 5000
	DefaultHealthRetries      = 3
	DefaultHealthRestartCap   = 5
	DefaultHealthRestartWinMs = 10 * 60 * 1000
	DefaultDependTimeoutMs    = 60000
)

// Dependency conditions and timeout actions of depends_on.
const (
	DepOnline  = "online"
	DepHealthy = "healthy"
	DepReady   = "ready"

	OnTimeoutFail        = "fail"
	OnTimeoutStartAnyway = "start_anyway"
)

// HealthCheck is the health_check block of an app. All durations are
// milliseconds, like the other timeouts of AppConfig.
type HealthCheck struct {
	Type          string   `json:"type"`                     // http, tcp or command
	URL           string   `json:"url,omitempty"`            // http: http:// or https:// URL
	Host          string   `json:"host,omitempty"`           // http: Host header override (virtual hosts)
	ExpectStatus  string   `json:"expect_status,omitempty"`  // http: "200-399" (default), "204", "200-299,404"
	Address       string   `json:"address,omitempty"`        // tcp: host:port
	Command       string   `json:"command,omitempty"`        // command: program (split on spaces) or, with shell, a shell line
	Args          []string `json:"args,omitempty"`           // command: arguments; with them Command is the program name only
	Shell         bool     `json:"shell,omitempty"`          // command: run through sh -c (cmd.exe on Windows)
	IntervalMs    int      `json:"interval,omitempty"`       // default 10000
	TimeoutMs     int      `json:"timeout,omitempty"`        // default 5000
	Retries       int      `json:"retries,omitempty"`        // consecutive failures before action, default 3
	StartPeriodMs int      `json:"start_period,omitempty"`   // grace after start, failures do not count
	Action        string   `json:"action,omitempty"`         // restart, alert (default) or none
	AllowRemote   bool     `json:"allow_remote,omitempty"`   // http and tcp: allow hosts other than loopback
	RestartCap    int      `json:"restart_cap,omitempty"`    // restarts by the check per window, default 5
	RestartWinMs  int      `json:"restart_window,omitempty"` // default 600000
}

func (h HealthCheck) Interval() int {
	if h.IntervalMs <= 0 {
		return DefaultHealthIntervalMs
	}
	return h.IntervalMs
}

func (h HealthCheck) Timeout() int {
	if h.TimeoutMs <= 0 {
		return DefaultHealthTimeoutMs
	}
	return h.TimeoutMs
}

func (h HealthCheck) RetriesOrDefault() int {
	if h.Retries <= 0 {
		return DefaultHealthRetries
	}
	return h.Retries
}

func (h HealthCheck) ActionOrDefault() string {
	if h.Action == "" {
		return ActionAlert
	}
	return h.Action
}

func (h HealthCheck) RestartCapOrDefault() int {
	if h.RestartCap <= 0 {
		return DefaultHealthRestartCap
	}
	return h.RestartCap
}

func (h HealthCheck) RestartWindowMs() int {
	if h.RestartWinMs <= 0 {
		return DefaultHealthRestartWinMs
	}
	return h.RestartWinMs
}

// StatusRanges parses expect_status into inclusive ranges.
func (h HealthCheck) StatusRanges() ([][2]int, error) {
	spec := strings.TrimSpace(h.ExpectStatus)
	if spec == "" {
		return [][2]int{{200, 399}}, nil
	}
	var out [][2]int
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil {
			return nil, fmt.Errorf("expect_status %q: not a status code or range", part)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil {
				return nil, fmt.Errorf("expect_status %q: not a status code or range", part)
			}
		}
		if a < 100 || b > 599 || a > b {
			return nil, fmt.Errorf("expect_status %q: codes are 100 to 599 and a range goes up", part)
		}
		out = append(out, [2]int{a, b})
	}
	return out, nil
}

// StatusOK reports whether code is inside expect_status.
func (h HealthCheck) StatusOK(code int) bool {
	rs, err := h.StatusRanges()
	if err != nil {
		return false
	}
	for _, r := range rs {
		if code >= r[0] && code <= r[1] {
			return true
		}
	}
	return false
}

// IsLoopbackHost reports whether host names this machine: localhost or a loopback IP.
func IsLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Validate checks the block. It runs when an app is started and when an
// ecosystem file is loaded.
func (h HealthCheck) Validate() error {
	switch h.ActionOrDefault() {
	case ActionRestart, ActionAlert, ActionNone:
	default:
		return fmt.Errorf("health_check action %q is not supported (restart, alert, none)", h.Action)
	}
	if h.IntervalMs < 0 || h.TimeoutMs < 0 || h.Retries < 0 || h.StartPeriodMs < 0 || h.RestartCap < 0 || h.RestartWinMs < 0 {
		return errors.New("health_check: interval, timeout, retries, start_period, restart_cap and restart_window must not be negative")
	}
	switch h.Type {
	case HealthHTTP:
		u, err := url.Parse(h.URL)
		if err != nil || h.URL == "" {
			return errors.New("health_check: http needs a valid url")
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("health_check: url scheme %q is not allowed (http, https)", u.Scheme)
		}
		if u.Hostname() == "" {
			return errors.New("health_check: url has no host")
		}
		if !h.AllowRemote && !IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("health_check: host %q is not loopback; set allow_remote: true to check other hosts", u.Hostname())
		}
		if _, err := h.StatusRanges(); err != nil {
			return fmt.Errorf("health_check: %w", err)
		}
	case HealthTCP:
		host, port, err := net.SplitHostPort(h.Address)
		if err != nil || host == "" || port == "" {
			return errors.New("health_check: tcp needs address as host:port")
		}
		if !h.AllowRemote && !IsLoopbackHost(host) {
			return fmt.Errorf("health_check: host %q is not loopback; set allow_remote: true to check other hosts", host)
		}
	case HealthCommand:
		if strings.TrimSpace(h.Command) == "" {
			return errors.New("health_check: command needs a command")
		}
	case "":
		return errors.New("health_check: type is required (http, tcp, command)")
	default:
		return fmt.Errorf("health_check: type %q is not supported (http, tcp, command)", h.Type)
	}
	return nil
}

// Dependency is one depends_on entry. In JSON and YAML it is either the app
// name or an object {name, condition, timeout, on_timeout}.
type Dependency struct {
	Name      string `json:"name"`
	Condition string `json:"condition,omitempty"`  // online (default), healthy, ready
	TimeoutMs int    `json:"timeout,omitempty"`    // default 60000
	OnTimeout string `json:"on_timeout,omitempty"` // fail (default) or start_anyway
}

func (d *Dependency) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*d = Dependency{Name: strings.TrimSpace(s)}
		return nil
	}
	type plain Dependency
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return errors.New("depends_on entries must be an app name or an object with name, condition, timeout and on_timeout")
	}
	p.Name = strings.TrimSpace(p.Name)
	*d = Dependency(p)
	return nil
}

func (d Dependency) ConditionOrDefault() string {
	if d.Condition == "" {
		return DepOnline
	}
	return d.Condition
}

func (d Dependency) Timeout() int {
	if d.TimeoutMs <= 0 {
		return DefaultDependTimeoutMs
	}
	return d.TimeoutMs
}

func (d Dependency) OnTimeoutOrDefault() string {
	if d.OnTimeout == "" {
		return OnTimeoutFail
	}
	return d.OnTimeout
}

// ValidateDependencies checks the depends_on list of the app called self.
func ValidateDependencies(self string, deps []Dependency) error {
	seen := map[string]bool{}
	for _, d := range deps {
		if d.Name == "" {
			return errors.New("depends_on: entry without a name")
		}
		if d.Name == self {
			return fmt.Errorf("depends_on: %q cannot depend on itself", self)
		}
		if seen[d.Name] {
			return fmt.Errorf("depends_on: %q listed twice", d.Name)
		}
		seen[d.Name] = true
		switch d.ConditionOrDefault() {
		case DepOnline, DepHealthy, DepReady:
		default:
			return fmt.Errorf("depends_on %q: condition %q is not supported (online, healthy, ready)", d.Name, d.Condition)
		}
		switch d.OnTimeoutOrDefault() {
		case OnTimeoutFail, OnTimeoutStartAnyway:
		default:
			return fmt.Errorf("depends_on %q: on_timeout %q is not supported (fail, start_anyway)", d.Name, d.OnTimeout)
		}
		if d.TimeoutMs < 0 {
			return fmt.Errorf("depends_on %q: timeout must not be negative", d.Name)
		}
	}
	return nil
}

// StartOrder returns the apps sorted so every app comes after the apps it
// depends on (only dependencies inside the list count; names outside it are
// running already or reported elsewhere). Apps without ordering keep their
// relative position. A cycle is an error naming the apps on it:
// "dependency cycle: a -> b -> a".
func StartOrder(apps []AppConfig) ([]AppConfig, error) {
	idx := map[string]int{}
	for i, a := range apps {
		if _, dup := idx[a.Name]; !dup {
			idx[a.Name] = i
		}
	}
	const (
		white = iota
		grey
		black
	)
	color := make([]int, len(apps))
	var out []AppConfig
	var stack []string
	var visit func(i int) error
	visit = func(i int) error {
		switch color[i] {
		case black:
			return nil
		case grey:
			path := append(stack, apps[i].Name)
			from := 0
			for k, n := range path {
				if n == apps[i].Name {
					from = k
					break
				}
			}
			return fmt.Errorf("dependency cycle: %s", strings.Join(path[from:], " -> "))
		}
		color[i] = grey
		stack = append(stack, apps[i].Name)
		for _, d := range apps[i].DependsOn {
			if j, ok := idx[d.Name]; ok {
				if err := visit(j); err != nil {
					return err
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[i] = black
		out = append(out, apps[i])
		return nil
	}
	for i := range apps {
		if err := visit(i); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// UnknownDependencies lists "app X depends on unknown app Y" for names that
// are not in apps, as warnings (they may run already).
func UnknownDependencies(apps []AppConfig) []string {
	have := map[string]bool{}
	for _, a := range apps {
		have[a.Name] = true
	}
	var out []string
	for _, a := range apps {
		for _, d := range a.DependsOn {
			if !have[d.Name] {
				out = append(out, fmt.Sprintf("app %q: depends_on %q is not in this file (it must be running already)", a.Name, d.Name))
			}
		}
	}
	sort.Strings(out)
	return out
}
