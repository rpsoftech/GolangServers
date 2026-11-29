package hub

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// channelRoutes registers the alert channel, silence and delivery routes.
// Channels hold secrets, so every channel route is admin only; silences are
// an operational tool (operator creates and removes, everyone signed in reads).
func (a *API) channelRoutes(mux *http.ServeMux, viewer, operator, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/channels", admin(a.listChannels))
	mux.HandleFunc("POST /api/channels", admin(a.createChannel))
	mux.HandleFunc("PUT /api/channels/{id}", admin(a.updateChannel))
	mux.HandleFunc("DELETE /api/channels/{id}", admin(a.deleteChannel))
	mux.HandleFunc("POST /api/channels/{id}/test", admin(a.testChannel))
	mux.HandleFunc("GET /api/alerts/deliveries", viewer(a.deliveries))
	mux.HandleFunc("GET /api/silences", viewer(a.listSilences))
	mux.HandleFunc("POST /api/silences", operator(a.createSilence))
	mux.HandleFunc("DELETE /api/silences/{id}", operator(a.deleteSilence))
}

// channelBody is a destination as sent by the client: secrets are accepted
// (write-only), clear_secret removes the webhook signing secret.
type channelBody struct {
	Destination
	ClearSecret bool `json:"clear_secret"`
}

func (a *API) channelViews() []destView {
	last := a.notif.LastDeliveries()
	out := []destView{}
	for _, d := range a.notif.List() {
		v := d.view()
		if l, ok := last[d.ID]; ok {
			v.Last = &l
		}
		out = append(out, v)
	}
	return out
}

func channelDetail(d Destination) string {
	return fmt.Sprintf("%s kind=%s enabled=%v min_level=%s quiet_hours=%v", d.Name, d.Kind, d.Enabled, d.MinLevel, d.QuietHours != nil)
}

func (a *API) listChannels(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.channelViews()) }

func (a *API) createChannel(w http.ResponseWriter, r *http.Request) {
	var b channelBody
	if !readJSON(w, r, &b) {
		return
	}
	d, err := a.notif.Create(b.Destination)
	if err != nil {
		a.audit(r, "channel.create", b.Kind, "rejected: "+err.Error(), false)
		httpErr(w, 400, err.Error())
		return
	}
	a.audit(r, "channel.create", d.ID, channelDetail(d), true)
	writeJSON(w, d.view())
}

func (a *API) updateChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var b channelBody
	if !readJSON(w, r, &b) {
		return
	}
	d, err := a.notif.Update(id, b.Destination, b.ClearSecret)
	if err == errNoDestination {
		httpErr(w, 404, err.Error())
		return
	}
	if err != nil {
		a.audit(r, "channel.update", id, "rejected: "+err.Error(), false)
		httpErr(w, 400, err.Error())
		return
	}
	changed := []string{}
	for name, set := range map[string]bool{"bot_token": b.BotToken != "", "url": b.URL != "", "secret": b.Secret != "" || b.ClearSecret, "smtp_password": b.SMTPPassword != ""} {
		if set {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	detail := channelDetail(d)
	if len(changed) > 0 {
		detail += " secrets_changed=" + strings.Join(changed, ",")
	}
	a.audit(r, "channel.update", id, detail, true)
	writeJSON(w, d.view())
}

func (a *API) deleteChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	old, _ := a.notif.Get(id)
	if err := a.notif.Delete(id); err != nil {
		if err == errNoDestination {
			httpErr(w, 404, err.Error())
			return
		}
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "channel.delete", id, channelDetail(old), true)
	w.WriteHeader(204)
}

func (a *API) testChannel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	err := a.notif.Test(ctx, id)
	if err == errNoDestination {
		httpErr(w, 404, err.Error())
		return
	}
	if err != nil {
		a.audit(r, "channel.test", id, "failed: "+err.Error(), false)
		httpErr(w, 502, err.Error())
		return
	}
	a.audit(r, "channel.test", id, "", true)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a *API) deliveries(w http.ResponseWriter, r *http.Request) {
	hist, _ := strconv.ParseInt(r.URL.Query().Get("history_id"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := a.notif.Deliveries(hist, limit)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, out)
}

func (a *API) listSilences(w http.ResponseWriter, r *http.Request) {
	out, err := a.engine.sil.List(a.engine.now(), r.URL.Query().Get("ended") == "1")
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, out)
}

func silenceDetail(s Silence) string {
	return fmt.Sprintf("server=%q process=%q rule=%q level=%q until=%s %s", s.Server, s.Process, s.Rule, s.Level,
		time.UnixMilli(s.TSEnd).UTC().Format(time.RFC3339), s.Comment)
}

func (a *API) createSilence(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Silence
		DurationS int `json:"duration_s"` // alternative to ts_end: from ts_start (default now)
	}
	if !readJSON(w, r, &b) {
		return
	}
	now := a.engine.now()
	s := b.Silence
	if s.TSStart == 0 {
		s.TSStart = now.UnixMilli()
	}
	if b.DurationS > 0 && s.TSEnd == 0 {
		s.TSEnd = s.TSStart + int64(b.DurationS)*1000
	}
	if p := principalOf(r); p != nil {
		s.CreatedBy = p.User.Username
	}
	out, err := a.engine.sil.Create(s, now)
	if err != nil {
		a.audit(r, "silence.create", "", "rejected: "+err.Error(), false)
		httpErr(w, 400, err.Error())
		return
	}
	a.audit(r, "silence.create", strconv.FormatInt(out.ID, 10), silenceDetail(out), true)
	writeJSON(w, out)
}

func (a *API) deleteSilence(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpErr(w, 400, "bad id")
		return
	}
	old, err := a.engine.sil.Delete(id)
	if err != nil {
		httpErr(w, 404, err.Error())
		return
	}
	a.audit(r, "silence.delete", strconv.FormatInt(id, 10), silenceDetail(old), true)
	w.WriteHeader(204)
}
