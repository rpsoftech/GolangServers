//go:build linux

package daemon

import (
	"syscall"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

type usage = procUsage

// Sampler computes per-process-group CPU and memory from /proc. The parsing
// and maths live in sampler_proc.go (tested on fixture trees on every OS);
// this file only points it at the real /proc and adds the disk numbers.
type Sampler struct {
	p  *procSampler
	pp *procSampler // by plain pid, for monitor-only entries
}

func NewSampler() *Sampler {
	p := newProcSampler("/proc")
	p.statfs = statfsUsage
	pp := newProcSampler("/proc")
	pp.byPID = true
	return &Sampler{p: p, pp: pp}
}

// SampleProcsPID returns usage of single processes (not their groups).
func (s *Sampler) SampleProcsPID(pids []int) map[int]usage { return s.pp.sampleProcs(pids) }

// SetMountFilter chooses the mounts that are reported (call before sampling starts).
func (s *Sampler) SetMountFilter(f MountFilter) { s.p.mounts = f }

// statfsUsage returns the size and the used bytes of the file system at path.
func statfsUsage(path string) (total, used int64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0, 0, false
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Blocks-st.Bfree) * int64(st.Bsize), true
}

type SystemSample = common.SystemSample

// SampleProcs returns usage per tracked leader pid (sum over its process group).
func (s *Sampler) SampleProcs(pids []int) map[int]usage { return s.p.sampleProcs(pids) }

func (s *Sampler) SampleSystem() SystemSample {
	out := s.p.sampleSystem()
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) == nil {
		out.DiskTotal = int64(st.Blocks) * int64(st.Bsize)
		out.DiskUsed = int64(st.Blocks-st.Bfree) * int64(st.Bsize)
		if out.DiskTotal > 0 {
			out.DiskPct = float64(out.DiskUsed) / float64(out.DiskTotal) * 100
		}
	}
	return out
}
