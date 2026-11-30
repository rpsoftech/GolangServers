package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Tests for the host metrics of issue #165 (hostmetrics.go): alert rules on
// mounts and file descriptors with the fake clock of setup(), storage and
// retention, the history API and the Prometheus series.

func (e *env) setHost(server string, mounts []common.MountUsage, procs ...common.ProcessInfo) {
	e.reg.mu.Lock()
	defer e.reg.mu.Unlock()
	e.reg.servers[server] = &ServerState{Name: server, Online: true, LastSeen: time.Now().UnixMilli(),
		Snapshot: &common.Snapshot{System: common.SystemSample{CPUCount: 4, Mounts: mounts}, Processes: procs}}
}

func mount(path string, pct float64) common.MountUsage {
	return common.MountUsage{Path: path, Total: 100 << 30, Used: int64(pct) << 30, Pct: pct}
}

func TestMountAlertFiresAndResolvesPerMount(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "disk", Enabled: true, Level: "warning", Type: TypeSystemMount, Mount: "/data*", Threshold: 90, DurationS: 60, NotifyResolved: true, Chats: []string{"1"}}); err != nil {
		t.Fatal(err)
	}
	e.setHost("s1", []common.MountUsage{mount("/", 99), mount("/data", 95), mount("/data2", 10)})
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].Process != "/data" || a[0].State != "pending" {
		t.Fatalf("only /data matches the glob and is over the threshold, got %+v", a)
	}
	e.advance(61 * time.Second)
	var firing []AlertState
	for _, a := range e.eng.Active() {
		if a.State == "firing" {
			firing = append(firing, a)
		}
	}
	if len(firing) != 1 || firing[0].Process != "/data" {
		t.Fatalf("only /data is over the threshold: %+v", firing)
	}
	msgs := e.tg.wait(t, 1)
	if txt, _ := msgs[0]["text"].(string); !strings.Contains(txt, "/data") || !strings.Contains(txt, "95.0%") {
		t.Fatalf("message %q lacks the mount and its usage", txt)
	}
	e.setHost("s1", []common.MountUsage{mount("/data", 40), mount("/data2", 10)})
	e.advance(time.Second) // starts the recovery timer
	e.advance(11 * time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("alert did not resolve: %+v", a)
	}
	e.tg.wait(t, 2) // the resolved message
}

func TestFDAlertUsesBusiestInstance(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "fds", Enabled: true, Level: "critical", Type: TypeProcFDs, Threshold: 1000, DurationS: 10, Chats: []string{"1"}}); err != nil {
		t.Fatal(err)
	}
	a1 := common.ProcessInfo{Name: "api", Instance: 0, Status: "online", Fds: 600}
	a2 := common.ProcessInfo{Name: "api", Instance: 1, Status: "online", Fds: 600}
	e.setHost("s1", nil, a1, a2)
	e.eng.Evaluate()
	e.advance(20 * time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("600 each is below 1000 for one instance (a sum would be 1200): %+v", a)
	}
	a2.Fds = 1500
	e.setHost("s1", nil, a1, a2)
	e.advance(time.Second)
	e.advance(20 * time.Second)
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" || a[0].Process != "api" {
		t.Fatalf("want api firing, got %+v", a)
	}
	e.setHost("s1", nil, a1)
	e.advance(time.Second)
	e.advance(11 * time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("did not resolve: %+v", a)
	}
}

