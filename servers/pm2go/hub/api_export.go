package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
)

// CSV export of the dashboard data (?format=csv on the page routes). Each
// handler takes the same query parameters as its JSON route and is registered
// inside that route's role wrapper (csvOr in api.go), so the role needed is the
// role of the data. Rows are written as they are read; see csv.go.

// bufResponse collects a handler's JSON answer so the metrics export can reuse the aggregation of the metrics route.
type bufResponse struct {
	h    http.Header
	code int
	buf  bytes.Buffer
}

func (b *bufResponse) Header() http.Header         { return b.h }
func (b *bufResponse) WriteHeader(c int)           { b.code = c }
func (b *bufResponse) Write(p []byte) (int, error) { return b.buf.Write(p) }

// metricsCSV exports /api/servers/{name}/metrics: ?range= as on the page, ?series=system (default) or procs.
func (a *API) metricsCSV(w http.ResponseWriter, r *http.Request) {
	rec := &bufResponse{h: http.Header{}, code: 200}
	a.metrics(rec, r)
	if rec.code != 200 {
		httpErr(w, rec.code, "metrics export failed")
		return
	}
	var m struct {
		System []struct {
			TS      int64   `json:"ts"`
			CPU     float64 `json:"cpu"`
			MemPct  float64 `json:"mem_pct"`
			Load1   float64 `json:"load1"`
			DiskPct float64 `json:"disk_pct"`
			Rx      float64 `json:"rx"`
			Tx      float64 `json:"tx"`
		} `json:"system"`
		Procs map[string][]struct {
			TS       int64   `json:"ts"`
			CPU      float64 `json:"cpu"`
			Mem      float64 `json:"mem"`
			Restarts int64   `json:"restarts"`
		} `json:"procs"`
	}
	if err := json.Unmarshal(rec.buf.Bytes(), &m); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	name := r.PathValue("name")
	if r.URL.Query().Get("series") == "procs" {
		s := newCSVStream(w, "metrics-"+safeFileName(name)+"-processes", "time", "process", "cpu_percent", "memory_bytes", "restarts")
		names := make([]string, 0, len(m.Procs))
		for n := range m.Procs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			for _, p := range m.Procs[n] {
				s.row(csvTime(p.TS), csvText(n), csvFloat(p.CPU), csvFloat(p.Mem), csvInt(p.Restarts))
			}
		}
		_ = s.done()
		return
	}
	s := newCSVStream(w, "metrics-"+safeFileName(name), "time", "cpu_percent", "mem_percent", "load1", "disk_percent", "net_rx_bytes_per_s", "net_tx_bytes_per_s")
	for _, p := range m.System {
		s.row(csvTime(p.TS), csvFloat(p.CPU), csvFloat(p.MemPct), csvFloat(p.Load1), csvFloat(p.DiskPct), csvFloat(p.Rx), csvFloat(p.Tx))
	}
	_ = s.done()
}

// historyCSV exports the alert history, newest first (?limit= rows, default all up to csvMaxRows).
func (a *API) historyCSV(w http.ResponseWriter, r *http.Request) {
	rows, err := a.store.db.Query(`SELECT id,ts,rule_id,rule_name,level,server,proc,state,message,value,COALESCE(notified,0),notify_error,silenced
		FROM alert_history ORDER BY id DESC LIMIT ?`, csvLimit(r))
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	s := newCSVStream(w, "alert-history", "time", "state", "level", "rule", "server", "process", "message", "value", "notified_count", "silenced", "notify_error")
	for rows.Next() {
		var id, ts, ruleID, notified, silenced int64
		var name, level, server, proc, state, msg, nerr string
		var val float64
		if rows.Scan(&id, &ts, &ruleID, &name, &level, &server, &proc, &state, &msg, &val, &notified, &nerr, &silenced) != nil {
			continue
		}
		s.row(csvTime(ts), state, level, csvText(name), csvText(server), csvText(proc), csvText(msg), csvFloat(val), csvInt(notified), csvBool(silenced == 1), csvText(nerr))
	}
	_ = s.done()
}

// auditCSV exports the audit log with the filters of the page (?user=&action=&failed=1), paging through the table.
func (a *API) auditCSV(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := AuditFilter{User: q.Get("user"), Action: q.Get("action"), OnlyFailed: q.Get("failed") == "1", Limit: 500}
	s := newCSVStream(w, "audit-log", "time", "user", "ip", "action", "target", "detail", "success")
	left := csvLimit(r)
	for left > 0 {
		page, err := a.store.ListAudit(f)
		if err != nil || len(page) == 0 {
			break
		}
		for _, e := range page {
			if left == 0 {
				break
			}
			s.row(csvTime(e.TS), csvText(e.User), e.IP, csvText(e.Action), csvText(e.Target), csvText(e.Detail), csvBool(e.Success))
			left--
		}
		f.Before = page[len(page)-1].ID
		if s.err != nil {
			break
		}
	}
	_ = s.done()
}

// deploymentsCSV exports deployments with the filters of the list (?server=&name=&since=).
func (a *API) deploymentsCSV(w http.ResponseWriter, r *http.Request) {
	sql, args := deploymentQuery(r.URL.Query(), csvLimit(r))
	rows, err := a.store.db.Query(sql, args...)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	s := newCSVStream(w, "deployments", "time", "server", "process", "revision", "previous_revision", "branch", "subject", "author", "dirty")
	for rows.Next() {
		var d Deployment
		var dirty int
		if rows.Scan(&d.ID, &d.TS, &d.Server, &d.Name, &d.Revision, &d.Branch, &d.Subject, &d.Author, &dirty, &d.PrevRevision) != nil {
			continue
		}
		s.row(csvTime(d.TS), csvText(d.Server), csvText(d.Name), d.Revision, d.PrevRevision, csvText(d.Branch), csvText(d.Subject), csvText(d.Author), csvBool(dirty == 1))
	}
	_ = s.done()
}

// issuesCSV exports the issues of ?status= (empty = all), newest first.
func (a *API) issuesCSV(w http.ResponseWriter, r *http.Request) {
	list := a.reg.Issues.List(r.URL.Query().Get("status"))
	if n := csvLimit(r); len(list) > n {
		list = list[:n]
	}
	s := newCSVStream(w, "issues", "last_seen", "first_seen", "server", "process", "status", "count", "source", "sample", "stack", "fingerprint")
	for _, i := range list {
		s.row(csvTime(i.LastSeen), csvTime(i.FirstSeen), csvText(i.Server), csvText(i.Name), i.Status, strconv.FormatInt(i.Count, 10), i.Source, csvText(i.Sample), csvText(i.Stack), i.Fingerprint)
	}
	_ = s.done()
}
