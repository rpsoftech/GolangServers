package daemon

import (
	"testing"
	"time"
)

type fakeWin struct {
	idle, kernel, user uint64
	total, avail       uint64
	up                 time.Duration
	vols               []winVolume
	nics               []winIface
	byPid              map[int]winProcInfo
	asked              [][]int
}

func (f *fakeWin) cpuTimes() (uint64, uint64, uint64, bool) { return f.idle, f.kernel, f.user, true }
func (f *fakeWin) memory() (uint64, uint64, bool)           { return f.total, f.avail, true }
func (f *fakeWin) uptime() time.Duration                    { return f.up }
func (f *fakeWin) volumes() []winVolume                     { return f.vols }
func (f *fakeWin) ifaces() []winIface                       { return f.nics }
func (f *fakeWin) procs(pids []int) map[int]winProcInfo {
	f.asked = append(f.asked, pids)
	out := map[int]winProcInfo{}
	for _, p := range pids {
		if v, ok := f.byPid[p]; ok {
			out[p] = v
		}
	}
	return out
}

func nearW(a, b float64) bool { d := a - b; return d > -0.01 && d < 0.01 }

func TestWinSystemSample(t *testing.T) {
	f := &fakeWin{total: 16 << 30, avail: 4 << 30, up: 90 * time.Second,
		idle: 1000, kernel: 2000, user: 1000,
		vols: []winVolume{{root: "D:", fs: "NTFS", total: 1000, free: 900}, {root: "C:", fs: "NTFS", total: 200 << 30, free: 50 << 30}},
		nics: []winIface{{name: "Ethernet", rx: 1000, tx: 500, rxErr: 2}, {name: "Loopback", rx: 99, tx: 99, loopback: true}}}
	s := newWinSampler(f)
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }
	s.sysDrv = "C:"
	first := s.sampleSystem()
	if first.CPU != 0 || first.NetRxBps != 0 {
		t.Fatalf("the first sample has no rates: %+v", first)
	}
	if first.MemTotal != 16<<30 || first.MemUsed != 12<<30 || !nearW(first.MemPercent, 75) {
		t.Fatalf("memory = %+v", first)
	}
	if first.DiskTotal != 200<<30 || first.DiskUsed != 150<<30 || !nearW(first.DiskPct, 75) {
		t.Fatalf("disk must be the system drive: %+v", first)
	}
	if len(first.Mounts) != 2 || first.Mounts[0].Path != "C:" || first.Mounts[1].Path != "D:" || first.UptimeS != 90 {
		t.Fatalf("mounts/uptime = %+v", first)
	}
	if first.Load1 != 0 || first.Load5 != 0 || first.Load15 != 0 || first.CPUCount < 1 {
		t.Fatalf("load must stay empty on Windows: %+v", first)
	}
	// 2 s later: kernel +400 (of which idle +300), user +100 -> busy = 1 - 300/500 = 40 percent
	now = now.Add(2 * time.Second)
	f.idle, f.kernel, f.user = 1300, 2400, 1100
	f.nics[0].rx, f.nics[0].tx = 3000, 1500
	f.nics[1].rx = 99999 // loopback never counts
	second := s.sampleSystem()
	if !nearW(second.CPU, 40) {
		t.Fatalf("cpu = %v, want 40", second.CPU)
	}
	if !nearW(second.NetRxBps, 1000) || !nearW(second.NetTxBps, 500) {
		t.Fatalf("net = %v / %v", second.NetRxBps, second.NetTxBps)
	}
	if len(second.Nets) != 1 || second.Nets[0].Name != "Ethernet" || second.Nets[0].RxErrs != 2 {
		t.Fatalf("nets = %+v", second.Nets)
	}
	// counters that go backwards (interface reset) give no negative rate
	now = now.Add(2 * time.Second)
	f.nics[0].rx = 10
	third := s.sampleSystem()
	if third.NetRxBps != 0 || third.Nets[0].RxBps != 0 {
		t.Fatalf("reset counter gave a rate: %+v", third)
	}
}

