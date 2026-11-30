package daemon

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Optional Prometheus endpoint of the daemon (pm2go daemon --metrics-listen).
// Off by default. It has no authentication, so it binds only a loopback TCP
// address or a unix socket (mode 0600). See docs/knowledge-base/pm2go-metrics.md.

const (
	maxMetricProcesses = 500 // process instances reported per scrape
	maxCustomPerProc   = 50  // SDK gauges reported per process
	maxCustomTotal     = 1000
)

// ValidateMetricsListen accepts "unix:/path/to.sock", "127.0.0.1:port",
// "[::1]:port" and "localhost:port". Everything else is refused.
func ValidateMetricsListen(addr string) error {
	if addr == "" {
		return nil
	}
	if p, ok := strings.CutPrefix(addr, "unix:"); ok {
		if p == "" {
			return errors.New("metrics-listen: empty unix socket path")
		}
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("metrics-listen %q: %v", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("metrics-listen %q: the daemon endpoint has no authentication, use 127.0.0.1:PORT or unix:/path/to.sock", addr)
}

// ServeMetrics starts the endpoint and returns a stop function. The server is
// closed when stop is called.
func (m *Manager) ServeMetrics(addr, version string) (stop func(), err error) {
	if err := ValidateMetricsListen(addr); err != nil {
		return nil, err
	}
	var ln net.Listener
	if p, ok := strings.CutPrefix(addr, "unix:"); ok {
		_ = os.Remove(p)
		if ln, err = net.Listen("unix", p); err != nil {
			return nil, err
		}
		_ = os.Chmod(p, 0o600)
	} else if ln, err = net.Listen("tcp", addr); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		pw := common.NewPromWriter()
		WriteMetrics(pw, m.List(), m.System(), version)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(pw.Bytes())
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	return func() { srv.Close() }, nil
}

// WriteMetrics renders the daemon document from already sampled state.
func WriteMetrics(w *common.PromWriter, procs []common.ProcessInfo, sys common.SystemSample, version string) {
	L := common.L
	w.Family("pm2go_daemon_build_info", "gauge", "Daemon version. Always 1.")
	w.Sample("pm2go_daemon_build_info", 1, L("version", version))

	w.Family("pm2go_host_cpu_percent", "gauge", "Host CPU busy percent.")
	w.Sample("pm2go_host_cpu_percent", sys.CPU)
	w.Family("pm2go_host_cpu_count", "gauge", "Logical CPUs.")
	w.Sample("pm2go_host_cpu_count", float64(sys.CPUCount))
	w.Family("pm2go_host_memory_total_bytes", "gauge", "Host memory.")
	w.Sample("pm2go_host_memory_total_bytes", float64(sys.MemTotal))
	w.Family("pm2go_host_memory_used_bytes", "gauge", "Host memory in use.")
	w.Sample("pm2go_host_memory_used_bytes", float64(sys.MemUsed))
	w.Family("pm2go_host_disk_total_bytes", "gauge", "Size of the disk that holds the pm2go home.")
	w.Sample("pm2go_host_disk_total_bytes", float64(sys.DiskTotal))
	w.Family("pm2go_host_disk_used_bytes", "gauge", "Used bytes of that disk.")
	w.Sample("pm2go_host_disk_used_bytes", float64(sys.DiskUsed))
	w.Family("pm2go_host_load", "gauge", "Load average by window.")
	w.Sample("pm2go_host_load", sys.Load1, L("window", "1m"))
	w.Sample("pm2go_host_load", sys.Load5, L("window", "5m"))
	w.Sample("pm2go_host_load", sys.Load15, L("window", "15m"))
	w.Family("pm2go_host_uptime_seconds", "gauge", "Host uptime.")
	w.Sample("pm2go_host_uptime_seconds", float64(sys.UptimeS))

	w.Family("pm2go_process_up", "gauge", "1 when the instance is online, 0 otherwise.")
	w.Family("pm2go_process_status", "gauge", "1 for the current status of the instance.")
	w.Family("pm2go_process_cpu_percent", "gauge", "CPU percent of the instance.")
	w.Family("pm2go_process_memory_bytes", "gauge", "Resident memory of the instance.")
	w.Family("pm2go_process_uptime_seconds", "gauge", "Seconds since the instance started.")
	w.Family("pm2go_process_restarts_total", "counter", "Restarts of the instance.")
	w.Family("pm2go_process_healthy", "gauge", "1 healthy, 0 unhealthy; absent without a health check or while unknown.")
	dropped, custom := 0, 0
	type cm struct {
		name string
		lb   []common.PromLabel
		v    float64
	}
	var customs []cm
	seen := map[string]bool{}
	for i, p := range procs {
		if i >= maxMetricProcesses {
			dropped++
			continue
		}
		lb := []common.PromLabel{L("process", p.Name), L("instance", fmt.Sprint(p.Instance))}
		up := 0.0
		if p.Status == "online" {
			up = 1
		}
		w.Sample("pm2go_process_up", up, lb...)
		w.Sample("pm2go_process_status", 1, append(append([]common.PromLabel{}, lb...), L("status", p.Status))...)
		w.Sample("pm2go_process_cpu_percent", p.CPU, lb...)
		w.Sample("pm2go_process_memory_bytes", float64(p.MemoryB), lb...)
		w.Sample("pm2go_process_uptime_seconds", float64(p.UptimeMs)/1000, lb...)
		w.Sample("pm2go_process_restarts_total", float64(p.Restarts), lb...)
		switch p.Health {
		case "healthy":
			w.Sample("pm2go_process_healthy", 1, lb...)
		case "unhealthy":
			w.Sample("pm2go_process_healthy", 0, lb...)
		}
		n := 0
		for _, k := range common.SortedKeys(p.Custom) {
			if p.CustomTypes[k] != "gauge" { // counters, meters and histograms have their own semantics: only gauges are exported
				continue
			}
			if n >= maxCustomPerProc || custom >= maxCustomTotal {
				dropped++
				continue
			}
			name := "pm2go_app_" + common.SanitizePromName(k, true)
			id := name + "|" + p.Name + "|" + fmt.Sprint(p.Instance)
			if seen[id] {
				dropped++
				continue
			}
			seen[id] = true
			n++
			custom++
			customs = append(customs, cm{name, lb, p.Custom[k]})
		}
	}
	for _, c := range customs { // families are written together, after the loop
		w.Family(c.name, "gauge", "Custom gauge reported by the app through the SDK.")
	}
	byName := map[string][]cm{}
	var names []string
	for _, c := range customs {
		if byName[c.name] == nil {
			names = append(names, c.name)
		}
		byName[c.name] = append(byName[c.name], c)
	}
	for _, n := range names {
		for _, c := range byName[n] {
			w.Sample(c.name, c.v, c.lb...)
		}
	}
	w.Family("pm2go_metrics_dropped_series", "gauge", "Series left out of this scrape because of a cap.")
	w.Sample("pm2go_metrics_dropped_series", float64(dropped))
	writeHostExtra(w, procs, sys)
}
