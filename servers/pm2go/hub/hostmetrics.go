package hub

import (
	"database/sql"
	"fmt"
	"net/http"
	"path"
	"sort"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Host metrics of issue #165 (docs/knowledge-base/pm2go-host-metrics.md): disk
// usage per mount, network per interface, and per-process file descriptors,
// threads and IO. This file holds the storage (migration 16), the history API,
// the hub setting for the storing interval, the alert observation for mounts
// and the Prometheus series.

// Migration 16: history tables for mounts and interfaces, and four more
// columns on proc_metrics. Rows per stored snapshot are bounded by
// common.MaxMounts and common.MaxIfaces; Store.Prune deletes them with the
// other metrics.
const schemaV16 = `
CREATE TABLE mount_metrics (
  server TEXT NOT NULL, ts INTEGER NOT NULL, mount TEXT NOT NULL,
  pct REAL, used INTEGER, total INTEGER);
CREATE INDEX mount_metrics_idx ON mount_metrics(server, ts);
CREATE TABLE net_metrics (
  server TEXT NOT NULL, ts INTEGER NOT NULL, iface TEXT NOT NULL,
  rx REAL, tx REAL, rx_err INTEGER, tx_err INTEGER);
CREATE INDEX net_metrics_idx ON net_metrics(server, ts);
ALTER TABLE proc_metrics ADD COLUMN fds INTEGER NOT NULL DEFAULT 0;
ALTER TABLE proc_metrics ADD COLUMN threads INTEGER NOT NULL DEFAULT 0;
ALTER TABLE proc_metrics ADD COLUMN io_r REAL NOT NULL DEFAULT 0;
ALTER TABLE proc_metrics ADD COLUMN io_w REAL NOT NULL DEFAULT 0;
`

// settingHostMetrics is the settings-table key of HostMetricsSettings.
const settingHostMetrics = "host_metrics"

// Limits of the storing interval in seconds.
const (
	defaultStoreIntervalS = 10
	minStoreIntervalS     = 2
	maxStoreIntervalS     = 3600
)

// HostMetricsSettings is the hub-wide setting: how often a snapshot of each
// server is written to the history tables (0 = 10 s). The agent samples more
// often (pm2go daemon --sample-interval); only the stored history is thinned.
type HostMetricsSettings struct {
	IntervalS int `json:"interval_s"`
}

func (s HostMetricsSettings) effective() time.Duration {
	if s.IntervalS <= 0 {
		return defaultStoreIntervalS * time.Second
	}
	return time.Duration(min(max(s.IntervalS, minStoreIntervalS), maxStoreIntervalS)) * time.Second
}

// loadMetricInterval reads the setting into the registry; called at start and after a change.
func (r *Registry) loadMetricInterval() {
	var s HostMetricsSettings
	if r.store != nil {
		_, _ = r.store.GetSetting(settingHostMetrics, &s)
	}
	r.metricIvl.Store(int64(s.effective()))
}

// metricEvery is the minimum time between two stored snapshots of a server.
func (r *Registry) metricEvery() time.Duration {
	if v := r.metricIvl.Load(); v > 0 {
		return time.Duration(v)
	}
	return defaultStoreIntervalS * time.Second
}

// persistHostExtra writes the mount and interface rows of one snapshot inside
// the transaction of persistMetrics.
func persistHostExtra(tx *sql.Tx, server string, ts int64, sy common.SystemSample) {
	for i, m := range sy.Mounts {
		if i >= common.MaxMounts {
			break
		}
		_, _ = tx.Exec(`INSERT INTO mount_metrics(server,ts,mount,pct,used,total) VALUES(?,?,?,?,?,?)`, server, ts, m.Path, m.Pct, m.Used, m.Total)
	}
	for i, n := range sy.Nets {
		if i >= common.MaxIfaces {
			break
		}
		_, _ = tx.Exec(`INSERT INTO net_metrics(server,ts,iface,rx,tx,rx_err,tx_err) VALUES(?,?,?,?,?,?,?)`, server, ts, n.Name, n.RxBps, n.TxBps, n.RxErrs, n.TxErrs)
	}
}

// observeMounts is the system_mount alert: one observation per mount that
// matches the rule's glob, keyed by the mount path.
func observeMounts(r *Rule, sv ServerState) []observation {
	var out []observation
	for _, m := range sv.Snapshot.System.Mounts {
		if r.Mount != "" && r.Mount != "*" {
			if ok, _ := path.Match(r.Mount, m.Path); !ok {
				continue
			}
		}
		out = append(out, observation{server: sv.Name, proc: m.Path, hit: m.Pct > r.Threshold, value: m.Pct,
			detail: fmt.Sprintf("%s %.1f%% of %s used (threshold %.0f%%)", m.Path, m.Pct, humanBytes(m.Total), r.Threshold)})
	}
	return out
}

// hostMetricRoutes registers the history API and the setting.
func (a *API) hostMetricRoutes(mux *http.ServeMux, viewer, admin func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/servers/{name}/host-metrics", viewer(a.hostMetrics))
	mux.HandleFunc("GET /api/settings/host-metrics", viewer(a.getHostMetricsSetting))
	mux.HandleFunc("PUT /api/settings/host-metrics", admin(a.putHostMetricsSetting))
}

type hostMetricsView struct {
	IntervalS int `json:"interval_s"`
	Effective int `json:"effective_s"`
	Min       int `json:"min_s"`
	Max       int `json:"max_s"`
}

func (a *API) hostMetricsView() hostMetricsView {
	var s HostMetricsSettings
	_, _ = a.store.GetSetting(settingHostMetrics, &s)
	return hostMetricsView{IntervalS: s.IntervalS, Effective: int(s.effective() / time.Second), Min: minStoreIntervalS, Max: maxStoreIntervalS}
}

func (a *API) getHostMetricsSetting(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, a.hostMetricsView())
}

