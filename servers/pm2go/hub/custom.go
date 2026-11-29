package hub

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Custom metrics, app error reports and action calls (issue #103). The app
// side is servers/pm2go/sdk, the protocol is in pm2go-sdk-protocol.md.

// actionWait is how long the hub waits for call_action; it is longer than the
// 30 s the daemon gives the app, so the daemon's answer always arrives first.
var actionWait = 35 * time.Second

// sumKind reports whether the values of several instances of one process add
// up (counters, rates and histogram counts) instead of being averaged.
func sumKind(kind, metric string) bool {
	return kind == "counter" || kind == "meter" || strings.HasSuffix(metric, ".count")
}

// customOf combines one metric over the instances of a process. ok is false
// when no instance reports it.
func customOf(procs []common.ProcessInfo, name, metric string) (v float64, kind string, n int) {
	for _, p := range procs {
		if p.Name != name {
			continue
		}
		x, ok := p.Custom[metric]
		if !ok {
			continue
		}
		kind = p.CustomTypes[metric]
		v += x
		n++
	}
	if n > 0 && !sumKind(kind, metric) {
		v /= float64(n)
	}
	return v, kind, n
}

// persistCustom stores the custom metrics of a snapshot with the same
// timestamp as the other metrics. Called from persistMetrics.
func (r *Registry) persistCustom(server string, s common.Snapshot, ts int64) {
	var rows int
	tx, err := r.store.db.Begin()
	if err != nil {
		return
	}
	for _, p := range s.Processes {
		for metric, v := range p.Custom {
			kind := p.CustomTypes[metric]
			if kind == "" {
				kind = "gauge"
			}
			if _, err := tx.Exec(`INSERT INTO custom_metrics(server,proc,inst,metric,kind,ts,value) VALUES(?,?,?,?,?,?,?)`,
				server, p.Name, p.Instance, metric, kind, ts, v); err == nil {
				rows++
			}
		}
	}
	if rows == 0 {
		tx.Rollback()
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("persist custom metrics: %v", err)
	}
}

// CustomPoint is one point of a custom metric series.
type CustomPoint struct {
	TS    int64   `json:"ts"`
	Value float64 `json:"v"`
}

// CustomSeries is the history of one metric of a process.
type CustomSeries struct {
	Kind   string        `json:"kind"`
	Points []CustomPoint `json:"points"`
}

// CustomHistory returns the bucketed history of every custom metric of a
// process since from, over step milliseconds per bucket. Instances are
// combined per timestamp (sum for counters and rates, average otherwise),
// then averaged inside a bucket (counters keep the maximum).
func (s *Store) CustomHistory(server, proc string, from, step int64) (map[string]*CustomSeries, error) {
	rows, err := s.db.Query(`SELECT metric, kind, (ts/?)*? b,
		CASE WHEN kind='counter' THEN MAX(v) ELSE AVG(v) END
		FROM (SELECT metric, kind, ts,
			CASE WHEN kind IN ('counter','meter') OR metric LIKE '%.count' THEN SUM(value) ELSE AVG(value) END v
			FROM custom_metrics WHERE server=? AND proc=? AND ts>=? GROUP BY metric, kind, ts)
		GROUP BY metric, kind, b ORDER BY metric, b`, step, step, server, proc, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*CustomSeries{}
	for rows.Next() {
		var metric, kind string
		var p CustomPoint
		if err := rows.Scan(&metric, &kind, &p.TS, &p.Value); err != nil {
			return nil, err
		}
		cs := out[metric]
		if cs == nil {
			cs = &CustomSeries{Kind: kind}
			out[metric] = cs
		}
		cs.Points = append(cs.Points, p)
	}
	return out, rows.Err()
}

// ---- alert rule type custom_metric ----

// observeCustom builds one observation per process that reports the rule's
// metric. A process that stops reporting it has no observation, which
// resolves its alert like any other vanished target.
func (e *Engine) observeCustom(r *Rule, sv ServerState) []observation {
	names := map[string]bool{}
	for _, p := range sv.Snapshot.Processes {
		if matches(r.Process, p.Name) {
			if _, ok := p.Custom[r.Metric]; ok {
				names[p.Name] = true
			}
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	var out []observation
	for _, n := range sorted {
		v, _, inst := customOf(sv.Snapshot.Processes, n, r.Metric)
		hit := v > r.Threshold
		if r.Comparison == "<" {
			hit = v < r.Threshold
		}
		out = append(out, observation{server: sv.Name, proc: n, hit: hit, value: v,
			detail: fmt.Sprintf("%s = %s across %d instance(s) (alert when %s %s)", r.Metric, fmtNum(v), inst, r.Comparison, fmtNum(r.Threshold))})
	}
	return out
}

func fmtNum(v float64) string { return fmt.Sprintf("%.4g", v) }

// ---- error reports ----

// OnAppError groups an error the app reported through the SDK into the
// issues, next to the errors found in log lines.
func (r *Registry) OnAppError(server string, e common.AppError) {
	if r.Issues == nil || e.Message == "" || e.Name == "" {
		return
	}
	ts := e.TS
	if ts == 0 {
		ts = time.Now().UnixMilli()
	}
	fp := e.Fingerprint
	if fp == "" {
		fp = Fingerprint(e.Message)
	} else {
		fp = "k:" + fp
	}
	r.Issues.observeReport(server, e.Name, fp, e.Message, e.Stack, ts)
}

func (is *Issues) observeReport(server, name, fp, message, stack string, ts int64) {
	k := issueKey(server, name, fp)
	is.mu.Lock()
	defer is.mu.Unlock()
	i := is.byKey[k]
	if i == nil {
		i = &Issue{Fingerprint: fp, Server: server, Name: name, FirstSeen: ts, Status: "open", Source: "app"}
		is.byKey[k] = i
	}
	i.Sample, i.Stack = message, stack
	i.Count++
	i.LastSeen = ts
	if i.Status == "resolved" {
		i.Status = "open"
	}
	i.dirty = true
}
