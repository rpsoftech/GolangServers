package hub

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/rpsoftech/golang-servers/utility/ops/heartbeat"
)

// opsRoutes registers the operations settings (hub name, heartbeat).
func (a *API) opsRoutes(mux *http.ServeMux, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/settings/ops", admin(a.getOps))
	mux.HandleFunc("PUT /api/settings/ops", admin(a.putOps))
}

type opsView struct {
	HubName               string          `json:"hub_name"`
	HubNameEffective      string          `json:"hub_name_effective"`
	HeartbeatURLSet       bool            `json:"heartbeat_url_set"`
	HeartbeatURLHost      string          `json:"heartbeat_url_host,omitempty"`
	HeartbeatBackupURLSet bool            `json:"heartbeat_backup_url_set"`
	HeartbeatInterval     int             `json:"heartbeat_interval"`
	HeartbeatWhen         string          `json:"heartbeat_when"`
	Status                HeartbeatStatus `json:"status"`
}

func (a *API) opsView() opsView {
	o := LoadOpsSettings(a.store)
	v := opsView{HubName: o.HubName, HubNameEffective: o.EffectiveHubName(),
		HeartbeatURLSet: o.HeartbeatURL != "", HeartbeatBackupURLSet: o.HeartbeatBackupURL != "",
		HeartbeatInterval: o.EffectiveInterval(), HeartbeatWhen: o.EffectiveWhen()}
	if o.HeartbeatURL != "" {
		v.HeartbeatURLHost = heartbeat.Host(o.HeartbeatURL)
	}
	if a.ops != nil {
		v.Status = a.ops.Status()
	}
	return v
}

func (a *API) getOps(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.opsView()) }

// putOps changes the operations settings. Absent fields stay as they are; the
// URLs are write-only: send a value to set one, clear_* to remove one.
func (a *API) putOps(w http.ResponseWriter, r *http.Request) {
	var in struct {
		HubName              *string `json:"hub_name"`
		HeartbeatURL         *string `json:"heartbeat_url"`
		ClearHeartbeatURL    bool    `json:"clear_heartbeat_url"`
		HeartbeatBackupURL   *string `json:"heartbeat_backup_url"`
		ClearHeartbeatBackup bool    `json:"clear_heartbeat_backup_url"`
		HeartbeatInterval    *int    `json:"heartbeat_interval"`
		HeartbeatWhen        *string `json:"heartbeat_when"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	var o OpsSettings
	_, _ = a.store.GetSetting(settingOps, &o) // stored values only: environment fallbacks are not written back
	var changed []string
	if in.HubName != nil {
		n := strings.TrimSpace(*in.HubName)
		if utf8.RuneCountInString(n) > 60 || strings.ContainsAny(n, "\r\n") {
			httpErr(w, 400, "hub_name must be one line of at most 60 characters")
			return
		}
		o.HubName = n
		changed = append(changed, "hub_name")
	}
	setURL := func(dst *string, v *string, clear bool, name string) bool {
		if clear {
			*dst = ""
			changed = append(changed, name+" cleared")
			return true
		}
		if v == nil || *v == "" {
			return true
		}
		if err := heartbeat.Validate(*v); err != nil {
			httpErr(w, 400, name+": "+err.Error())
			return false
		}
		*dst = *v
		changed = append(changed, name)
		return true
	}
	if !setURL(&o.HeartbeatURL, in.HeartbeatURL, in.ClearHeartbeatURL, "heartbeat_url") ||
		!setURL(&o.HeartbeatBackupURL, in.HeartbeatBackupURL, in.ClearHeartbeatBackup, "heartbeat_backup_url") {
		return
	}
	if in.HeartbeatInterval != nil {
		if v := *in.HeartbeatInterval; v != 0 && (v < minHeartbeatInterval || v > maxHeartbeatInterval) {
			httpErr(w, 400, "heartbeat_interval must be 0 (default 60) or between 5 and 3600 seconds")
			return
		}
		o.HeartbeatInterval = *in.HeartbeatInterval
		changed = append(changed, "heartbeat_interval")
	}
	if in.HeartbeatWhen != nil {
		switch *in.HeartbeatWhen {
		case "", HeartbeatWhenHealthy, HeartbeatWhenAlways:
			o.HeartbeatWhen = *in.HeartbeatWhen
		default:
			httpErr(w, 400, "heartbeat_when must be healthy or always")
			return
		}
		changed = append(changed, "heartbeat_when")
	}
	if err := saveOpsSettings(a.store, o); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "settings.ops", "ops", strings.Join(changed, ", "), true) // names only, never values
	if a.ops != nil {
		a.ops.Apply()
	}
	writeJSON(w, a.opsView())
}