func (a *API) putHostMetricsSetting(w http.ResponseWriter, r *http.Request) {
	var in HostMetricsSettings
	if !readJSON(w, r, &in) {
		return
	}
	if in.IntervalS != 0 && (in.IntervalS < minStoreIntervalS || in.IntervalS > maxStoreIntervalS) {
		httpErr(w, 400, fmt.Sprintf("interval_s must be 0 (default) or between %d and %d", minStoreIntervalS, maxStoreIntervalS))
		return
	}
	if err := a.store.PutSetting(settingHostMetrics, in); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.reg.loadMetricInterval()
	writeJSON(w, a.hostMetricsView())
}

type mountPt struct {
	TS    int64   `json:"ts"`
	Pct   float64 `json:"pct"`
	Used  float64 `json:"used"`
	Total float64 `json:"total"`
}

type netPt struct {
	TS    int64   `json:"ts"`
	Rx    float64 `json:"rx"`
	Tx    float64 `json:"tx"`
	RxErr float64 `json:"rx_err"`
	TxErr float64 `json:"tx_err"`
}

type procHostPt struct {
	TS      int64   `json:"ts"`
	Fds     float64 `json:"fds"`
	Threads float64 `json:"threads"`
	IORead  float64 `json:"io_r"`
	IOWrite float64 `json:"io_w"`
}

