package hub

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
	"github.com/rpsoftech/golang-servers/utility/updater"
)

// maxProcessSeries caps how many (server, process) pairs one scrape reports.
// The rest are counted in pm2go_metrics_dropped_series so the cap is visible.
const maxProcessSeries = 2000

// rowCounts are table sizes, refreshed in the background at most once per
// minute: COUNT(*) on a big table is slow and a scrape must stay cheap.
type rowCounts struct {
	mu      sync.Mutex
	vals    map[string]int64
	at      time.Time
	loading atomic.Bool
}

func (c *rowCounts) get(refresh func() map[string]int64) map[string]int64 {
	c.mu.Lock()
	out, stale := c.vals, time.Since(c.at) > time.Minute
	c.mu.Unlock()
	if stale && c.loading.CompareAndSwap(false, true) {
		go func() {
			defer c.loading.Store(false)
			v := refresh()
			c.mu.Lock()
			c.vals, c.at = v, time.Now()
			c.mu.Unlock()
		}()
	}
	return out
}

// Collector turns the hub state into one Prometheus document. It only reads
// snapshots and atomics: Registry.States copies the host table under the
// registry lock for a few microseconds, nothing else takes a lock a hot path
// needs.
type Collector struct {
	Reg    *Registry
	Engine *Engine
	Notif  *Dispatcher
	Logs   *LogStore
	Store  *Store
	Home   string
	Now    func() time.Time
	rows   rowCounts
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

type procAgg struct {
	cpu       float64
	mem       int64
	restarts  int
	n         int
	healthy   int
	unhealthy int
}

// Write renders every family into w.
func (c *Collector) Write(w *common.PromWriter) {
	start := time.Now()
	now := c.now()
	L := common.L

	w.Family("pm2go_build_info", "gauge", "Hub build: version, release channel and Go version. Always 1.")
	ch := updater.BuildEnv
	if ch == "" {
		ch = "none"
	}
	w.Sample("pm2go_build_info", 1, L("version", Version), L("channel", ch), L("go", runtime.Version()))

	var states []ServerState
	if c.Reg != nil {
		states = c.Reg.States()
	}
	sort.Slice(states, func(i, j int) bool { return states[i].Name < states[j].Name })

	online := 0
	for _, s := range states {
		if s.Online {
			online++
		}
	}
	w.Family("pm2go_agents_connected", "gauge", "Agents with a live connection and a recent snapshot.")
	w.Sample("pm2go_agents_connected", float64(online))
	w.Family("pm2go_servers_known", "gauge", "Servers the hub knows, online or not.")
	w.Sample("pm2go_servers_known", float64(len(states)))

	w.Family("pm2go_server_up", "gauge", "1 when the server is online, 0 when not.")
	w.Family("pm2go_server_last_seen_age_seconds", "gauge", "Seconds since the hub last heard from the server.")
	w.Family("pm2go_server_snapshot_lag_seconds", "gauge", "Seconds between the agent's clock when it took the last snapshot and the hub's clock now.")
	for _, s := range states {
		sv := L("server", s.Name)
		up := 0.0
		if s.Online {
			up = 1
		}
		w.Sample("pm2go_server_up", up, sv)
		if s.LastSeen > 0 {
			w.Sample("pm2go_server_last_seen_age_seconds", float64(now.UnixMilli()-s.LastSeen)/1000, sv)
		}
		if s.Snapshot != nil && s.Snapshot.TS > 0 {
			w.Sample("pm2go_server_snapshot_lag_seconds", float64(now.UnixMilli()-s.Snapshot.TS)/1000, sv)
		}
	}

	w.Family("pm2go_server_cpu_percent", "gauge", "Host CPU busy percent.")
	w.Family("pm2go_server_memory_used_percent", "gauge", "Host memory used percent.")
	w.Family("pm2go_server_disk_used_percent", "gauge", "Host disk used percent.")
	w.Family("pm2go_server_load1", "gauge", "Host load average over one minute.")
	for _, s := range states {
		if s.Snapshot == nil {
			continue
		}
		sv, sy := L("server", s.Name), s.Snapshot.System
		w.Sample("pm2go_server_cpu_percent", sy.CPU, sv)
		w.Sample("pm2go_server_memory_used_percent", sy.MemPercent, sv)
		w.Sample("pm2go_server_disk_used_percent", sy.DiskPct, sv)
		w.Sample("pm2go_server_load1", sy.Load1, sv)
	}
	writeHostMetrics(w, states) // mounts, interfaces, fds (hostmetrics.go)

	// processes: status counts per server, then per (server, name) aggregates
	w.Family("pm2go_processes", "gauge", "Process instances by server and status.")
	type pkey struct{ server, name string }
	aggs := map[pkey]*procAgg{}
	var order []pkey
	dropped := 0
	for _, s := range states {
		if s.Snapshot == nil {
			continue
		}
		byStatus := map[string]int{}
		for _, p := range s.Snapshot.Processes {
			byStatus[p.Status]++
			k := pkey{s.Name, p.Name}
			a := aggs[k]
			if a == nil {
				if len(aggs) >= maxProcessSeries {
					dropped++
					continue
				}
				a = &procAgg{}
				aggs[k] = a
				order = append(order, k)
			}
			a.cpu += p.CPU
			a.mem += p.MemoryB
			a.restarts += p.Restarts
			a.n++
			switch p.Health {
			case "healthy":
				a.healthy++
			case "unhealthy":
				a.unhealthy++
			}
		}
		for _, st := range common.SortedKeys(byStatus) {
			w.Sample("pm2go_processes", float64(byStatus[st]), L("server", s.Name), L("status", st))
		}
	}
	w.Family("pm2go_process_instances", "gauge", "Instances of a process.")
	w.Family("pm2go_process_cpu_percent", "gauge", "CPU percent of a process, summed over its instances.")
	w.Family("pm2go_process_memory_bytes", "gauge", "Resident memory of a process, summed over its instances.")
	w.Family("pm2go_process_restarts_total", "counter", "Restarts of a process since it was created (resets when it is deleted).")
	w.Family("pm2go_process_unhealthy_instances", "gauge", "Instances whose health check fails.")
	for _, k := range order {
		a, lb := aggs[k], []common.PromLabel{L("server", k.server), L("process", k.name)}
		w.Sample("pm2go_process_instances", float64(a.n), lb...)
		w.Sample("pm2go_process_cpu_percent", a.cpu, lb...)
		w.Sample("pm2go_process_memory_bytes", float64(a.mem), lb...)
		w.Sample("pm2go_process_restarts_total", float64(a.restarts), lb...)
		w.Sample("pm2go_process_unhealthy_instances", float64(a.unhealthy), lb...)
	}
	w.Family("pm2go_metrics_dropped_series", "gauge", "Series left out of this scrape because of a cardinality cap.")
	w.Sample("pm2go_metrics_dropped_series", float64(dropped), L("kind", "process"))

	// alerts
	if c.Engine != nil {
		firing, pending := map[string]int{"info": 0, "warning": 0, "critical": 0}, map[string]int{"info": 0, "warning": 0, "critical": 0}
		for _, a := range c.Engine.Active() {
			m := pending
			if a.State == "firing" {
				m = firing
			}
			if _, ok := m[a.Level]; ok {
				m[a.Level]++
			}
		}
		w.Family("pm2go_alerts_firing", "gauge", "Alerts firing by level.")
		for _, lv := range common.SortedKeys(firing) {
			w.Sample("pm2go_alerts_firing", float64(firing[lv]), L("level", lv))
		}
		w.Family("pm2go_alerts_pending", "gauge", "Alerts whose condition holds but have not fired yet, by level.")
		for _, lv := range common.SortedKeys(pending) {
			w.Sample("pm2go_alerts_pending", float64(pending[lv]), L("level", lv))
		}
		w.Family("pm2go_alert_rules", "gauge", "Enabled alert rules.")
		n := 0
		for _, r := range c.Engine.Rules() {
			if r.Enabled {
				n++
			}
		}
		w.Sample("pm2go_alert_rules", float64(n))
	}
	writeDur(w, "pm2go_alert_evaluation_duration_seconds", "One pass of the alert engine.", &hubStats.evalDur)

	// notifications
	w.Family("pm2go_notifications_total", "counter", "Notification deliveries by channel kind and result.")
	var kinds []string
	hubStats.deliveries.Range(func(k, _ any) bool { kinds = append(kinds, k.(string)); return true })
	sort.Strings(kinds)
	for _, k := range kinds {
		v, _ := hubStats.deliveries.Load(k)
		d := v.(*deliveryStat)
		for _, r := range []struct {
			name string
			n    int64
		}{{"ok", d.ok.Load()}, {"failed", d.failed.Load()}, {"dropped", d.dropped.Load()}, {"suppressed", d.suppressed.Load()}} {
			w.Sample("pm2go_notifications_total", float64(r.n), L("kind", k), L("result", r.name))
		}
	}
	if c.Notif != nil {
		w.Family("pm2go_notification_queue_depth", "gauge", "Notifications waiting to be sent.")
		w.Sample("pm2go_notification_queue_depth", float64(c.Notif.Pending()))
	}

	// ingest
	if c.Logs != nil {
		w.Family("pm2go_log_lines_written_total", "counter", "Log lines written to the log database.")
		w.Sample("pm2go_log_lines_written_total", float64(c.Logs.written.Load()))
		w.Family("pm2go_log_lines_dropped_total", "counter", "Log lines dropped before storage, by reason.")
		w.Sample("pm2go_log_lines_dropped_total", float64(c.Logs.droppedRate.Load()), L("reason", "rate_limited"))
		w.Sample("pm2go_log_lines_dropped_total", float64(c.Logs.droppedFull.Load()), L("reason", "queue_full"))
		w.Family("pm2go_log_write_errors_total", "counter", "Failed log database writes.")
		w.Sample("pm2go_log_write_errors_total", float64(c.Logs.writeErrors.Load()))
		w.Family("pm2go_log_queue_depth", "gauge", "Log lines waiting for the writer.")
		w.Sample("pm2go_log_queue_depth", float64(len(c.Logs.ch)))
		w.Family("pm2go_log_queue_capacity", "gauge", "Capacity of the log queue.")
		w.Sample("pm2go_log_queue_capacity", float64(cap(c.Logs.ch)))
		w.Family("pm2go_log_db_bytes", "gauge", "Size of logs.db with its write-ahead log.")
		w.Sample("pm2go_log_db_bytes", float64(c.Logs.FileBytes()))
	}
	w.Family("pm2go_hub_db_bytes", "gauge", "Size of hub.db with its write-ahead log.")
	w.Sample("pm2go_hub_db_bytes", float64(fileBytes(filepath.Join(c.Home, "hub.db"))))
	w.Family("pm2go_events_written_total", "counter", "Process events stored since the hub started.")
	w.Sample("pm2go_events_written_total", float64(hubStats.events.Load()))
	writeDur(w, "pm2go_sqlite_write_duration_seconds", "One metrics persist transaction on hub.db.", &hubStats.sqliteDur)
	w.Family("pm2go_table_rows", "gauge", "Rows per table, refreshed at most once a minute (absent until the first refresh).")
	for tbl, n := range c.rows.get(c.countRows) {
		w.Sample("pm2go_table_rows", float64(n), L("table", tbl))
	}

	// http
	w.Family("pm2go_http_requests_total", "counter", "HTTP requests by route pattern and status class.")
	w.Family("pm2go_http_request_duration_seconds", "histogram", "HTTP request duration by route pattern and status class.")
	var keys []string
	hubStats.routes.Range(func(k, _ any) bool { keys = append(keys, k.(string)); return true })
	sort.Strings(keys)
	for _, k := range keys {
		v, _ := hubStats.routes.Load(k)
		rs := v.(*routeStat)
		i := strings.LastIndexByte(k, '|')
		lb := []common.PromLabel{L("route", k[:i]), L("code", k[i+1:])}
		cnt := rs.count.Load()
		w.Sample("pm2go_http_requests_total", float64(cnt), lb...)
		counts := make([]int64, len(httpBuckets))
		for j := range counts {
			counts[j] = rs.buckets[j].Load()
		}
		w.Histogram("pm2go_http_request_duration_seconds", httpBuckets, counts, float64(rs.sumNs.Load())/1e9, cnt, lb...)
	}
	w.Family("pm2go_websocket_clients", "gauge", "Open websocket connections by kind (agent, logs).")
	for _, k := range []string{"agent", "logs"} {
		var n int64
		if v, ok := hubStats.wsClients.Load(k); ok {
			n = v.(*atomic.Int64).Load()
		}
		w.Sample("pm2go_websocket_clients", float64(n), L("kind", k))
	}

	w.Family("pm2go_scrape_duration_seconds", "gauge", "Time spent building this document.")
	w.Sample("pm2go_scrape_duration_seconds", time.Since(start).Seconds())
}

// writeDur emits count, sum, last and max of a duration stat as four families.
func writeDur(w *common.PromWriter, name, help string, d *durStat) {
	w.Family(name+"_count", "counter", help+" Number of observations.")
	w.Sample(name+"_count", float64(d.n.Load()))
	w.Family(name+"_sum", "counter", help+" Total seconds.")
	w.Sample(name+"_sum", float64(d.sum.Load())/1e9)
	w.Family(name+"_last", "gauge", help+" Most recent, in seconds.")
	w.Sample(name+"_last", float64(d.last.Load())/1e9)
	w.Family(name+"_max", "gauge", help+" Largest since the hub started, in seconds.")
	w.Sample(name+"_max", float64(d.max.Load())/1e9)
}

func fileBytes(p string) int64 {
	var n int64
	for _, f := range []string{p, p + "-wal"} {
		if st, err := os.Stat(f); err == nil {
			n += st.Size()
		}
	}
	return n
}

func (c *Collector) countRows() map[string]int64 {
	out := map[string]int64{}
	if c.Store != nil {
		for _, t := range []string{"sys_metrics", "proc_metrics", "mount_metrics", "net_metrics", "events"} { // fixed names, never user input
			var n int64
			if c.Store.db.QueryRow(`SELECT COUNT(*) FROM `+t).Scan(&n) == nil {
				out[t] = n
			}
		}
	}
	if c.Logs != nil {
		var n int64
		if c.Logs.db.QueryRow(`SELECT COUNT(*) FROM logs`).Scan(&n) == nil {
			out["logs"] = n
		}
	}
	return out
}
