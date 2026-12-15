package daemon

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Fixture tests for the host metrics of issue #165 (hostmetrics_proc.go). They
// run on every OS against a fake /proc tree and a fake clock.

func fakeStatfs(sizes map[string][2]int64) func(string) (int64, int64, bool) {
	return func(p string) (int64, int64, bool) {
		v, ok := sizes[p]
		return v[0], v[1], ok
	}
}

func mountsFile(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func TestMountsDefaultIgnoreAndAllowList(t *testing.T) {
	fp := newFakeProc(t)
	fp.write("mounts", mountsFile(
		"/dev/sda1 / ext4 rw 0 0",
		"proc /proc proc rw 0 0",
		"sysfs /sys sysfs rw 0 0",
		"tmpfs /run tmpfs rw 0 0",
		"overlay /var/lib/docker/overlay2/x/merged overlay rw 0 0",
		"/dev/sdb1 /data ext4 rw 0 0",
		"/dev/sdc1 /mnt/my\\040disk xfs rw 0 0",
		"/dev/sda1 /bind ext4 rw 0 0", // bind mount of the root device
		"tmpfs /dev/shm tmpfs rw 0 0",
		"server:/export /mnt/nfs nfs4 rw 0 0",
		"/dev/loop3 /snap/core/1 squashfs ro 0 0",
	))
	sizes := map[string][2]int64{"/": {1000, 500}, "/data": {2000, 1900}, "/mnt/my disk": {100, 10}, "/mnt/nfs": {400, 100}}
	s, _ := newFixtureSampler(fp.root)
	s.statfs = fakeStatfs(sizes)

	got := s.sampleMounts()
	var paths []string
	for _, m := range got {
		paths = append(paths, m.Path)
	}
	if want := "/ /data /mnt/my disk /mnt/nfs"; strings.Join(paths, " ") != want {
		t.Fatalf("default mounts = %q, want %q", strings.Join(paths, " "), want)
	}
	if m := got[1]; m.Pct != 95 || m.Total != 2000 || m.Used != 1900 || m.Device != "/dev/sdb1" || m.FS != "ext4" {
		t.Fatalf("data mount = %+v", m)
	}

	s.mounts = MountFilter{Ignore: []string{"/mnt/*"}}
	if got := s.sampleMounts(); len(got) != 2 || got[1].Path != "/data" {
		t.Fatalf("ignore list not applied: %+v", got)
	}

	s.mounts = MountFilter{Allow: []string{"/data", "/dev/shm"}}
	s.statfs = fakeStatfs(map[string][2]int64{"/data": {2000, 1900}, "/dev/shm": {10, 1}})
	got = s.sampleMounts()
	if len(got) != 2 || got[0].Path != "/data" || got[1].Path != "/dev/shm" {
		t.Fatalf("allow list must override the built-in ignore list: %+v", got)
	}
}

func TestMountsSkipUnreadableAndEmptyAndCap(t *testing.T) {
	fp := newFakeProc(t)
	var lines []string
	sizes := map[string][2]int64{}
	for i := 0; i < 40; i++ {
		lines = append(lines, fmt.Sprintf("/dev/sd%02d /m%02d ext4 rw 0 0", i, i))
		sizes[fmt.Sprintf("/m%02d", i)] = [2]int64{100, 50}
	}
	lines = append(lines, "/dev/zero /zero ext4 rw 0 0", "/dev/gone /gone ext4 rw 0 0")
	sizes["/zero"] = [2]int64{0, 0}
	fp.write("mounts", mountsFile(lines...))
	s, _ := newFixtureSampler(fp.root)
	s.statfs = fakeStatfs(sizes)
	got := s.sampleMounts()
	if len(got) != common.MaxMounts {
		t.Fatalf("got %d mounts, want the cap %d", len(got), common.MaxMounts)
	}
	for _, m := range got {
		if m.Path == "/zero" || m.Path == "/gone" {
			t.Fatalf("mount without a size reported: %+v", m)
		}
	}
	s.statfs = nil
	if s.sampleMounts() != nil {
		t.Fatal("no statfs must give no mounts")
	}
	empty, _ := newFixtureSampler(t.TempDir())
	empty.statfs = fakeStatfs(sizes)
	if empty.sampleMounts() != nil {
		t.Fatal("missing mounts file must give no mounts")
	}
}

func netDev(rows ...string) string {
	return "Inter-|   Receive |  Transmit\n face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed\n" + strings.Join(rows, "\n") + "\n"
}

func netRow(name string, rx, rxErr, tx, txErr uint64) string {
	return fmt.Sprintf("%6s: %d 10 %d 0 0 0 0 0 %d 10 %d 0 0 0 0 0", name, rx, rxErr, tx, txErr)
}

func TestNetPerInterfaceRatesErrorsAndIgnore(t *testing.T) {
	fp := newFakeProc(t)
	fp.cpu(100, 100)
	fp.write("net/dev", netDev(netRow("lo", 5, 0, 5, 0), netRow("eth0", 1000, 1, 2000, 2), netRow("veth12ab", 9, 0, 9, 0), netRow("docker0", 9, 0, 9, 0), netRow("wlan0", 50, 0, 60, 0)))
	s, clk := newFixtureSampler(fp.root)

	first := s.sampleSystem()
	if len(first.Nets) != 2 || first.Nets[0].Name != "eth0" || first.Nets[1].Name != "wlan0" {
		t.Fatalf("interfaces = %+v", first.Nets)
	}
	if first.Nets[0].RxBps != 0 || first.Nets[0].RxErrs != 1 || first.Nets[0].TxErrs != 2 {
		t.Fatalf("first sample must have no rate but the error counters: %+v", first.Nets[0])
	}

	clk.advance(10 * time.Second)
	fp.write("net/dev", netDev(netRow("lo", 5, 0, 5, 0), netRow("eth0", 3000, 4, 2500, 2), netRow("wlan0", 40, 0, 160, 0)))
	second := s.sampleSystem()
	e := second.Nets[0]
	if !near(e.RxBps, 200) || !near(e.TxBps, 50) || e.RxErrs != 4 {
		t.Fatalf("eth0 = %+v, want 200 rx and 50 tx bytes/s", e)
	}
	if w := second.Nets[1]; w.RxBps != 0 || w.TxBps != 0 {
		t.Fatalf("an interface whose counter went down (reset) must give rate 0, not a negative number: %+v", w)
	}
}

func TestNetInterfaceCap(t *testing.T) {
	fp := newFakeProc(t)
	var rows []string
	for i := 0; i < 50; i++ {
		rows = append(rows, netRow(fmt.Sprintf("en%02d", i), 1, 0, 1, 0))
	}
	fp.write("net/dev", netDev(rows...))
	s, _ := newFixtureSampler(fp.root)
	if n := len(s.sampleSystem().Nets); n != common.MaxIfaces {
		t.Fatalf("got %d interfaces, want the cap %d", n, common.MaxIfaces)
	}
}

// procFull writes stat, statm, fd entries and (optionally) io of one process.
func (f *fakeProc) procFull(pid, pgrp, threads, fds int, readB, writeB int64, withIO bool) {
	f.write(fmt.Sprintf("%d/stat", pid), fmt.Sprintf("%d (app) S 1 %d %d 0 -1 4194304 0 0 0 0 10 10 0 0 20 0 %d 0 1000 1000 10 0\n", pid, pgrp, pgrp, threads))
	f.write(fmt.Sprintf("%d/statm", pid), "10 5 0 0 0 0 0\n")
	for i := 0; i < fds; i++ {
		f.write(fmt.Sprintf("%d/fd/%d", pid, i), "")
	}
	if withIO {
		f.write(fmt.Sprintf("%d/io", pid), fmt.Sprintf("rchar: 1\nwchar: 2\nsyscr: 3\nsyscw: 4\nread_bytes: %d\nwrite_bytes: %d\ncancelled_write_bytes: 0\n", readB, writeB))
	}
}

func TestProcessFdsThreadsAndIO(t *testing.T) {
	fp := newFakeProc(t)
	fp.procFull(100, 100, 4, 7, 1000, 4000, true) // group leader
	fp.procFull(101, 100, 2, 3, 500, 1000, true)  // child in the same group
	fp.procFull(200, 200, 9, 20, 0, 0, false)     // other group, io not readable
	fp.procFull(300, 300, 1, 1, 77, 77, true)     // not tracked
	s, clk := newFixtureSampler(fp.root)

	u := s.sampleProcs([]int{100, 200})
	if g := u[100]; g.threads != 6 || g.fds != 10 || g.ioRead != 1500 || g.ioWrite != 5000 || g.ioReadBps != 0 {
		t.Fatalf("group 100 = %+v", g)
	}
	if g := u[200]; g.threads != 9 || g.fds != 20 || g.ioRead != 0 || g.ioWrite != 0 {
		t.Fatalf("group 200 (no io file) = %+v", g)
	}
	clk.advance(5 * time.Second)
	fp.procFull(100, 100, 4, 8, 3000, 4000, true)
	u = s.sampleProcs([]int{100, 200})
	if g := u[100]; !near(g.ioReadBps, (3500.0-1500.0)/5) || g.ioWriteBps != 0 || g.fds != 11 {
		t.Fatalf("rates after 5 s = %+v", g)
	}
}

func TestProcessIORateIgnoresShrinkingSum(t *testing.T) {
	fp := newFakeProc(t)
	fp.procFull(100, 100, 1, 1, 1000, 1000, true)
	fp.procFull(101, 100, 1, 1, 1000, 1000, true)
	s, clk := newFixtureSampler(fp.root)
	s.sampleProcs([]int{100})
	clk.advance(time.Second)
	fp.write("101/stat", "") // child gone: its counters leave the group sum
	fp.write("101/io", "")
	u := s.sampleProcs([]int{100})
	if u[100].ioReadBps != 0 {
		t.Fatalf("rate with a shrinking sum must be 0, got %v", u[100].ioReadBps)
	}
}

func TestHostMetricsSizeBounded(t *testing.T) {
	fp := newFakeProc(t)
	var lines, rows []string
	sizes := map[string][2]int64{}
	long := strings.Repeat("d", 100)
	for i := 0; i < 200; i++ {
		p := fmt.Sprintf("/%s%03d", long, i)
		lines = append(lines, fmt.Sprintf("/dev/x%03d %s ext4 rw 0 0", i, p))
		sizes[p] = [2]int64{1 << 40, 1 << 39}
		rows = append(rows, netRow(fmt.Sprintf("eth%03d", i), 1<<40, 1<<20, 1<<40, 1<<20))
	}
	fp.write("mounts", mountsFile(lines...))
	fp.write("net/dev", netDev(rows...))
	s, _ := newFixtureSampler(fp.root)
	s.statfs = fakeStatfs(sizes)
	sy := s.sampleSystem()
	if len(sy.Mounts) != common.MaxMounts || len(sy.Nets) != common.MaxIfaces {
		t.Fatalf("lists not capped: %d mounts, %d nets", len(sy.Mounts), len(sy.Nets))
	}
	b, _ := json.Marshal(sy)
	if len(b) > 6000 {
		t.Fatalf("system sample is %d bytes, want at most 6000", len(b))
	}
	p := common.ProcessInfo{Fds: 1 << 20, Threads: 1 << 20, IOReadBps: 1e12, IOWriteBps: 1e12, IOReadB: 1 << 60, IOWriteB: 1 << 60}
	base, _ := json.Marshal(common.ProcessInfo{})
	ext, _ := json.Marshal(p)
	if d := len(ext) - len(base); d > 170 {
		t.Fatalf("per process addition is %d bytes, want at most 170", d)
	}
}

func TestSampleIntervalAndLists(t *testing.T) {
	cases := map[time.Duration]time.Duration{0: 2 * time.Second, -1: 2 * time.Second, time.Millisecond: time.Second,
		5 * time.Second: 5 * time.Second, time.Hour: time.Minute}
	for in, want := range cases {
		if got := ClampSampleInterval(in); got != want {
			t.Errorf("ClampSampleInterval(%v) = %v, want %v", in, got, want)
		}
	}
	if got := SplitList(" /, /data ,,"); len(got) != 2 || got[1] != "/data" {
		t.Fatalf("SplitList = %q", got)
	}
	if ValidateMountGlobs([]string{"/mnt/["}) == nil || ValidateMountGlobs([]string{"/mnt/*"}) != nil {
		t.Fatal("glob validation")
	}
}

func TestStubsReportNoMountsOffLinux(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
		t.Skip("the Linux and Windows samplers read the real system")
	}
	sy := NewSampler().SampleSystem()
	if len(sy.Mounts) != 0 || len(sy.Nets) != 0 {
		t.Fatalf("stub reported %+v", sy)
	}
}

