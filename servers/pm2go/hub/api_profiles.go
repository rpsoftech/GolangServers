package hub

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Remote profiling routes (docs/knowledge-base/pm2go-profiling.md).

// profileCPULimit is the host CPU percent above which a capture needs force.
const profileCPULimit = 85.0

// profileCallSlack is how long past the capture duration the hub waits for the
// agent to finish capturing and uploading (it is a variable so tests can shorten it).
var profileCallSlack = 4 * time.Minute

func (a *API) profileRoutes(mux *http.ServeMux, viewer, operator, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("PUT /agent/profiles", a.uploadProfile) // agent key, not a user role
	mux.HandleFunc("GET /api/profiles", viewer(a.listProfiles))
	mux.HandleFunc("GET /api/profiles/jobs", viewer(a.listProfileJobs))
	mux.HandleFunc("GET /api/profiles/{id}", viewer(a.getProfile))
	mux.HandleFunc("GET /api/profiles/{id}/download", viewer(a.downloadProfile))
	mux.HandleFunc("POST /api/servers/{name}/profile", operator(a.captureProfile))
	mux.HandleFunc("DELETE /api/profiles/{id}", admin(a.deleteProfile))
}

func (a *API) profilesOr503(w http.ResponseWriter) *Profiles {
	if a.profiles == nil {
		httpErr(w, 503, "profile storage is not available")
	}
	return a.profiles
}

func (a *API) listProfiles(w http.ResponseWriter, r *http.Request) {
	p := a.profilesOr503(w)
	if p == nil {
		return
	}
	out, err := p.List(r.URL.Query().Get("server"), r.URL.Query().Get("proc"))
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, out)
}

func (a *API) listProfileJobs(w http.ResponseWriter, r *http.Request) {
	if p := a.profilesOr503(w); p != nil {
		writeJSON(w, p.Jobs(r.URL.Query().Get("server"), r.URL.Query().Get("proc")))
	}
}

var profileIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (a *API) profileOr404(w http.ResponseWriter, r *http.Request) (*Profiles, ProfileMeta, bool) {
	p := a.profilesOr503(w)
	if p == nil {
		return nil, ProfileMeta{}, false
	}
	id := r.PathValue("id")
	if !profileIDRe.MatchString(id) {
		httpErr(w, 404, "profile not found")
		return nil, ProfileMeta{}, false
	}
	m, err := p.Get(id)
	if err == sql.ErrNoRows {
		httpErr(w, 404, "profile not found")
		return nil, ProfileMeta{}, false
	}
	if err != nil {
		httpErr(w, 500, err.Error())
		return nil, ProfileMeta{}, false
	}
	return p, m, true
}

// getProfile returns metadata, the flamegraph tree and the top table:
// GET /api/profiles/{id}?sample=<sample type>.
func (a *API) getProfile(w http.ResponseWriter, r *http.Request) {
	p, m, ok := a.profileOr404(w, r)
	if !ok {
		return
	}
	data, err := p.Read(m.ID)
	if err != nil {
		httpErr(w, 404, "profile file is missing")
		return
	}
	v, err := BuildProfileView(data, m, r.URL.Query().Get("sample"))
	if err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	writeJSON(w, v)
}

