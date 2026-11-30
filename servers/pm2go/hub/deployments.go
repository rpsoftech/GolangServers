package hub

import (
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Deployment is one detected change of the git revision a process runs.
type Deployment struct {
	ID           int64  `json:"id"`
	TS           int64  `json:"ts"` // unix ms, when the hub saw the new revision
	Server       string `json:"server"`
	Name         string `json:"name"`
	Revision     string `json:"revision"`
	Branch       string `json:"branch"`
	Subject      string `json:"subject"`
	Author       string `json:"author"`
	Dirty        bool   `json:"dirty"`
	PrevRevision string `json:"prev_revision"`
}

const recentDeployKeep = time.Hour // how long the alert engine can still see a deployment

// deployTracker remembers the last revision seen per (server, process) and the
// deployments of the last hour (for the deployment alert rule). Its zero value is ready to use.
type deployTracker struct {
	mu     sync.Mutex
	last   map[string]string // ringKey -> revision
	recent []Deployment
}

// cleanGit returns the processes with every GitInfo sanitized, so a credential in an
// agent-supplied remote never reaches the API. The input slice is not modified.
func cleanGit(procs []common.ProcessInfo) []common.ProcessInfo {
	var out []common.ProcessInfo
	for i, p := range procs {
		if p.Git == nil {
			continue
		}
		if out == nil {
			out = append([]common.ProcessInfo(nil), procs...)
		}
		g := p.Git.Clean()
		out[i].Git = &g
	}
	if out == nil {
		return procs
	}
	return out
}

// observeDeployments compares the revisions in a snapshot with the last ones seen. The first
// sighting of a process only records a baseline (the baseline survives a hub restart in
// deploy_baseline); a different revision afterwards inserts a deployment.
func (r *Registry) observeDeployments(server string, procs []common.ProcessInfo, now time.Time) {
	seen := map[string]bool{}
	for _, p := range procs {
		if p.Git == nil || p.Git.Revision == "" || seen[p.Name] {
			continue // an empty revision (git gone, not a repo) never counts as a deployment
		}
		seen[p.Name] = true
		r.observeRevision(server, p.Name, *p.Git, now)
	}
}

func (r *Registry) observeRevision(server, name string, g common.GitInfo, now time.Time) {
	k := ringKey(server, name)
	t := &r.deploy
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]string{}
	}
	prev, known := t.last[k]
	if !known {
		err := r.store.db.QueryRow(`SELECT revision FROM deploy_baseline WHERE server=? AND name=?`, server, name).Scan(&prev)
		if err != nil { // no row: first sight of this process
			prev = ""
		}
		if prev == "" {
			if _, err := r.store.db.Exec(`INSERT OR REPLACE INTO deploy_baseline(server,name,revision) VALUES(?,?,?)`, server, name, g.Revision); err != nil {
				log.Printf("deployment baseline: %v", err)
				return
			}
			t.last[k] = g.Revision
			return
		}
		t.last[k] = prev
	}
	if prev == g.Revision {
		return
	}
	d := Deployment{TS: now.UnixMilli(), Server: server, Name: name, Revision: g.Revision, Branch: g.Branch,
		Subject: g.Subject, Author: g.Author, Dirty: g.Dirty, PrevRevision: prev}
	tx, err := r.store.db.Begin()
	if err != nil {
		log.Printf("deployment: %v", err)
		return
	}
	defer tx.Rollback()
	dirty := 0
	if d.Dirty {
		dirty = 1
	}
	res, err := tx.Exec(`INSERT INTO deployments(ts,server,name,revision,branch,subject,author,dirty,prev_revision) VALUES(?,?,?,?,?,?,?,?,?)`,
		d.TS, server, name, d.Revision, d.Branch, d.Subject, d.Author, dirty, d.PrevRevision)
	if err != nil {
		log.Printf("deployment: %v", err)
		return
	}
	d.ID, _ = res.LastInsertId()
	// The same story in the events list on the server page.
	_, _ = tx.Exec(`INSERT INTO events(ts,server,name,inst,type,status,exit_code,reason,manual) VALUES(?,?,?,?,?,?,?,?,?)`,
		d.TS, server, name, 0, "deploy", "", nil, shortRev(d.Revision)+" "+d.Subject, 0)
	if _, err := tx.Exec(`INSERT OR REPLACE INTO deploy_baseline(server,name,revision) VALUES(?,?,?)`, server, name, g.Revision); err != nil {
		log.Printf("deployment baseline: %v", err)
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("deployment: %v", err)
		return
	}
	t.last[k] = g.Revision
	cut := now.Add(-recentDeployKeep).UnixMilli()
	keep := t.recent[:0]
	for _, x := range t.recent {
		if x.TS >= cut {
			keep = append(keep, x)
		}
	}
	t.recent = append(keep, d)
}

