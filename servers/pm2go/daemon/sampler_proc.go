package daemon

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// This file holds the /proc parsing and the CPU, memory and network maths of
// the Linux sampler. It has no build tag and no OS calls other than reading
// files below an injectable root, so tests run it on every OS against fixture
// trees (testdata/proc). sampler_linux.go wires it to the real /proc and adds
// the disk numbers (Statfs).

const clkTck = 100.0 // USER_HZ is 100 on every Linux the project targets

// procUsage is the per-process-group usage the monitor caches in each Proc.
type procUsage struct {
	cpu float64
	rss int64
	// Added by issue #165 (hostmetrics_proc.go), summed over the process group; 0 = not available.
	fds, threads          int
	ioRead, ioWrite       int64 // cumulative bytes
	ioReadBps, ioWriteBps float64
}

type cpuTimes struct{ idle, total float64 }
type netCounters struct{ rx, tx uint64 }

// procSampler computes per-process-group CPU and memory from a /proc tree.
// State is kept between calls to turn tick counters into percentages.
type procSampler struct {
	root     string           // "/proc" in production
	pageSize int64            // bytes per page, for statm
	now      func() time.Time // fake clock in tests

	prevTicks map[int]float64 // pgrp -> total ticks
	prevAt    time.Time
	prevCPU   cpuTimes
	prevNet   netCounters
	prevNetAt time.Time

	// host metrics (hostmetrics_proc.go)
	mounts     MountFilter
	statfs     func(path string) (total, used int64, ok bool) // nil = no mount numbers
	prevIfaces map[string]ifaceCounters
	prevIO     map[int][2]int64 // pgrp -> read, write bytes

	byPID bool // key the numbers by pid instead of process group (monitor-only entries, see monitoronly.go)
}

func newProcSampler(root string) *procSampler {
	return &procSampler{root: root, pageSize: int64(os.Getpagesize()), now: time.Now, prevTicks: map[int]float64{}, prevIO: map[int][2]int64{}}
}

type procStat struct {
	pgrp    int
	ticks   float64
	rss     int64
	threads int
}

// readProcStat parses <root>/<pid>/stat and statm. The command name in stat is
// in parentheses and may itself contain spaces and parentheses, so the fields
// are counted from the last ')'.
func (s *procSampler) readProcStat(pid string) (procStat, bool) {
	b, err := os.ReadFile(filepath.Join(s.root, pid, "stat"))
	if err != nil {
		return procStat{}, false
	}
	str := string(b)
	i := strings.LastIndexByte(str, ')')
	if i < 0 || i+2 >= len(str) {
		return procStat{}, false
	}
	f := strings.Fields(str[i+2:]) // starts at field 3 (state)
	if len(f) < 15 {
		return procStat{}, false
	}
	pgrp, _ := strconv.Atoi(f[2])
	ut, _ := strconv.ParseFloat(f[11], 64)
	st, _ := strconv.ParseFloat(f[12], 64)
	var rss int64
	if sm, err := os.ReadFile(filepath.Join(s.root, pid, "statm")); err == nil {
		ff := strings.Fields(string(sm))
		if len(ff) >= 2 {
			pages, _ := strconv.ParseInt(ff[1], 10, 64)
			rss = pages * s.pageSize
		}
	}
	threads := 0
	if len(f) > 17 { // field 20, num_threads
		threads, _ = strconv.Atoi(f[17])
	}
	return procStat{pgrp: pgrp, ticks: ut + st, rss: rss, threads: threads}, true
}

// sampleProcs returns usage per tracked leader pid (sum over its process group).
func (s *procSampler) sampleProcs(pids []int) map[int]procUsage {
	out := map[int]procUsage{}
	if len(pids) == 0 {
		s.prevTicks = map[int]float64{}
		s.prevIO = map[int][2]int64{}
		return out
	}
	want := map[int]bool{}
	for _, p := range pids {
		want[p] = true
	}
	ticks := map[int]float64{}
	rss := map[int]int64{}
	extra := map[int]*procUsage{} // fds, threads and IO per group (#165)
	ents, _ := os.ReadDir(s.root)
	for _, e := range ents {
		if n := e.Name(); n == "" || n[0] < '0' || n[0] > '9' {
			continue // not a pid directory
		}
		ps, ok := s.readProcStat(e.Name())
		if ok && s.byPID {
			ps.pgrp, _ = strconv.Atoi(e.Name())
		}
		if !ok || !want[ps.pgrp] {
			continue
		}
		ticks[ps.pgrp] += ps.ticks
		rss[ps.pgrp] += ps.rss
		x := extra[ps.pgrp]
		if x == nil {
			x = &procUsage{}
			extra[ps.pgrp] = x
		}
		x.threads += ps.threads
		x.fds += s.readFds(e.Name())
		if r, w, ok := s.readIO(e.Name()); ok {
			x.ioRead += r
			x.ioWrite += w
		}
	}
	now := s.now()
	dt := now.Sub(s.prevAt).Seconds()
	for _, p := range pids {
		u := procUsage{rss: rss[p]}
		if x := extra[p]; x != nil {
			u.fds, u.threads, u.ioRead, u.ioWrite = x.fds, x.threads, x.ioRead, x.ioWrite
			if prev, ok := s.prevIO[p]; ok && dt > 0 && u.ioRead >= prev[0] && u.ioWrite >= prev[1] {
				u.ioReadBps = float64(u.ioRead-prev[0]) / dt
				u.ioWriteBps = float64(u.ioWrite-prev[1]) / dt
			}
		}
		if prev, ok := s.prevTicks[p]; ok && dt > 0 && ticks[p] >= prev {
			u.cpu = (ticks[p] - prev) / clkTck / dt * 100
		}
		out[p] = u
	}
	s.prevTicks, s.prevAt = ticks, now
	s.prevIO = map[int][2]int64{}
	for p, x := range extra {
		s.prevIO[p] = [2]int64{x.ioRead, x.ioWrite}
	}
	return out
}

