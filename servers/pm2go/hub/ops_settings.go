package hub

import (
	"os"
	"strings"
)

// settingOps is the settings-table key of the operations settings.
const settingOps = "ops"

// Heartbeat conditions (heartbeat_when).
const (
	HeartbeatWhenHealthy = "healthy" // ping only while the hub is healthy (default)
	HeartbeatWhenAlways  = "always"  // ping whenever the process runs
)

// OpsSettings are the hub-wide operations settings edited in the dashboard.
// The two heartbeat URLs are write-only secrets: they carry a monitor token and
// are never returned by the API, only whether they are set.
type OpsSettings struct {
	HubName            string `json:"hub_name,omitempty"`
	HeartbeatURL       string `json:"heartbeat_url,omitempty"`
	HeartbeatBackupURL string `json:"heartbeat_backup_url,omitempty"`
	HeartbeatInterval  int    `json:"heartbeat_interval,omitempty"` // seconds, 0 = 60
	HeartbeatWhen      string `json:"heartbeat_when,omitempty"`
}

// Limits of heartbeat_interval in seconds.
const (
	minHeartbeatInterval = 5
	maxHeartbeatInterval = 3600
)

// LoadOpsSettings reads the settings. PMGO_HUB_NAME, PMGO_HEARTBEAT_URL and
// PMGO_HEARTBEAT_BACKUP_URL fill values that are not set in the dashboard, so a
// container deployment can start with a heartbeat from its .env file.
func LoadOpsSettings(s *Store) OpsSettings {
	var o OpsSettings
	_, _ = s.GetSetting(settingOps, &o)
	if o.HubName == "" {
		o.HubName = strings.TrimSpace(os.Getenv("PMGO_HUB_NAME"))
	}
	if o.HeartbeatURL == "" {
		o.HeartbeatURL = strings.TrimSpace(os.Getenv("PMGO_HEARTBEAT_URL"))
	}
	if o.HeartbeatBackupURL == "" {
		o.HeartbeatBackupURL = strings.TrimSpace(os.Getenv("PMGO_HEARTBEAT_BACKUP_URL"))
	}
	return o
}

// EffectiveHubName is hub_name, or the host name when it is not set.
func (o OpsSettings) EffectiveHubName() string {
	if o.HubName != "" {
		return o.HubName
	}
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// EffectiveInterval is heartbeat_interval in seconds, defaulting to 60.
func (o OpsSettings) EffectiveInterval() int {
	if o.HeartbeatInterval <= 0 {
		return 60
	}
	return o.HeartbeatInterval
}

// EffectiveWhen is heartbeat_when, defaulting to "healthy".
func (o OpsSettings) EffectiveWhen() string {
	if o.HeartbeatWhen == "" {
		return HeartbeatWhenHealthy
	}
	return o.HeartbeatWhen
}

func saveOpsSettings(s *Store, o OpsSettings) error { return s.PutSetting(settingOps, o) }
