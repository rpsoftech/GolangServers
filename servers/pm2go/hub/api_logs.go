package hub

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Routes (registered in api.go; roles in docs/knowledge-base/pm2go-log-search.md):
//   GET    /api/logs/search     viewer   search stored lines
//   GET    /api/logs/context    viewer   lines around one stored line
//   GET    /api/logs/stats      viewer   size, drops, sources, retention
//   PUT    /api/logs/retention  admin    change retention
//   DELETE /api/logs            admin    delete stored lines
// Logs can hold secrets printed by the apps, so none of this is open to anyone without an account.

const logRetentionKey = "log_retention"

type logRetention struct {
	Days  int `json:"days"`
	MaxMB int `json:"max_mb"`
}

// loadLogRetention applies the saved retention, falling back to config.json and then the defaults.
func loadLogRetention(store *Store, cfg Config, ls *LogStore) {
	r := logRetention{Days: cfg.LogRetentionDays, MaxMB: cfg.LogMaxMB}
	var saved logRetention
	if ok, _ := store.GetSetting(logRetentionKey, &saved); ok {
		r = saved
	}
	ls.SetLimits(r.Days, r.MaxMB)
}

func (a *API) logStore(w http.ResponseWriter) *LogStore {
	if a.logdb == nil {
		httpErr(w, http.StatusServiceUnavailable, "log storage is not available")
		return nil
	}
	return a.logdb
}

func int64Param(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return n, nil
}

func (a *API) logSearch(w http.ResponseWriter, r *http.Request) {
	ls := a.logStore(w)
	if ls == nil {
		return
	}
	qs := r.URL.Query()
	q := LogQuery{Server: qs.Get("server"), Proc: qs.Get("proc"), Q: qs.Get("q"), Stream: qs.Get("stream"), FP: qs.Get("fp"),
		Errors: qs.Get("errors") == "1"}
	for name, dst := range map[string]*int64{"from": &q.From, "to": &q.To, "before_id": &q.BeforeID} {
		n, err := int64Param(r, name)
		if err != nil {
			httpErr(w, 400, err.Error())
			return
		}
		*dst = n
	}
	if n, err := int64Param(r, "limit"); err != nil {
		httpErr(w, 400, err.Error())
		return
	} else {
		q.Limit = int(n)
	}
	page, err := ls.Search(q)
	if errors.Is(err, errLogBadQuery) {
		httpErr(w, 400, err.Error())
		return
	}
	if err != nil {
		httpErr(w, 500, "search failed")
		return
	}
	writeJSON(w, page)
}

func (a *API) logContext(w http.ResponseWriter, r *http.Request) {
	ls := a.logStore(w)
	if ls == nil {
		return
	}
	id, err := int64Param(r, "id")
	if err != nil || id <= 0 {
		httpErr(w, 400, "id is required")
		return
	}
	n, _ := int64Param(r, "n")
	rows, err := ls.Context(id, int(n))
	if err != nil {
		httpErr(w, 404, "line not found")
		return
	}
	writeJSON(w, map[string]any{"id": id, "lines": rows})
}

func (a *API) logStats(w http.ResponseWriter, r *http.Request) {
	if ls := a.logStore(w); ls != nil {
		writeJSON(w, ls.Stats())
	}
}

func (a *API) logSetRetention(w http.ResponseWriter, r *http.Request) {
	ls := a.logStore(w)
	if ls == nil {
		return
	}
	var in logRetention
	if !readJSON(w, r, &in) {
		return
	}
	if in.Days < 1 || in.Days > 3650 || in.MaxMB < 16 || in.MaxMB > 102400 {
		httpErr(w, 400, "days must be 1 to 3650 and max_mb 16 to 102400")
		return
	}
	if err := a.store.PutSetting(logRetentionKey, in); err != nil {
		httpErr(w, 500, "could not save")
		return
	}
	ls.SetLimits(in.Days, in.MaxMB)
	a.audit(r, "logs.retention", "", fmt.Sprintf("days=%d max_mb=%d", in.Days, in.MaxMB), true)
	go func() { _, _ = ls.Prune() }() // apply a shorter limit now, not at the next tick
	writeJSON(w, in)
}

func (a *API) logDelete(w http.ResponseWriter, r *http.Request) {
	ls := a.logStore(w)
	if ls == nil {
		return
	}
	qs := r.URL.Query()
	server, proc := qs.Get("server"), qs.Get("proc")
	before, err := int64Param(r, "before")
	if err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	if server == "" && proc == "" && before == 0 && qs.Get("all") != "1" {
		httpErr(w, 400, "give server, proc or before, or all=1 to delete everything")
		return
	}
	n, err := ls.Delete(server, proc, before)
	detail := fmt.Sprintf("rows=%d", n)
	if before > 0 {
		detail += " before=" + time.UnixMilli(before).UTC().Format(time.RFC3339)
	}
	a.audit(r, "logs.delete", server+"/"+proc, detail, err == nil)
	if err != nil {
		httpErr(w, 500, "delete failed")
		return
	}
	writeJSON(w, map[string]int64{"deleted": n})
}
