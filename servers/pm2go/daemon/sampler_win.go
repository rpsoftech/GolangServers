package daemon

import (
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// The Windows sampler's maths and bookkeeping (issue #225). It has no build tag
// and no OS calls: it works on a winProvider, so the unit tests run on every
// OS with a fake provider. sampler_windows.go wires it to the real Win32 calls
// (winapi_windows.go). See docs/knowledge-base/pm2go-windows.md.

// winVolume is one fixed volume. root is the drive without a backslash ("C:").
type winVolume struct {
	root, fs    string
	total, free uint64
}

// winIface holds the cumulative counters of one network interface.
type winIface struct {
	name         string
	rx, tx       uint64
	rxErr, txErr uint64
	loopback     bool
}

// winProcInfo is what is read for one tracked process.
type winProcInfo struct {
	cpu100ns   uint64 // kernel plus user time in 100 ns units
	workingSet int64
	handles    int
	threads    int
	created    time.Time
	ioRead     int64 // cumulative bytes
	ioWrite    int64
}

// winProvider is the OS access of the sampler.
type winProvider interface {
	// cpuTimes returns the system times in 100 ns units; kernel includes idle.
	cpuTimes() (idle, kernel, user uint64, ok bool)
	memory() (total, avail uint64, ok bool)
	uptime() time.Duration
	volumes() []winVolume
	ifaces() []winIface
	// procs reads only the given pids; a pid that is gone or unreadable is left out.
	procs(pids []int) map[int]winProcInfo
}

type winSampler struct {
	p      winProvider
	now    func() time.Time
	mounts MountFilter
	sysDrv string // system drive ("C:"), reported as the single disk number

	prevCPU    [3]uint64 // idle, kernel, user
	hasCPU     bool
	prevAt     time.Time
	prevIfaces map[string]winIface
	prevProc   map[int]winProcInfo
	prevProcAt time.Time
}

func newWinSampler(p winProvider) *winSampler {
	drv := os.Getenv("SystemDrive")
	if drv == "" {
		drv = "C:"
	}
	return &winSampler{p: p, now: time.Now, sysDrv: strings.ToUpper(drv), prevIfaces: map[string]winIface{}, prevProc: map[int]winProcInfo{}}
}

// sampleSystem returns the host numbers. Load averages do not exist on
// Windows and stay zero.
func (s *winSampler) sampleSystem() common.SystemSample {
	out := common.SystemSample{CPUCount: runtime.NumCPU()}
	now := s.now()
	if idle, kernel, user, ok := s.p.cpuTimes(); ok {
		if s.hasCPU {
			dIdle, dTotal := delta(idle, s.prevCPU[0]), delta(kernel, s.prevCPU[1])+delta(user, s.prevCPU[2])
			if dTotal > 0 {
				out.CPU = clampPct((1 - float64(dIdle)/float64(dTotal)) * 100)
			}
		}
		s.prevCPU, s.hasCPU = [3]uint64{idle, kernel, user}, true
	}
	if total, avail, ok := s.p.memory(); ok && total > 0 {
		if avail > total {
			avail = total
		}
		out.MemTotal, out.MemUsed = int64(total), int64(total-avail)
		out.MemPercent = float64(out.MemUsed) / float64(total) * 100
	}
	out.UptimeS = int64(s.p.uptime().Seconds())

	vols := s.p.volumes()
	sort.Slice(vols, func(i, j int) bool { return vols[i].root < vols[j].root })
	sys := -1
	for i, v := range vols {
		if strings.EqualFold(v.root, s.sysDrv) {
			sys = i
		}
	}
	if sys < 0 && len(vols) > 0 {
		sys = 0
	}
	if sys >= 0 && vols[sys].total > 0 {
		v := vols[sys]
		out.DiskTotal, out.DiskUsed = int64(v.total), int64(v.total-min(v.free, v.total))
		out.DiskPct = float64(out.DiskUsed) / float64(out.DiskTotal) * 100
	}
	for _, v := range vols {
		if len(out.Mounts) >= common.MaxMounts {
			break
		}
		if v.total == 0 || !s.mounts.selected(mountEntry{device: v.root, path: v.root, fs: v.fs}) {
			continue
		}
		used := int64(v.total - min(v.free, v.total))
		out.Mounts = append(out.Mounts, common.MountUsage{Path: v.root, Device: v.root, FS: v.fs,
			Total: int64(v.total), Used: used, Pct: float64(used) / float64(v.total) * 100})
	}

	dt := 0.0
	if !s.prevAt.IsZero() {
		dt = now.Sub(s.prevAt).Seconds()
	}
	cur := map[string]winIface{}
	var names []string
	for _, f := range s.p.ifaces() {
		if _, dup := cur[f.name]; dup {
			continue
		}
		cur[f.name] = f
		names = append(names, f.name)
	}
	sort.Strings(names)
	for _, n := range names {
		f := cur[n]
		if f.loopback {
			continue
		}
		var rxBps, txBps float64
		if prev, ok := s.prevIfaces[n]; ok && dt > 0 && f.rx >= prev.rx && f.tx >= prev.tx {
			rxBps, txBps = float64(f.rx-prev.rx)/dt, float64(f.tx-prev.tx)/dt
		}
		out.NetRxBps += rxBps
		out.NetTxBps += txBps
		if len(out.Nets) < common.MaxIfaces {
			out.Nets = append(out.Nets, common.NetIface{Name: n, RxBps: rxBps, TxBps: txBps, RxErrs: int64(f.rxErr), TxErrs: int64(f.txErr)})
		}
	}
	s.prevIfaces, s.prevAt = cur, now
	return out
}

// sampleProcs returns the usage of the given pids. CPU is in percent of one
// core, like on Linux. A pid with no previous sample reports 0 CPU once.
func (s *winSampler) sampleProcs(pids []int) map[int]procUsage {
	out := map[int]procUsage{}
	if len(pids) == 0 {
		s.prevProc = map[int]winProcInfo{}
		return out
	}
	now := s.now()
	dt := now.Sub(s.prevProcAt).Seconds()
	cur := s.p.procs(pids)
	for pid, c := range cur {
		u := procUsage{rss: c.workingSet, fds: c.handles, threads: c.threads, ioRead: c.ioRead, ioWrite: c.ioWrite}
		if prev, ok := s.prevProc[pid]; ok && dt > 0 && prev.created.Equal(c.created) {
			if c.cpu100ns >= prev.cpu100ns {
				u.cpu = float64(c.cpu100ns-prev.cpu100ns) / 1e7 / dt * 100
			}
			if c.ioRead >= prev.ioRead && c.ioWrite >= prev.ioWrite {
				u.ioReadBps = float64(c.ioRead-prev.ioRead) / dt
				u.ioWriteBps = float64(c.ioWrite-prev.ioWrite) / dt
			}
		}
		out[pid] = u
	}
	s.prevProc, s.prevProcAt = cur, now
	return out
}

// sampleTrees is sampleProcs summed over the members of each root. members
// may leave the root out or return nothing; the root itself always counts.
func (s *winSampler) sampleTrees(roots []int, members func(root int) []int) map[int]procUsage {
	rootOf := map[int]int{}
	var all []int
	add := func(pid, root int) {
		if _, taken := rootOf[pid]; !taken {
			rootOf[pid] = root
			all = append(all, pid)
		}
	}
	for _, r := range roots {
		add(r, r)
	}
	for _, r := range roots {
		for _, pid := range members(r) {
			add(pid, r)
		}
	}
	out := map[int]procUsage{}
	for pid, u := range s.sampleProcs(all) {
		t := out[rootOf[pid]]
		t.cpu += u.cpu
		t.rss += u.rss
		t.fds += u.fds
		t.threads += u.threads
		t.ioRead += u.ioRead
		t.ioWrite += u.ioWrite
		t.ioReadBps += u.ioReadBps
		t.ioWriteBps += u.ioWriteBps
		out[rootOf[pid]] = t
	}
	return out
}

func delta(cur, prev uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}

func clampPct(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 100:
		return 100
	}
	return v
}