func TestWriteMetricsHostExtra(t *testing.T) {
	procs := []common.ProcessInfo{{Name: "api", Instance: 1, Status: "online", Fds: 12, Threads: 5, IOReadB: 10, IOWriteB: 20}}
	sys := common.SystemSample{Mounts: []common.MountUsage{{Path: "/data", Total: 100, Used: 90, Pct: 90}},
		Nets: []common.NetIface{{Name: "eth0", RxBps: 3, TxBps: 4, RxErrs: 5, TxErrs: 6}}}
	w := common.NewPromWriter()
	WriteMetrics(w, procs, sys, "1")
	d, err := common.ParseProm(string(w.Bytes()))
	if err != nil {
		t.Fatalf("%v\n%s", err, w.Bytes())
	}
	checks := []struct {
		name   string
		labels map[string]string
		v      float64
	}{
		{"pm2go_host_mount_used_percent", map[string]string{"mount": "/data"}, 90},
		{"pm2go_host_net_receive_errors_total", map[string]string{"interface": "eth0"}, 5},
		{"pm2go_host_net_transmit_bytes_per_second", map[string]string{"interface": "eth0"}, 4},
		{"pm2go_process_open_fds", map[string]string{"process": "api"}, 12},
		{"pm2go_process_threads", map[string]string{"process": "api"}, 5},
		{"pm2go_process_io_write_bytes_total", map[string]string{"process": "api"}, 20},
	}
	for _, c := range checks {
		if s, ok := d.Find(c.name, c.labels); !ok || s.Value != c.v {
			t.Errorf("%s%v = %v (found %v), want %v", c.name, c.labels, s.Value, ok, c.v)
		}
	}
}