func shortRev(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

// recentDeployments returns the deployments of a server since the time, oldest first.
func (r *Registry) recentDeployments(server string, since time.Time) []Deployment {
	t := &r.deploy
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Deployment
	for _, d := range t.recent {
		if d.Server == server && d.TS >= since.UnixMilli() {
			out = append(out, d)
		}
	}
	return out
}

// observeDeployments gives one observation per process that was deployed within the rule's
// window. While it holds, the alert fires once; a second deployment inside the window updates the
// detail but does not notify again.
func (e *Engine) observeDeployments(r *Rule, server string, now time.Time) []observation {
	window := time.Duration(r.WindowS) * time.Second
	if window <= 0 {
		window = time.Minute
	}
	latest := map[string]Deployment{}
	for _, d := range e.reg.recentDeployments(server, now.Add(-window)) {
		if matches(r.Process, d.Name) {
			latest[d.Name] = d
		}
	}
	names := make([]string, 0, len(latest))
	for n := range latest {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []observation
	for _, n := range names {
		d := latest[n]
		detail := fmt.Sprintf("deployed %s", shortRev(d.Revision))
		if d.Branch != "" {
			detail += " on " + d.Branch
		}
		if d.Subject != "" {
			detail += ": " + d.Subject
		}
		if d.Author != "" {
			detail += " (" + d.Author + ")"
		}
		if d.Dirty {
			detail += " [uncommitted changes]"
		}
		out = append(out, observation{server: server, proc: n, hit: true, value: float64(d.TS), detail: detail})
	}
	return out
}

// deployments lists deployments, newest first: ?server=&name=&since=<unix ms>&limit=.
func (a *API) deployments(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	sql, args := deploymentQuery(q, limit)
	rows, err := a.store.db.Query(sql, args...)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		var d Deployment
		var dirty int
		if rows.Scan(&d.ID, &d.TS, &d.Server, &d.Name, &d.Revision, &d.Branch, &d.Subject, &d.Author, &dirty, &d.PrevRevision) == nil {
			d.Dirty = dirty == 1
			out = append(out, d)
		}
	}
	writeJSON(w, out)
}

// deploymentQuery builds the SELECT for the deployments list and its CSV export (same filters).
func deploymentQuery(q url.Values, limit int) (string, []any) {
	sql, args := `SELECT id,ts,server,name,revision,branch,subject,author,dirty,prev_revision FROM deployments WHERE 1=1`, []any{}
	if s := q.Get("server"); s != "" {
		sql += ` AND server=?`
		args = append(args, s)
	}
	if n := q.Get("name"); n != "" {
		sql += ` AND name=?`
		args = append(args, n)
	}
	if since, err := strconv.ParseInt(q.Get("since"), 10, 64); err == nil && since > 0 {
		sql += ` AND ts>=?`
		args = append(args, since)
	}
	sql += ` ORDER BY ts DESC, id DESC LIMIT ?`
	return sql, append(args, limit)
}
