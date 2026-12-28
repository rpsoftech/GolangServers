//go:build windows

package daemon

import "github.com/rpsoftech/golang-servers/servers/pm2go/common"

// Windows sampler: the numbers come from Win32 calls (winapi_windows.go), the
// maths from sampler_win.go. See docs/knowledge-base/pm2go-windows.md.

type usage = procUsage

type Sampler struct{ w, wp *winSampler } // wp keeps its own previous values for monitor-only pids

func NewSampler() *Sampler { return &Sampler{w: newWinSampler(winAPI{}), wp: newWinSampler(winAPI{})} }

// SetMountFilter chooses the volumes that are reported (call before sampling starts).
func (s *Sampler) SetMountFilter(f MountFilter) { s.w.mounts = f }

type SystemSample = common.SystemSample

func (s *Sampler) SampleSystem() SystemSample { return s.w.sampleSystem() }

// SampleProcs returns usage per app, summed over the members of its Job
// Object like the process group on Linux: python.exe of a virtual environment,
// py.exe and batch files only start the real program as a child.
func (s *Sampler) SampleProcs(pids []int) map[int]usage { return s.w.sampleTrees(pids, jobMembers) }

// SampleProcsPID returns usage of single processes, with separate state.
func (s *Sampler) SampleProcsPID(pids []int) map[int]usage { return s.wp.sampleProcs(pids) }
