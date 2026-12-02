package hub

import (
	"net/http"
	"strconv"
	"time"
)

// tracingRoutes registers the routes of transaction tracing (called from
// API.Handler). Reading statistics and traces needs the viewer role.
//
//	GET /api/servers/{name}/routes?proc=&range=|from=&to=&route=&method=   route table and series
//	GET /api/traces?server=&proc=&route=&method=&min_ms=&status=&limit=&before=   request list
//	GET /api/traces/{id}                                                    one trace with its spans
func (a *API) tracingRoutes(mux *http.ServeMux, viewer func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/servers/{name}/routes", viewer(a.routeStats))
	mux.HandleFunc("GET /api/traces", viewer(a.traceList))
	mux.HandleFunc("GET /api/traces/{id}", viewer(a.traceGet))
}

func qInt(r *http.Request, key string) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	return n
}

func (a *API) routeStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	server, proc := r.PathValue("name"), q.Get("proc")
	if proc == "" {
		httpErr(w, 400, "proc is required")
		return
	}
	now := time.Now().UnixMilli()
	from, to := qInt(r, "from"), qInt(r, "to")
	if from <= 0 {
		d, ok := ranges[q.Get("range")]
		if !ok {
			d = time.Hour
		}
		from = now - d.Milliseconds()
	}
	if to <= 0 {
		to = now
	}
	if to <= from {
		httpErr(w, 400, "to must be after from")
		return
	}
	step := max((to-from)/120/statMinute*statMinute, statMinute)
	rep, err := a.reg.Trace.Routes(server, proc, from, to, q.Get("route"), q.Get("method"), step)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, rep)
}

func (a *API) traceList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := TraceFilter{Server: q.Get("server"), Proc: q.Get("proc"), Route: q.Get("route"), Method: q.Get("method"),
		Status: q.Get("status"), MinUs: qInt(r, "min_ms") * 1000, Before: qInt(r, "before"), Limit: int(qInt(r, "limit"))}
	if d, ok := ranges[q.Get("range")]; ok {
		f.From = time.Now().Add(-d).UnixMilli()
	}
	list, err := a.reg.Trace.ListTraces(f)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, list)
}

func (a *API) traceGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpErr(w, 400, "bad id")
		return
	}
	d, ok, err := a.reg.Trace.GetTrace(id)
	switch {
	case err != nil:
		httpErr(w, 500, err.Error())
	case !ok:
		httpErr(w, 404, "trace not found")
	default:
		writeJSON(w, d)
	}
}
