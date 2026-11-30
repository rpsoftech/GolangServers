package hub

import (
	"fmt"
	"net/http"
)

// ackRoutes registers acknowledge, flapping and workflow settings routes.
// Roles: acknowledging needs operator (it changes who is notified of what, but
// not any rule), the setting needs admin, reads are for every signed-in user.
func (a *API) ackRoutes(mux *http.ServeMux, viewer, operator, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /api/alerts/{key}/ack", operator(a.ackAlert))
	mux.HandleFunc("POST /api/alerts/{key}/unack", operator(a.unackAlert))
	mux.HandleFunc("GET /api/alerts/flapping", viewer(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.engine.Flapping()) }))
	mux.HandleFunc("GET /api/alerts/workflow", viewer(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ack_notify": a.engine.AckNotifyEnabled()})
	}))
	mux.HandleFunc("PUT /api/alerts/workflow", admin(a.putWorkflow))
}

func ackStatus(err error) int {
	switch err {
	case errAlertNotFound:
		return 404
	case errNotFiring, errNotAcked:
		return 409
	}
	return 400
}

func (a *API) ackAlert(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Note    string `json:"note"`
		AckForS int    `json:"ack_for_s"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &b) {
		return
	}
	key := r.PathValue("key")
	by := "unknown"
	if p := principalOf(r); p != nil {
		by = p.User.Username
	}
	st, err := a.engine.Ack(key, by, b.Note, b.AckForS)
	if err != nil {
		a.audit(r, "alert.ack", key, "rejected: "+err.Error(), false)
		httpErr(w, ackStatus(err), err.Error())
		return
	}
	a.audit(r, "alert.ack", key, fmt.Sprintf("%s on %s%s for_s=%d note=%q", st.RuleName, st.Server, procSuffix(st.Process), b.AckForS, st.AckNote), true)
	writeJSON(w, st)
}

func (a *API) unackAlert(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	by := "unknown"
	if p := principalOf(r); p != nil {
		by = p.User.Username
	}
	st, err := a.engine.Unack(key, by)
	if err != nil {
		a.audit(r, "alert.unack", key, "rejected: "+err.Error(), false)
		httpErr(w, ackStatus(err), err.Error())
		return
	}
	a.audit(r, "alert.unack", key, fmt.Sprintf("%s on %s%s", st.RuleName, st.Server, procSuffix(st.Process)), true)
	writeJSON(w, st)
}

func procSuffix(p string) string {
	if p == "" {
		return ""
	}
	return " / " + p
}

func (a *API) putWorkflow(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AckNotify bool `json:"ack_notify"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	if err := a.engine.SetAckNotify(b.AckNotify); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "alert.workflow.update", "", fmt.Sprintf("ack_notify=%v", b.AckNotify), true)
	writeJSON(w, map[string]any{"ack_notify": b.AckNotify})
}