// hostMetrics answers GET /api/servers/{name}/host-metrics?range=1h[&proc=name].
// Without proc it returns the mounts and interfaces of the server, with proc the
// fds, threads and IO of that process summed over its instances.
func (a *API) hostMetrics(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	d, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		d = time.Hour
	}
	from := time.Now().Add(-d).UnixMilli()
	step := max(d.Milliseconds()/240, 10_000)
	resp := struct {
		Mounts map[string][]mountPt    `json:"mounts"`
		Nets   map[string][]netPt      `json:"nets"`
		Procs  map[string][]procHostPt `json:"procs"`
	}{Mounts: map[string][]mountPt{}, Nets: map[string][]netPt{}, Procs: map[string][]procHostPt{}}

	if proc := r.URL.Query().Get("proc"); proc != "" {
		rows, err := a.store.db.Query(`SELECT (ts/?)*? b, AVG(f), AVG(t), AVG(ir), AVG(iw) FROM
			(SELECT ts, SUM(fds) f, SUM(threads) t, SUM(io_r) ir, SUM(io_w) iw FROM proc_metrics WHERE server=? AND name=? AND ts>=? GROUP BY ts)
			GROUP BY b ORDER BY b`, step, step, name, proc, from)
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
		for rows.Next() {
			var p procHostPt
			if rows.Scan(&p.TS, &p.Fds, &p.Threads, &p.IORead, &p.IOWrite) == nil {
				resp.Procs[proc] = append(resp.Procs[proc], p)
			}
		}
		rows.Close()
		writeJSON(w, resp)
		return
	}

	rows, err := a.store.db.Query(`SELECT mount, (ts/?)*? b, AVG(pct), AVG(used), AVG(total) FROM mount_metrics
		WHERE server=? AND ts>=? GROUP BY mount, b ORDER BY b`, step, step, name, from)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	for rows.Next() {
		var m string
		var p mountPt
		if rows.Scan(&m, &p.TS, &p.Pct, &p.Used, &p.Total) == nil {
			resp.Mounts[m] = append(resp.Mounts[m], p)
		}
	}
	rows.Close()
	rows, err = a.store.db.Query(`SELECT iface, (ts/?)*? b, AVG(rx), AVG(tx), MAX(rx_err), MAX(tx_err) FROM net_metrics
		WHERE server=? AND ts>=? GROUP BY iface, b ORDER BY b`, step, step, name, from)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	for rows.Next() {
		var n string
		var p netPt
		if rows.Scan(&n, &p.TS, &p.Rx, &p.Tx, &p.RxErr, &p.TxErr) == nil {
			resp.Nets[n] = append(resp.Nets[n], p)
		}
	}
	rows.Close()
	writeJSON(w, resp)
}

// writeHostMetrics adds the per-mount and per-interface series of every server
// to the hub's Prometheus document. Series are bounded by the caps in
// common (16 mounts and 16 interfaces per server) and by maxProcessSeries.
func writeHostMetrics(w *common.PromWriter, states []ServerState) {
	L := common.L
	w.Family("pm2go_server_mount_used_percent", "gauge", "Used percent of a mount point of the server.")
	w.Family("pm2go_server_net_receive_bytes_per_second", "gauge", "Received bytes per second of an interface of the server.")
	w.Family("pm2go_server_net_transmit_bytes_per_second", "gauge", "Transmitted bytes per second of an interface of the server.")
	w.Family("pm2go_server_net_errors_total", "counter", "Receive and transmit errors of an interface since boot.")
	type fdKey struct{ server, name string }
	fds := map[fdKey]int{}
	var order []fdKey
	for _, s := range states {
		if s.Snapshot == nil {
			continue
		}
		sv := L("server", s.Name)
		for _, m := range s.Snapshot.System.Mounts {
			w.Sample("pm2go_server_mount_used_percent", m.Pct, sv, L("mount", m.Path))
		}
		for _, n := range s.Snapshot.System.Nets {
			w.Sample("pm2go_server_net_receive_bytes_per_second", n.RxBps, sv, L("interface", n.Name))
			w.Sample("pm2go_server_net_transmit_bytes_per_second", n.TxBps, sv, L("interface", n.Name))
			w.Sample("pm2go_server_net_errors_total", float64(n.RxErrs), sv, L("interface", n.Name), L("direction", "receive"))
			w.Sample("pm2go_server_net_errors_total", float64(n.TxErrs), sv, L("interface", n.Name), L("direction", "transmit"))
		}
		for _, p := range s.Snapshot.Processes {
			k := fdKey{s.Name, p.Name}
			if _, ok := fds[k]; !ok {
				if len(order) >= maxProcessSeries {
					continue
				}
				order = append(order, k)
			}
			fds[k] = max(fds[k], p.Fds)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].server != order[j].server {
			return order[i].server < order[j].server
		}
		return order[i].name < order[j].name
	})
	w.Family("pm2go_process_open_fds_max", "gauge", "Open file descriptors of the busiest instance of the app.")
	for _, k := range order {
		w.Sample("pm2go_process_open_fds_max", float64(fds[k]), L("server", k.server), L("process", k.name))
	}
}