func TestHostRuleValidation(t *testing.T) {
	bad := []Rule{
		{Name: "x", Level: "info", Type: TypeSystemMount},
		{Name: "x", Level: "info", Type: TypeSystemMount, Threshold: 90, Mount: "/["},
		{Name: "x", Level: "info", Type: TypeProcFDs},
	}
	for i, r := range bad {
		if r.Validate() == nil {
			t.Errorf("rule %d should be invalid", i)
		}
	}
	ok := Rule{Name: "x", Level: "info", Type: TypeSystemMount, Threshold: 90, Mount: "/data/*"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

func hostSnapshot(ts int64, mounts, ifaces int) common.Snapshot {
	s := common.Snapshot{TS: ts, Processes: []common.ProcessInfo{{Name: "api", Status: "online", Fds: 10, Threads: 3, IOReadBps: 5, IOWriteBps: 6}}}
	for i := 0; i < mounts; i++ {
		s.System.Mounts = append(s.System.Mounts, mount("/m"+string(rune('a'+i)), 50))
	}
	for i := 0; i < ifaces; i++ {
		s.System.Nets = append(s.System.Nets, common.NetIface{Name: "eth" + string(rune('a'+i)), RxBps: 1, TxBps: 2, RxErrs: 3})
	}
	return s
}

func hostRowCount(t *testing.T, st *Store, table string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestHostMetricsStoredBoundedAndPruned(t *testing.T) {
	e := setup(t)
	now := time.Now().UnixMilli()
	// A buggy agent sends far more than the caps: the hub stores only the capped rows.
	e.reg.persistMetrics("s1", hostSnapshot(now, 30, 30))
	if m, n := hostRowCount(t, e.store, "mount_metrics"), hostRowCount(t, e.store, "net_metrics"); m != common.MaxMounts || n != common.MaxIfaces {
		t.Fatalf("stored %d mount rows and %d interface rows, want %d and %d", m, n, common.MaxMounts, common.MaxIfaces)
	}
	var fds, thr int
	var ior float64
	if err := e.store.db.QueryRow(`SELECT fds, threads, io_r FROM proc_metrics WHERE server='s1'`).Scan(&fds, &thr, &ior); err != nil || fds != 10 || thr != 3 || ior != 5 {
		t.Fatalf("process columns: %d %d %v %v", fds, thr, ior, err)
	}
	old := hostSnapshot(now-int64(48*time.Hour/time.Millisecond), 2, 2)
	e.reg.persistMetrics("s1", old)
	if hostRowCount(t, e.store, "mount_metrics") != common.MaxMounts+2 {
		t.Fatal("old rows not stored")
	}
	if err := e.store.Prune(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	if m, n := hostRowCount(t, e.store, "mount_metrics"), hostRowCount(t, e.store, "net_metrics"); m != common.MaxMounts || n != common.MaxIfaces {
		t.Fatalf("retention left %d mount rows and %d interface rows", m, n)
	}
}

func TestStoreIntervalSettingControlsStoring(t *testing.T) {
	e := setup(t)
	if e.reg.metricEvery() != 10*time.Second {
		t.Fatalf("default = %v", e.reg.metricEvery())
	}
	if err := e.store.PutSetting(settingHostMetrics, HostMetricsSettings{IntervalS: 30}); err != nil {
		t.Fatal(err)
	}
	e.reg.loadMetricInterval()
	if e.reg.metricEvery() != 30*time.Second {
		t.Fatalf("setting not applied: %v", e.reg.metricEvery())
	}
	if (HostMetricsSettings{IntervalS: 99999}).effective() != time.Hour || (HostMetricsSettings{IntervalS: 1}).effective() != 2*time.Second {
		t.Fatal("effective interval must be clamped")
	}
}

func hostAPI(t *testing.T) (*env, *API) {
	t.Helper()
	e := setup(t)
	return e, &API{store: e.store, reg: e.reg, engine: e.eng}
}

func TestHostMetricsHistoryAndSettingAPI(t *testing.T) {
	e, a := hostAPI(t)
	now := time.Now().UnixMilli()
	e.reg.persistMetrics("s1", hostSnapshot(now-60_000, 2, 1))
	e.reg.persistMetrics("s1", hostSnapshot(now-30_000, 2, 1))

	req := httptest.NewRequest("GET", "/api/servers/s1/host-metrics?range=1h", nil)
	req.SetPathValue("name", "s1")
	rec := httptest.NewRecorder()
	a.hostMetrics(rec, req)
	var got struct {
		Mounts map[string][]mountPt `json:"mounts"`
		Nets   map[string][]netPt   `json:"nets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Mounts) != 2 || len(got.Nets) != 1 {
		t.Fatalf("history = %s (%v)", rec.Body.String(), err)
	}
	if p := got.Mounts["/ma"]; len(p) == 0 || p[0].Pct != 50 {
		t.Fatalf("mount points = %+v", p)
	}

	req = httptest.NewRequest("GET", "/api/servers/s1/host-metrics?range=1h&proc=api", nil)
	req.SetPathValue("name", "s1")
	rec = httptest.NewRecorder()
	a.hostMetrics(rec, req)
	var pr struct {
		Procs map[string][]procHostPt `json:"procs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pr); err != nil || len(pr.Procs["api"]) == 0 || pr.Procs["api"][0].Fds != 10 {
		t.Fatalf("process history = %s (%v)", rec.Body.String(), err)
	}

	put := func(body string) int {
		rq := httptest.NewRequest("PUT", "/api/settings/host-metrics", strings.NewReader(body))
		rq.Header.Set("Content-Type", "application/json")
		rc := httptest.NewRecorder()
		a.putHostMetricsSetting(rc, rq)
		return rc.Code
	}
	if c := put(`{"interval_s":1}`); c != http.StatusBadRequest {
		t.Fatalf("interval 1 accepted: %d", c)
	}
	if c := put(`{"interval_s":45}`); c != http.StatusOK || e.reg.metricEvery() != 45*time.Second {
		t.Fatalf("put 45: %d, interval %v", c, e.reg.metricEvery())
	}
	if v := a.hostMetricsView(); v.IntervalS != 45 || v.Effective != 45 {
		t.Fatalf("view = %+v", v)
	}
}

func TestHubPrometheusHostSeries(t *testing.T) {
	st := ServerState{Name: "s1", Online: true, Snapshot: &common.Snapshot{
		System:    common.SystemSample{Mounts: []common.MountUsage{mount("/data", 91)}, Nets: []common.NetIface{{Name: "eth0", RxBps: 7, RxErrs: 2, TxErrs: 3}}},
		Processes: []common.ProcessInfo{{Name: "api", Fds: 5}, {Name: "api", Instance: 1, Fds: 9}}}}
	w := common.NewPromWriter()
	writeHostMetrics(w, []ServerState{st})
	d, err := common.ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatalf("%v\n%s", err, w.Bytes())
	}
	for _, c := range []struct {
		n string
		l map[string]string
		v float64
	}{
		{"pm2go_server_mount_used_percent", map[string]string{"server": "s1", "mount": "/data"}, 91},
		{"pm2go_server_net_receive_bytes_per_second", map[string]string{"interface": "eth0"}, 7},
		{"pm2go_server_net_errors_total", map[string]string{"direction": "transmit"}, 3},
		{"pm2go_process_open_fds_max", map[string]string{"process": "api"}, 9},
	} {
		if s, ok := d.Find(c.n, c.l); !ok || s.Value != c.v {
			t.Errorf("%s%v = %v (found %v), want %v", c.n, c.l, s.Value, ok, c.v)
		}
	}
}