func (a *API) downloadProfile(w http.ResponseWriter, r *http.Request) {
	p, m, ok := a.profileOr404(w, r)
	if !ok {
		return
	}
	data, err := p.Read(m.ID)
	if err != nil {
		httpErr(w, 404, "profile file is missing")
		return
	}
	a.audit(r, "profile.download", m.Server+"/"+m.Proc, m.Kind+" "+m.ID, true)
	name := fmt.Sprintf("%s-%s-%s-%s.pprof", m.Server, m.Proc, m.Kind, time.UnixMilli(m.TS).UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+safeFileName(name)+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data) // gzip-compressed pprof, which go tool pprof reads directly
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func safeFileName(s string) string { return unsafeName.ReplaceAllString(s, "_") }

func (a *API) deleteProfile(w http.ResponseWriter, r *http.Request) {
	p, m, ok := a.profileOr404(w, r)
	if !ok {
		return
	}
	if err := p.Delete(m.ID); err != nil {
		a.audit(r, "profile.delete", m.Server+"/"+m.Proc, m.ID+": "+err.Error(), false)
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "profile.delete", m.Server+"/"+m.Proc, m.Kind+" "+m.ID, true)
	w.WriteHeader(204)
}

// captureProfile starts a capture: POST /api/servers/{name}/profile with
// {target, kind, seconds, instance, force}. It answers 202 with the job; the
// dashboard polls /api/profiles/jobs.
func (a *API) captureProfile(w http.ResponseWriter, r *http.Request) {
	p := a.profilesOr503(w)
	if p == nil {
		return
	}
	var req struct {
		Target   string `json:"target"`
		Kind     string `json:"kind"`
		Seconds  int    `json:"seconds"`
		Instance *int   `json:"instance"`
		Force    bool   `json:"force"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	server := r.PathValue("name")
	switch {
	case req.Target == "":
		httpErr(w, 400, "target is required")
		return
	case !profileKinds[req.Kind]:
		httpErr(w, 400, "kind must be cpu, heap, goroutine, mutex or block")
		return
	}
	if req.Kind == "cpu" {
		if req.Seconds == 0 {
			req.Seconds = 30
		}
		if req.Seconds < 1 || req.Seconds > 60 {
			httpErr(w, 400, "seconds must be between 1 and 60")
			return
		}
	} else {
		req.Seconds = 0
	}
	st, ok := a.reg.State(server)
	if !ok || !st.Online || st.Snapshot == nil {
		httpErr(w, 409, "server is offline")
		return
	}
	found := false
	for _, pi := range st.Snapshot.Processes {
		if pi.Name == req.Target && (req.Instance == nil || pi.Instance == *req.Instance) {
			found = true
		}
	}
	if !found {
		httpErr(w, 404, "process not found on this server")
		return
	}
	if cpu := st.Snapshot.System.CPU; cpu > profileCPULimit && !req.Force {
		httpErr(w, 409, fmt.Sprintf("host CPU is already at %.0f%%; profiling adds load. Repeat with force to capture anyway", cpu))
		return
	}
	user := ""
	if pr := principalOf(r); pr != nil {
		user = pr.User.Username
	}
	job, err := p.StartJob(ProfileJob{Server: server, Proc: req.Target, Instance: req.Instance, Kind: req.Kind, Seconds: req.Seconds, CreatedBy: user})
	if err != nil {
		httpErr(w, 409, err.Error())
		return
	}
	detail := req.Kind
	if req.Kind == "cpu" {
		detail += " " + strconv.Itoa(req.Seconds) + "s"
	}
	if req.Instance != nil {
		detail += " instance " + strconv.Itoa(*req.Instance)
	}
	a.audit(r, "profile.capture", server+"/"+req.Target, detail+" "+job.ID, true)
	go a.runProfileJob(*job)
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, job)
}

// runProfileJob asks the agent to capture; the agent uploads the profile with
// PUT /agent/profiles before its command result arrives.
func (a *API) runProfileJob(j ProfileJob) {
	res, err := a.reg.Call(j.Server, common.Command{Action: "profile", Target: j.Proc, Name: j.Kind,
		Count: j.Seconds, Instance: j.Instance, Job: j.ID}, time.Duration(j.Seconds)*time.Second+profileCallSlack)
	if err == nil && !res.OK {
		err = errString(res.Error)
	}
	if _, gerr := a.profiles.Get(j.ID); err != nil && gerr == nil {
		err = nil // the profile arrived; only the final reply was lost
	}
	if err != nil {
		a.profiles.setState(j.ID, "failed", err.Error())
		a.store.Audit(AuditEntry{User: j.CreatedBy, IP: "hub", Action: "profile.failed", Target: j.Server + "/" + j.Proc, Detail: clip(j.Kind+" "+j.ID+": "+err.Error(), 400)})
		return
	}
	a.profiles.setState(j.ID, "done", "")
}

// uploadProfile receives a profile from an agent:
// PUT /agent/profiles?job=&machine=&pid= with the agent key; the body is the pprof file.
func (a *API) uploadProfile(w http.ResponseWriter, r *http.Request) {
	ident, ok := a.auth.agentAuth(w, r)
	if !ok {
		return
	}
	p := a.profilesOr503(w)
	if p == nil {
		return
	}
	q := r.URL.Query()
	job, ok := p.Job(q.Get("job"))
	if !ok || job.Server != q.Get("machine") || job.Proc != q.Get("proc") || job.Kind != q.Get("kind") {
		httpErr(w, 404, "unknown capture")
		return
	}
	if msg, ok := a.auth.agentMachineOK(r, ident, job.Server, false); !ok {
		httpErr(w, 403, msg)
		return
	}
	if job.State != "running" {
		httpErr(w, 409, "capture is not waiting for a profile")
		return
	}
	p.setState(job.ID, "uploading", "")
	pid, _ := strconv.Atoi(q.Get("pid"))
	r.Body = http.MaxBytesReader(w, r.Body, MaxProfileUpload+1)
	m, err := p.Save(job.ID, io.Reader(r.Body), pid)
	if err != nil {
		code := 400
		if err.Error() == "unknown or finished capture" {
			code = 404
		}
		p.setState(job.ID, "failed", err.Error())
		httpErr(w, code, err.Error())
		return
	}
	writeJSON(w, m)
}
