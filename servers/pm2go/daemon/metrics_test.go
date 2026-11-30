package daemon

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func TestWriteMetrics(t *testing.T) {
	nasty := "web\"x\\y\nz"
	procs := []common.ProcessInfo{
		{Name: nasty, Instance: 0, Status: "online", CPU: 4, MemoryB: 100, UptimeMs: 5000, Restarts: 2, Health: "healthy",
			Custom:      map[string]float64{"queue.depth": 7, "jobs": 9, "9lives": 1},
			CustomTypes: map[string]string{"queue.depth": "gauge", "jobs": "counter", "9lives": "gauge"}},
		{Name: "api", Instance: 1, Status: "errored", Health: "unhealthy"},
	}
	w := common.NewPromWriter()
	WriteMetrics(w, procs, common.SystemSample{CPU: 3, CPUCount: 4, Load1: 1.5, MemTotal: 10}, "42")
	d, err := common.ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatalf("%v\n%s", err, w.Bytes())
	}
	if s, ok := d.Find("pm2go_process_memory_bytes", map[string]string{"process": nasty}); !ok || s.Value != 100 {
		t.Fatal("escaped process label lost")
	}
	if s, ok := d.Find("pm2go_app_queue_depth", map[string]string{"process": nasty}); !ok || s.Value != 7 {
		t.Fatal("gauge not exported with sanitised name")
	}
	if _, ok := d.Find("pm2go_app_jobs", nil); ok {
		t.Fatal("counter exported, only gauges should be")
	}
	if _, ok := d.Find("pm2go_app__9lives", nil); !ok {
		t.Fatal("name starting with a digit not repaired")
	}
	if s, _ := d.Find("pm2go_process_healthy", map[string]string{"process": "api"}); s.Value != 0 {
		t.Fatal("unhealthy should be 0")
	}
	if s, _ := d.Find("pm2go_host_load", map[string]string{"window": "1m"}); s.Value != 1.5 {
		t.Fatal("load")
	}
}

func TestWriteMetricsCaps(t *testing.T) {
	var procs []common.ProcessInfo
	for i := 0; i < 2000; i++ {
		procs = append(procs, common.ProcessInfo{Name: fmt.Sprintf("p%d", i), Status: "online"})
	}
	custom, types := map[string]float64{}, map[string]string{}
	for i := 0; i < 500; i++ {
		k := fmt.Sprintf("m%d", i)
		custom[k], types[k] = 1, "gauge"
	}
	procs[0].Custom, procs[0].CustomTypes = custom, types
	w := common.NewPromWriter()
	WriteMetrics(w, procs, common.SystemSample{}, "dev")
	d, err := common.ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if n := d.Count("pm2go_process_up"); n != maxMetricProcesses {
		t.Fatalf("processes = %d", n)
	}
	apps := 0
	for _, s := range d.Samples {
		if strings.HasPrefix(s.Name, "pm2go_app_") {
			apps++
		}
	}
	if apps != maxCustomPerProc {
		t.Fatalf("custom per process = %d", apps)
	}
	if s, _ := d.Find("pm2go_metrics_dropped_series", nil); s.Value != float64(2000-maxMetricProcesses+500-maxCustomPerProc) {
		t.Fatalf("dropped = %v", s.Value)
	}
}

func TestValidateMetricsListenDaemon(t *testing.T) {
	for _, ok := range []string{"", "127.0.0.1:9110", "[::1]:9110", "localhost:9110", "unix:/tmp/x.sock"} {
		if err := ValidateMetricsListen(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:9110", ":9110", "10.1.2.3:9110", "unix:", "junk"} {
		if ValidateMetricsListen(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestServeMetricsLoopback(t *testing.T) {
	t.Setenv("PMGO_HOME", t.TempDir())
	m := NewManager()
	t.Cleanup(m.StopAll)
	stop, err := m.ServeMetrics("127.0.0.1:0", "dev")
	if err != nil {
		t.Skip("cannot listen:", err)
	}
	stop()
	// serve on a unix socket, which also proves the endpoint answers
	sock := filepath.Join(t.TempDir(), "m.sock")
	stop, err = m.ServeMetrics("unix:"+sock, "dev")
	if err != nil {
		t.Skip("unix sockets unavailable:", err)
	}
	defer stop()
	cl := &http.Client{Transport: &http.Transport{DialContext: unixDialer(sock)}}
	res, err := cl.Get("http://m/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if _, err := common.ParseProm(string(b)); err != nil || !strings.Contains(string(b), "pm2go_daemon_build_info") {
		t.Fatalf("bad document: %v", err)
	}
}

func unixDialer(path string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}