func TestWinMountFilter(t *testing.T) {
	f := &fakeWin{vols: []winVolume{{root: "C:", total: 10, free: 5}, {root: "D:", total: 10, free: 5}}}
	s := newWinSampler(f)
	s.mounts = MountFilter{Allow: []string{"D:"}}
	if m := s.sampleSystem().Mounts; len(m) != 1 || m[0].Path != "D:" {
		t.Fatalf("allow list = %+v", m)
	}
	s.mounts = MountFilter{Ignore: []string{"D:"}}
	if m := s.sampleSystem().Mounts; len(m) != 1 || m[0].Path != "C:" {
		t.Fatalf("ignore list = %+v", m)
	}
}

func TestWinProcSample(t *testing.T) {
	created := time.Unix(900_000, 0)
	f := &fakeWin{byPid: map[int]winProcInfo{
		10: {cpu100ns: 0, workingSet: 100 << 20, handles: 50, threads: 7, created: created, ioRead: 1000, ioWrite: 0},
	}}
	s := newWinSampler(f)
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }
	u := s.sampleProcs([]int{10, 11})[10]
	if u.rss != 100<<20 || u.fds != 50 || u.threads != 7 || u.cpu != 0 {
		t.Fatalf("first = %+v", u)
	}
	if _, ok := s.sampleProcs([]int{11})[11]; ok {
		t.Fatal("an unreadable or ended pid is left out")
	}
	// 4 s later the process used 2 s of CPU time (20_000_000 x 100 ns) = 50 percent of a core
	now = now.Add(4 * time.Second)
	f.byPid[10] = winProcInfo{cpu100ns: 20_000_000, workingSet: 120 << 20, handles: 60, threads: 9, created: created, ioRead: 5000}
	s.sampleProcs([]int{10}) // pid 10 was dropped from the previous map above: no rate yet
	now = now.Add(4 * time.Second)
	f.byPid[10] = winProcInfo{cpu100ns: 40_000_000, workingSet: 120 << 20, handles: 60, threads: 9, created: created, ioRead: 9000}
	u = s.sampleProcs([]int{10})[10]
	if !nearW(u.cpu, 50) || !nearW(u.ioReadBps, 1000) || u.fds != 60 || u.threads != 9 {
		t.Fatalf("second = %+v", u)
	}
	// the same pid with another creation time is another process: no rate from the old counters
	now = now.Add(4 * time.Second)
	f.byPid[10] = winProcInfo{cpu100ns: 100, created: created.Add(time.Hour)}
	if u = s.sampleProcs([]int{10})[10]; u.cpu != 0 {
		t.Fatalf("pid reuse gave a rate: %+v", u)
	}
	if len(s.sampleProcs(nil)) != 0 || len(s.prevProc) != 0 {
		t.Fatal("no pids, no state")
	}
}

func TestWinProcsAskedOnlyForTracked(t *testing.T) {
	f := &fakeWin{byPid: map[int]winProcInfo{}}
	s := newWinSampler(f)
	s.sampleProcs([]int{3, 4})
	if len(f.asked) != 1 || len(f.asked[0]) != 2 {
		t.Fatalf("asked %v: the provider must only read the tracked pids", f.asked)
	}
}

// A virtual environment's python.exe starts the real Python as a child: the
// app's usage is the sum over its job, and members that are gone do not matter.
func TestWinSampleTreesSumsTheJob(t *testing.T) {
	f := &fakeWin{byPid: map[int]winProcInfo{
		10: {workingSet: 5, threads: 1, handles: 2},
		11: {workingSet: 100, threads: 7, handles: 30},
		20: {workingSet: 9, threads: 3, handles: 4},
	}}
	s := newWinSampler(f)
	members := map[int][]int{10: {10, 11, 12}, 20: nil}
	got := s.sampleTrees([]int{10, 20}, func(root int) []int { return members[root] })
	if len(got) != 2 || got[10].rss != 105 || got[10].threads != 8 || got[10].fds != 32 || got[20].rss != 9 {
		t.Fatalf("%+v", got)
	}
}