// readCPUTimes parses the aggregate "cpu" line of <root>/stat.
func (s *procSampler) readCPUTimes() (cpuTimes, bool) {
	f, err := os.Open(filepath.Join(s.root, "stat"))
	if err != nil {
		return cpuTimes{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return cpuTimes{}, false
	}
	fs := strings.Fields(sc.Text())
	if len(fs) < 5 || fs[0] != "cpu" {
		return cpuTimes{}, false
	}
	var total, idle float64
	for i, v := range fs[1:] {
		n, _ := strconv.ParseFloat(v, 64)
		if i < 8 { // user..steal; guest fields are already inside user
			total += n
		}
		if i == 3 || i == 4 { // idle + iowait
			idle += n
		}
	}
	return cpuTimes{idle: idle, total: total}, true
}

// readNet sums rx and tx bytes of every interface except lo.
func (s *procSampler) readNet() netCounters {
	var c netCounters
	f, err := os.Open(filepath.Join(s.root, "net", "dev"))
	if err != nil {
		return c
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		i := strings.IndexByte(line, ':')
		if i < 0 {
			continue
		}
		if strings.TrimSpace(line[:i]) == "lo" {
			continue
		}
		fs := strings.Fields(line[i+1:])
		if len(fs) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(fs[0], 10, 64)
		tx, _ := strconv.ParseUint(fs[8], 10, 64)
		c.rx += rx
		c.tx += tx
	}
	return c
}

// sampleSystem returns everything except the disk numbers (those need Statfs,
// which is OS specific and stays in sampler_linux.go).
func (s *procSampler) sampleSystem() common.SystemSample {
	var out common.SystemSample
	out.CPUCount = runtime.NumCPU()
	if t, ok := s.readCPUTimes(); ok {
		if s.prevCPU.total > 0 && t.total > s.prevCPU.total {
			out.CPU = (1 - (t.idle-s.prevCPU.idle)/(t.total-s.prevCPU.total)) * 100
		}
		s.prevCPU = t
	}
	if b, err := os.ReadFile(filepath.Join(s.root, "meminfo")); err == nil {
		var total, avail int64
		for _, l := range strings.Split(string(b), "\n") {
			fs := strings.Fields(l)
			if len(fs) < 2 {
				continue
			}
			kb, _ := strconv.ParseInt(fs[1], 10, 64)
			switch fs[0] {
			case "MemTotal:":
				total = kb * 1024
			case "MemAvailable:":
				avail = kb * 1024
			}
		}
		out.MemTotal, out.MemUsed = total, total-avail
		if total > 0 {
			out.MemPercent = float64(out.MemUsed) / float64(total) * 100
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.root, "loadavg")); err == nil {
		fs := strings.Fields(string(b))
		if len(fs) >= 3 {
			out.Load1, _ = strconv.ParseFloat(fs[0], 64)
			out.Load5, _ = strconv.ParseFloat(fs[1], 64)
			out.Load15, _ = strconv.ParseFloat(fs[2], 64)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.root, "uptime")); err == nil {
		fs := strings.Fields(string(b))
		if len(fs) > 0 {
			up, _ := strconv.ParseFloat(fs[0], 64)
			out.UptimeS = int64(up)
		}
	}
	n := s.readNet()
	now := s.now()
	if !s.prevNetAt.IsZero() {
		dt := now.Sub(s.prevNetAt).Seconds()
		if dt > 0 && n.rx >= s.prevNet.rx && n.tx >= s.prevNet.tx {
			out.NetRxBps = float64(n.rx-s.prevNet.rx) / dt
			out.NetTxBps = float64(n.tx-s.prevNet.tx) / dt
		}
	}
	cur := s.readIfaces()
	dt := 0.0
	if !s.prevNetAt.IsZero() {
		dt = now.Sub(s.prevNetAt).Seconds()
	}
	out.Nets = s.sampleIfaces(cur, dt)
	s.prevIfaces = cur
	out.Mounts = s.sampleMounts()
	s.prevNet, s.prevNetAt = n, now
	return out
}
