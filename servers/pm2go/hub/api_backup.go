package hub

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Admin API for backups (docs/knowledge-base/pm2go-backup.md). Archives hold
// secrets (session secret, password hashes, channel and agent keys), so every
// route needs the admin role, creating and changing need a browser session,
// and archives only ever live in <home>/backups, never in the web root.

func (a *API) backupRoutes(mux *http.ServeMux, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/backups", admin(a.listBackups))
	mux.HandleFunc("POST /api/backups", a.auth.requireSession(roleAdmin, a.createBackup))
	mux.HandleFunc("PUT /api/backups/settings", a.auth.requireSession(roleAdmin, a.putBackupSettings))
	mux.HandleFunc("GET /api/backups/{id}/download", admin(a.downloadBackup))
}

func (a *API) listBackups(w http.ResponseWriter, r *http.Request) {
	runs, err := a.store.BackupRuns(100)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	if runs == nil {
		runs = []BackupRun{}
	}
	st := a.store.backupSettings()
	out := map[string]any{"runs": runs, "settings": st, "now": time.Now().UnixMilli()}
	if g, ok := a.store.LastGoodBackup(); ok {
		out["last_good"] = g
	}
	if st.Schedule != "" {
		_, stale := a.store.backupAge(time.Now(), st.maxAge, time.Now())
		out["stale"] = stale
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
}

func (a *API) createBackup(w http.ResponseWriter, r *http.Request) {
	if a.backup == nil {
		httpErr(w, 503, "backups are not available")
		return
	}
	run, err := a.backup.RunNow("manual")
	if err != nil {
		a.audit(r, "backup.create", "", err.Error(), false)
		httpErr(w, 500, "backup failed: "+err.Error())
		return
	}
	a.audit(r, "backup.create", strconv.FormatInt(run.ID, 10), fmt.Sprintf("%d bytes", run.Bytes), true)
	writeJSON(w, run)
}

func (a *API) putBackupSettings(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Schedule     *string `json:"schedule"`
		KeepHours    *int    `json:"keep_hours"`
		MaxAge       *string `json:"max_age"`
		HeartbeatURL *string `json:"heartbeat_url"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if b.Schedule != nil && *b.Schedule != "" {
		if _, err := parseSchedule(*b.Schedule); err != nil {
			httpErr(w, 400, err.Error())
			return
		}
	}
	if b.KeepHours != nil && (*b.KeepHours < 1 || *b.KeepHours > 24*365) {
		httpErr(w, 400, "keep_hours must be between 1 and 8760")
		return
	}
	if b.MaxAge != nil {
		if d, err := time.ParseDuration(*b.MaxAge); err != nil || d < time.Hour {
			httpErr(w, 400, "max_age must be a duration of at least 1h, for example 36h")
			return
		}
	}
	if b.HeartbeatURL != nil && *b.HeartbeatURL != "" && !strings.HasPrefix(*b.HeartbeatURL, "https://") && !strings.HasPrefix(*b.HeartbeatURL, "http://") {
		httpErr(w, 400, "heartbeat_url must start with http:// or https://")
		return
	}
	for key, v := range map[string]any{setBackupSchedule: b.Schedule, setBackupKeepHours: b.KeepHours, setBackupMaxAge: b.MaxAge, setBackupHeartbeat: b.HeartbeatURL} {
		var err error
		switch x := v.(type) {
		case *string:
			if x != nil {
				err = a.store.PutSetting(key, *x)
			}
		case *int:
			if x != nil {
				err = a.store.PutSetting(key, *x)
			}
		}
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
	}
	a.audit(r, "backup.settings", "", "schedule, retention or heartbeat changed", true) // the URL may hold a token: never logged
	writeJSON(w, a.store.backupSettings())
}

func (a *API) downloadBackup(w http.ResponseWriter, r *http.Request) {
	id, ok := userID(w, r)
	if !ok {
		return
	}
	run, err := a.store.BackupRun(id)
	if err != nil || run.Status != "ok" || run.Path == "" {
		httpErr(w, 404, "backup not found")
		return
	}
	// Only files directly inside <home>/backups are served.
	if a.backup == nil {
		httpErr(w, 404, "backup not found")
		return
	}
	dir, _ := filepath.Abs(a.backup.Dir())
	p, _ := filepath.Abs(run.Path)
	if filepath.Dir(p) != dir {
		httpErr(w, 404, "backup not found")
		return
	}
	f, err := os.Open(p)
	if err != nil {
		httpErr(w, 404, "the backup file is gone")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "backup.download", strconv.FormatInt(run.ID, 10), filepath.Base(p), true)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(p)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", st.ModTime(), f)
}
