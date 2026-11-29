package common

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Over-the-air update types shared by the CLI, the daemon, the agent and the
// hub. Behaviour is described in docs/knowledge-base/pm2go-ota.md.

// Update modes (UpdatePolicy.Mode).
const (
	UpdateModeOff    = "off"    // never check, never apply remotely or automatically
	UpdateModeNotify = "notify" // default: check and report only
	UpdateModeAuto   = "auto"   // apply a newer release inside the window
)

// Update states (UpdateStatus.State).
const (
	UpdateIdle        = "idle"
	UpdateDownloading = "downloading"
	UpdateInstalling  = "installing"
	UpdateRestarting  = "restarting"
	UpdateFailed      = "failed"
	UpdateRolledBack  = "rolled_back"
)

// UpdateChannels is the fixed list of release channels a host or the hub may
// name. Anything else is rejected before it reaches the updater.
var UpdateChannels = []string{"PRODUCTION", "STAGING", "DEVELOP"}

func ValidChannel(c string) bool {
	for _, v := range UpdateChannels {
		if c == v {
			return true
		}
	}
	return false
}

// UpdatePolicy is the part of update.json that the hub may change.
type UpdatePolicy struct {
	Mode        string `json:"mode"`
	Channel     string `json:"channel"`      // "" = the channel this binary was built for
	Window      string `json:"window"`       // "HH:MM-HH:MM" local time, only for auto; "" = always
	MinInterval string `json:"min_interval"` // Go duration, at least 5m; "" = 1h
}

// UpdateConfig is ~/.pm2go/update.json. KVBaseURL and CAFile can only be set
// on the host itself (private mirror), never by the hub.
type UpdateConfig struct {
	UpdatePolicy
	KVBaseURL string `json:"kv_base_url,omitempty"`
	CAFile    string `json:"ca_file,omitempty"`
}

const (
	MinUpdateInterval     = 5 * time.Minute
	DefaultUpdateInterval = time.Hour
)

var windowRE = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$`)

// ParseWindow returns the start and end as minutes since midnight. An empty
// window means "always" and returns ok=false with no error.
func ParseWindow(w string) (start, end int, ok bool, err error) {
	if w == "" {
		return 0, 0, false, nil
	}
	m := windowRE.FindStringSubmatch(w)
	if m == nil {
		return 0, 0, false, fmt.Errorf("window %q must look like 02:00-05:00", w)
	}
	atoi := func(s string) int { n := 0; fmt.Sscanf(s, "%d", &n); return n }
	start, end = atoi(m[1])*60+atoi(m[2]), atoi(m[3])*60+atoi(m[4])
	if start == end {
		return 0, 0, false, errors.New("window start and end must differ")
	}
	return start, end, true, nil
}

// InWindow reports whether t falls inside the window in t's own time zone. The
// window may wrap midnight (22:00-02:00). An empty window is always open.
func InWindow(t time.Time, w string) (bool, error) {
	start, end, ok, err := ParseWindow(w)
	if err != nil || !ok {
		return err == nil, err
	}
	m := t.Hour()*60 + t.Minute()
	if start < end {
		return m >= start && m < end, nil
	}
	return m >= start || m < end, nil
}

// Validate checks a policy and returns it with defaults filled in.
func (p UpdatePolicy) Validate() (UpdatePolicy, error) {
	if p.Mode == "" {
		p.Mode = UpdateModeNotify
	}
	switch p.Mode {
	case UpdateModeOff, UpdateModeNotify, UpdateModeAuto:
	default:
		return p, fmt.Errorf("mode must be off, notify or auto")
	}
	if p.Channel != "" && !ValidChannel(p.Channel) {
		return p, fmt.Errorf("channel must be one of %s", strings.Join(UpdateChannels, ", "))
	}
	if _, _, _, err := ParseWindow(p.Window); err != nil {
		return p, err
	}
	if p.MinInterval != "" {
		d, err := time.ParseDuration(p.MinInterval)
		if err != nil {
			return p, fmt.Errorf("min_interval: %v", err)
		}
		if d < MinUpdateInterval {
			return p, fmt.Errorf("min_interval must be at least %s", MinUpdateInterval)
		}
	}
	return p, nil
}

// Interval is the minimum time between two checks.
func (p UpdatePolicy) Interval() time.Duration {
	if d, err := time.ParseDuration(p.MinInterval); err == nil && d >= MinUpdateInterval {
		return d
	}
	return DefaultUpdateInterval
}

// UpdateHistory is one entry of the host's update log.
type UpdateHistory struct {
	TS     int64  `json:"ts"`     // unix ms
	Action string `json:"action"` // apply, rollback, auto_rollback
	From   string `json:"from"`
	To     string `json:"to"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

// UpdateStatus is what a host knows about its own updates. It contains no
// secrets: errors are scrubbed before they are stored.
type UpdateStatus struct {
	Version     string          `json:"version"`
	VersionNum  int             `json:"version_num"`
	Channel     string          `json:"channel"`   // channel this host follows
	Published   bool            `json:"published"` // false for dev builds: they never update
	OS          string          `json:"os"`
	Arch        string          `json:"arch"`
	Commit      string          `json:"commit,omitempty"`
	Mode        string          `json:"mode"`
	Window      string          `json:"window"`
	MinInterval string          `json:"min_interval"`
	State       string          `json:"state"`
	Error       string          `json:"error,omitempty"`
	CheckError  string          `json:"check_error,omitempty"` // last failed check (release source unreachable); not an update failure
	Latest      int             `json:"latest"`                // newest version seen on the channel, 0 = unknown
	Available   bool            `json:"available"`
	CheckedAt   int64           `json:"checked_at,omitempty"`
	Pending     bool            `json:"pending"` // an update was installed and is not committed yet
	From        string          `json:"from,omitempty"`
	FinishedAt  int64           `json:"finished_at,omitempty"` // when State became failed, rolled_back or the last apply ended
	CanRollback bool            `json:"can_rollback"`
	Writable    bool            `json:"writable"`
	Blocked     int             `json:"blocked_version,omitempty"`
	History     []UpdateHistory `json:"history,omitempty"`
}

// UpdateParams is the payload of the update RPC methods. Only a channel from
// the fixed list, an integer version and the policy fields travel; there is
// no URL, path or command anywhere.
type UpdateParams struct {
	Channel string        `json:"channel,omitempty"`
	Version int           `json:"version,omitempty"`
	Force   bool          `json:"force,omitempty"`
	Policy  *UpdatePolicy `json:"policy,omitempty"`
	// Remote marks a call that came from the hub through the agent.
	Remote bool `json:"remote,omitempty"`
}

func UpdateConfigFile() string  { return filepath.Join(Home(), "update.json") }
func UpdatePendingFile() string { return filepath.Join(Home(), "update-pending.json") }
func UpdateStateFile() string   { return filepath.Join(Home(), "update-state.json") }

// RPC methods of the update commands (CLI to daemon).
const (
	MethodUpdateStatus   = "update_status"
	MethodUpdateCheck    = "update_check"
	MethodUpdateApply    = "update_apply"
	MethodUpdateRollback = "update_rollback"
	MethodUpdatePolicy   = "update_policy"
)

// Agent to hub message and hub to agent actions.
const (
	MsgUpdateStatus = "update_status" // agent -> hub

	ActionUpdateCheck    = "update_check"    // hub -> agent
	ActionUpdateApply    = "update_apply"    // version, channel, force
	ActionUpdateRollback = "update_rollback" //
	ActionUpdatePolicy   = "update_policy"   // policy
)
