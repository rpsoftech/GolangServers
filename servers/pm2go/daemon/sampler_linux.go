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
	p *procSampler
}

func NewSampler() *Sampler { return &Sampler{p: newProcSampler("/proc")} }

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
