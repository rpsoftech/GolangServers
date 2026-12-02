package daemon

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Tests for the /proc parsing and maths in sampler_proc.go. They run on every
// OS: the sampler reads fixture trees (testdata/proc, or a tree built in a
// temp dir) through an injectable root and a fake clock. See
// docs/knowledge-base/pm2go-testing.md.

const testPage = 4096

type stepClock struct{ t time.Time }

func (c *stepClock) now() time.Time          { return c.t }
func (c *stepClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newFixtureSampler(root string) (*procSampler, *stepClock) {
	clk := &stepClock{t: time.Unix(1_700_000_000, 0)}
	s := newProcSampler(root)
	s.pageSize = testPage
	s.now = clk.now
	return s, clk
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// ---- tree builder for samples that change over time ----

type fakeProc struct {
	t    *testing.T
	root string
}

func newFakeProc(t *testing.T) *fakeProc { return &fakeProc{t: t, root: t.TempDir()} }

func (f *fakeProc) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// statLine renders /proc/<pid>/stat with the given command name, state, group and CPU ticks.
func statLine(pid int, comm, state string, pgrp int, utime, stime uint64) string {
	return fmt.Sprintf("%d (%s) %s 1 %d %d 0 -1 4194304 0 0 0 0 %d %d 0 0 20 0 1 0 1000 1000 10 0\n",
		pid, comm, state, pgrp, pgrp, utime, stime)
}

func (f *fakeProc) proc(pid int, comm, state string, pgrp int, utime, stime uint64, pages int) {
	f.write(fmt.Sprintf("%d/stat", pid), statLine(pid, comm, state, pgrp, utime, stime))
	f.write(fmt.Sprintf("%d/statm", pid), fmt.Sprintf("%d %d 0 0 0 0 0\n", pages*2, pages))
}

func (f *fakeProc) cpu(user, idle uint64) {
	f.write("stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0 0 0\n", user, idle))
}

func (f *fakeProc) net(rx, tx uint64) {
	f.write("net/dev", fmt.Sprintf("Inter-|   Receive |  Transmit\n face |bytes packets|bytes packets\n"+
		"    lo: 5 5 0 0 0 0 0 0 5 5 0 0 0 0 0 0\n  eth0: %d 1 0 0 0 0 0 0 %d 1 0 0 0 0 0 0\n", rx, tx))
}

// ---- per-process parsing on the static fixture ----

func TestProcStatCommNamesStatesAndMissingFiles(t *testing.T) {
	s, _ := newFixtureSampler("testdata/proc/normal")
	cases := []struct {
		pid   string
		ok    bool
		pgrp  int
		ticks float64
		rss   int64
		note  string
	}{
		{"100", true, 100, 400, 2500 * testPage, "plain command name"},
		{"101", true, 100, 75, 700 * testPage, "command name with spaces and parentheses"},
		{"102", true, 100, 10, 0, "zombie: state Z, statm all zero"},
		{"103", true, 100, 20, 20 * testPage, "command name that contains \") S\" and looks like fields"},
		{"104", true, 100, 10, 0, "statm missing: rss 0, stat still counted"},
		{"200", true, 200, 1500, 1500 * testPage, "other group"},
		{"300", false, 0, 0, 0, "stat truncated after the group field"},
		{"301", false, 0, 0, 0, "stat empty"},
		{"302", false, 0, 0, 0, "stat without a closing parenthesis"},
		{"999", false, 0, 0, 0, "no such directory"},
	}
	for _, c := range cases {
		got, ok := s.readProcStat(c.pid)
		if ok != c.ok {
			t.Errorf("%s (%s): ok = %v, want %v", c.pid, c.note, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.pgrp != c.pgrp || !near(got.ticks, c.ticks) || got.rss != c.rss {
			t.Errorf("%s (%s): got pgrp=%d ticks=%v rss=%d, want pgrp=%d ticks=%v rss=%d",
				c.pid, c.note, got.pgrp, got.ticks, got.rss, c.pgrp, c.ticks, c.rss)
		}
	}
}

func TestSampleProcsSumsAProcessGroupAndIgnoresNonPidEntries(t *testing.T) {
	s, _ := newFixtureSampler("testdata/proc/normal")
	got := s.sampleProcs([]int{100, 200, 4242})
	if want := int64(3220 * testPage); got[100].rss != want {
		t.Errorf("group 100 rss = %d, want %d (sum of 5 processes)", got[100].rss, want)
	}
	if want := int64(1500 * testPage); got[200].rss != want {
		t.Errorf("group 200 rss = %d, want %d", got[200].rss, want)
	}
	if u, ok := got[4242]; !ok || u.rss != 0 || u.cpu != 0 {
		t.Errorf("group without processes = %+v (present %v), want zero usage", u, ok)
	}
	for pid, u := range got {
		if u.cpu != 0 {
			t.Errorf("first sample of %d has cpu %v, want 0 (no previous counters)", pid, u.cpu)
		}
	}
	if len(s.sampleProcs(nil)) != 0 || len(s.prevTicks) != 0 {
		t.Error("an empty pid list must return nothing and forget the old counters")
	}
}

// ---- CPU percent maths with a fake clock ----

func TestCPUPercentFromTickDeltas(t *testing.T) {
	f := newFakeProc(t)
	f.proc(10, "app", "S", 10, 100, 50, 10)
	f.proc(11, "child", "S", 10, 10, 0, 5)
	s, clk := newFixtureSampler(f.root)
	if u := s.sampleProcs([]int{10})[10]; u.cpu != 0 {
		t.Fatalf("first sample cpu = %v, want 0", u.cpu)
	}
	// +200 ticks over 2 s at 100 ticks/s = 100% of one core, split over two processes.
	clk.advance(2 * time.Second)
	f.proc(10, "app", "S", 10, 220, 90, 10) // +160
	f.proc(11, "child", "S", 10, 50, 0, 5)  // +40
	if u := s.sampleProcs([]int{10})[10]; !near(u.cpu, 100) || u.rss != 15*testPage {
		t.Fatalf("second sample = %+v, want cpu 100 and rss %d", u, 15*testPage)
	}
	// +50 ticks over 1 s: 50%.
	clk.advance(time.Second)
	f.proc(10, "app", "S", 10, 270, 90, 10)
	if u := s.sampleProcs([]int{10})[10]; !near(u.cpu, 50) {
		t.Fatalf("third sample cpu = %v, want 50", u.cpu)
	}
	// +300 ticks over 1 s: three cores busy shows as above 100%.
	clk.advance(time.Second)
	f.proc(10, "app", "S", 10, 470, 190, 10) // +300
	f.proc(11, "child", "S", 10, 50, 0, 5)   // +0
	if u := s.sampleProcs([]int{10})[10]; !near(u.cpu, 300) {
		t.Fatalf("multi core sample cpu = %v, want 300", u.cpu)
	}
}

func TestCPUPercentIsZeroForNoTimeBackwardsClockOrBackwardsCounters(t *testing.T) {
	f := newFakeProc(t)
	f.proc(10, "app", "S", 10, 1000, 0, 10)
	s, clk := newFixtureSampler(f.root)
	s.sampleProcs([]int{10})

	// Same instant: dt is 0.
	f.proc(10, "app", "S", 10, 1100, 0, 10)
	if u := s.sampleProcs([]int{10})[10]; u.cpu != 0 {
		t.Errorf("dt = 0: cpu = %v, want 0", u.cpu)
	}
	// Clock stepped back (NTP): dt < 0.
	clk.advance(-5 * time.Second)
	f.proc(10, "app", "S", 10, 1200, 0, 10)
	if u := s.sampleProcs([]int{10})[10]; u.cpu != 0 {
		t.Errorf("clock went backwards: cpu = %v, want 0", u.cpu)
	}
	// Counter went backwards (process in the group exited, its ticks vanished): no negative percent.
	clk.advance(2 * time.Second)
	f.proc(10, "app", "S", 10, 300, 0, 10)
	if u := s.sampleProcs([]int{10})[10]; u.cpu != 0 {
		t.Errorf("counter went backwards: cpu = %v, want 0", u.cpu)
	}
	// And the next interval is measured from the lower value.
	clk.advance(time.Second)
	f.proc(10, "app", "S", 10, 350, 0, 10)
	if u := s.sampleProcs([]int{10})[10]; !near(u.cpu, 50) {
		t.Errorf("after the dip: cpu = %v, want 50", u.cpu)
	}
}

func TestProcessThatAppearsAfterTheFirstSampleStartsAtZero(t *testing.T) {
	f := newFakeProc(t)
	f.proc(10, "app", "S", 10, 100, 0, 1)
	s, clk := newFixtureSampler(f.root)
	s.sampleProcs([]int{10})
	clk.advance(time.Second)
	f.proc(20, "late", "S", 20, 5000, 0, 3)
	got := s.sampleProcs([]int{10, 20})
	if got[20].cpu != 0 || got[20].rss != 3*testPage {
		t.Errorf("new group = %+v, want cpu 0 (no baseline) and its rss", got[20])
	}
}

func TestMissingProcRootAndUnreadableEntries(t *testing.T) {
	s, _ := newFixtureSampler(filepath.Join(t.TempDir(), "does-not-exist"))
	if got := s.sampleProcs([]int{1}); got[1].rss != 0 || got[1].cpu != 0 {
		t.Errorf("missing root: %+v", got)
	}
	sys := s.sampleSystem()
	if sys.CPU != 0 || sys.MemTotal != 0 || sys.Load1 != 0 || sys.UptimeS != 0 || sys.NetRxBps != 0 {
		t.Errorf("missing root must give a zero sample, got %+v", sys)
	}
	if sys.CPUCount < 1 {
		t.Errorf("CPUCount = %d, want >= 1 (comes from the runtime, not /proc)", sys.CPUCount)
	}
}

// ---- system numbers ----

func TestSampleSystemParsesTheFixture(t *testing.T) {
	s, _ := newFixtureSampler("testdata/proc/normal")
	got := s.sampleSystem()
	if want := int64(16384000 * 1024); got.MemTotal != want {
		t.Errorf("MemTotal = %d, want %d", got.MemTotal, want)
	}
	if want := int64((16384000 - 8192000) * 1024); got.MemUsed != want {
		t.Errorf("MemUsed = %d, want %d (total minus MemAvailable)", got.MemUsed, want)
	}
	if !near(got.MemPercent, 50) {
		t.Errorf("MemPercent = %v, want 50", got.MemPercent)
	}
	if got.Load1 != 0.52 || got.Load5 != 0.48 || got.Load15 != 0.40 {
		t.Errorf("load = %v %v %v", got.Load1, got.Load5, got.Load15)
	}
	if got.UptimeS != 86400 {
		t.Errorf("UptimeS = %d, want 86400 (fraction dropped)", got.UptimeS)
	}
	if got.CPU != 0 || got.NetRxBps != 0 || got.NetTxBps != 0 {
		t.Errorf("first sample has no rates yet: cpu=%v rx=%v tx=%v", got.CPU, got.NetRxBps, got.NetTxBps)
	}
	if got.DiskTotal != 0 {
		t.Errorf("disk numbers come from Statfs in sampler_linux.go, got %d", got.DiskTotal)
	}
}

func TestReadCPUTimesAndNetOnTheFixture(t *testing.T) {
	s, _ := newFixtureSampler("testdata/proc/normal")
	c, ok := s.readCPUTimes()
	// user nice system idle iowait irq softirq steal = 1000+50+500+8000+400+0+25+10; guest columns are ignored.
	if !ok || c.total != 9985 || c.idle != 8400 {
		t.Errorf("cpu times = %+v ok=%v, want total 9985 idle 8400", c, ok)
	}
	// lo is skipped, malformed lines are skipped: eth0 + wlan0.
	if n := s.readNet(); n.rx != 1250000 || n.tx != 625000 {
		t.Errorf("net = %+v, want rx 1250000 tx 625000", n)
	}
}

func TestSystemCPUPercentAndNetRatesBetweenSamples(t *testing.T) {
	f := newFakeProc(t)
	f.cpu(1000, 3000)
	f.net(1000, 500)
	s, clk := newFixtureSampler(f.root)
	s.sampleSystem()
	clk.advance(2 * time.Second)
	f.cpu(1600, 3400) // +600 busy, +400 idle: 60%
	f.net(5000, 2500) // +4000 rx, +2000 tx over 2 s
	got := s.sampleSystem()
	if !near(got.CPU, 60) {
		t.Errorf("CPU = %v, want 60", got.CPU)
	}
	if !near(got.NetRxBps, 2000) || !near(got.NetTxBps, 1000) {
		t.Errorf("net rates = %v / %v, want 2000 / 1000", got.NetRxBps, got.NetTxBps)
	}
}

func TestSystemCountersThatGoBackwardsGiveNoRate(t *testing.T) {
	f := newFakeProc(t)
	f.cpu(1000, 3000)
	f.net(1_000_000, 1_000_000)
	s, clk := newFixtureSampler(f.root)
	s.sampleSystem()
	clk.advance(time.Second)
	// Interface reset or 32-bit wrap: totals go down. No huge uint underflow, no negative rate.
	f.cpu(900, 2900)
	f.net(10, 10)
	got := s.sampleSystem()
	if got.CPU != 0 || got.NetRxBps != 0 || got.NetTxBps != 0 {
		t.Errorf("backwards counters: cpu=%v rx=%v tx=%v, want all 0", got.CPU, got.NetRxBps, got.NetTxBps)
	}
	// The next interval is measured from the new, lower baseline.
	clk.advance(time.Second)
	f.cpu(1000, 3000)
	f.net(510, 1010)
	got = s.sampleSystem()
	if !near(got.CPU, 50) || !near(got.NetRxBps, 500) || !near(got.NetTxBps, 1000) {
		t.Errorf("after reset: cpu=%v rx=%v tx=%v, want 50 / 500 / 1000", got.CPU, got.NetRxBps, got.NetTxBps)
	}
}

// The fixture models a kernel older than 3.14, which has no MemAvailable. The
// current code then counts all memory as used. This test pins that behaviour
// (and that nothing panics); change both together if the fallback to
// MemFree+Buffers+Cached is ever added.
func TestKernelWithoutMemAvailableReportsAllMemoryUsed(t *testing.T) {
	s, _ := newFixtureSampler("testdata/proc/nomemavailable")
	got := s.sampleSystem()
	if got.MemTotal != 1000000*1024 || got.MemUsed != got.MemTotal || !near(got.MemPercent, 100) {
		t.Errorf("sample = %+v, want used == total, 100%%", got)
	}
	if got.Load1 != 0 || got.UptimeS != 0 {
		t.Errorf("files that do not exist must read as zero: %+v", got)
	}
}

func TestMalformedSystemFilesDoNotPanic(t *testing.T) {
	f := newFakeProc(t)
	f.write("stat", "cpu 1 2\n")                 // fewer than 5 fields
	f.write("meminfo", "garbage\nMemTotal:\n\n") // no numbers
	f.write("loadavg", "0.1\n")                  // fewer than 3 fields
	f.write("uptime", "\n")
	f.write("net/dev", "eth0: 1 2 3\n")
	s, _ := newFixtureSampler(f.root)
	got := s.sampleSystem()
	if got.CPU != 0 || got.MemTotal != 0 || got.Load1 != 0 || got.UptimeS != 0 || got.NetRxBps != 0 {
		t.Errorf("malformed input must read as zero, got %+v", got)
	}
}
