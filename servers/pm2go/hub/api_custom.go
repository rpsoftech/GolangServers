package hub

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// customRoutes registers the SDK routes (called from API.Handler).
func (a *API) customRoutes(mux *http.ServeMux, viewer, operator func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/servers/{name}/custom", viewer(a.customMetrics))
	mux.HandleFunc("POST /api/servers/{name}/action", operator(a.callAction))
}

// customMetrics returns the history of the custom metrics of one process
// plus the latest values: GET /api/servers/{name}/custom?proc=&range=.
func (a *API) customMetrics(w http.ResponseWriter, r *http.Request) {
	server, proc := r.PathValue("name"), r.URL.Query().Get("proc")
	if proc == "" {
		httpErr(w, 400, "proc is required")
		return
	}
	d, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		d = time.Hour
	}
	from := time.Now().Add(-d).UnixMilli()
	step := max(d.Milliseconds()/240, 10_000)
	series, err := a.store.CustomHistory(server, proc, from, step)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	resp := struct {
		Metrics map[string]*CustomSeries `json:"metrics"`
		Latest  map[string]float64       `json:"latest"`
	}{Metrics: series, Latest: map[string]float64{}}
	if st, ok := a.reg.State(server); ok && st.Snapshot != nil {
		seen := map[string]bool{}
		for _, p := range st.Snapshot.Processes {
			if p.Name != proc {
				continue
			}
			for m := range p.Custom {
				if !seen[m] {
					seen[m] = true
					v, _, _ := customOf(st.Snapshot.Processes, proc, m)
					resp.Latest[m] = v
				}
			}
		}
	}
	writeJSON(w, resp)
}

// callAction runs an action of an app: POST /api/servers/{name}/action with
// {target, name, args, instance}. It needs operator and is audited with the
// action name and the argument names, never the argument values.
func (a *API) callAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target   string          `json:"target"`
		Name     string          `json:"name"`
		Args     json.RawMessage `json:"args"`
		Instance *int            `json:"instance"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Target == "" || req.Name == "" {
		httpErr(w, 400, "target and name are required")
		return
	}
	var obj map[string]json.RawMessage
	if len(req.Args) > 0 && string(req.Args) != "null" {
		if json.Unmarshal(req.Args, &obj) != nil {
			httpErr(w, 400, "args must be a JSON object")
			return
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	detail := req.Name
	if len(keys) > 0 {
		b, _ := json.Marshal(keys)
		detail += " args=" + string(b)
	}
	server := r.PathValue("name")
	target := server + "/" + req.Target
	res, err := a.reg.Call(server, common.Command{Action: "call_action", Target: req.Target, Name: req.Name,
		Args: req.Args, Instance: req.Instance}, actionWait)
	if err == nil && !res.OK {
		err = errString(res.Error)
	}
	if err != nil {
		a.audit(r, "action.call", target, detail+": "+err.Error(), false)
		httpErr(w, 502, err.Error())
		return
	}
	a.audit(r, "action.call", target, detail, true)
	writeJSON(w, map[string]any{"ok": true, "result": res.Result})
}

type errString string

func (e errString) Error() string { return string(e) }
