package daemon

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// tailTable shares one logTail per log file path. Instances that write to the
// same file (merge_logs, or an explicit out_file with several instances) would
// otherwise each follow it and report every line once per instance. See
// docs/knowledge-base/pm2go-process-options.md.
type tailTable struct {
	mu sync.Mutex
	m  map[string]*sharedTail
}

type sharedTail struct {
	tt     *tailTable
	t      *logTail
	name   string
	stream string
	merged bool              // lines cannot be attributed to an instance
	refs   map[*Proc]procRef // holders; the tail closes with the last one
	last   procRef           // the final holder, used for lines read while closing
}

type procRef struct{ id, instance int }

func newTailTable() *tailTable { return &tailTable{m: map[string]*sharedTail{}} }

// acquire returns the tailer of path, creating it for the first holder. The
// per-line hook reports to the manager's log hook. Caller holds p.mu.
func (tt *tailTable) acquire(p *Proc, path, stream string) (*logTail, error) {
	path = filepath.Clean(path)
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if st := tt.m[path]; st != nil {
		st.refs[p] = procRef{p.id, p.instance}
		return st.t, nil
	}
	cfg := p.cfg
	st := &sharedTail{tt: tt, name: cfg.Name, stream: stream, refs: map[*Proc]procRef{p: {p.id, p.instance}},
		merged: cfg.MergeLogs || (cfg.InstancesOrDefault() > 1 && (cfg.OutFile != "" || cfg.ErrorFile != ""))}
	m := p.m
	t, err := startTail(path, cfg.LogMaxBytes(), cfg.LogRetainOrDefault(), func(line string) {
		if h := m.logHook(); h != nil {
			h(st.logLine(line))
		}
	})
	if err != nil {
		return nil, err
	}
	st.t = t
	tt.m[path] = st
	return t, nil
}

// logLine attributes a line: to the instance that holds the file alone, or,
// when the file is shared, to the app with instance -1 and the lowest id.
func (st *sharedTail) logLine(line string) common.LogLine {
	st.tt.mu.Lock()
	first, found := st.last, false
	for _, r := range st.refs {
		if !found || r.id < first.id {
			first, found = r, true
		}
	}
	st.tt.mu.Unlock()
	inst := first.instance
	if st.merged {
		inst = -1
	}
	return common.LogLine{TS: time.Now().UnixMilli(), ID: first.id, Instance: inst, Name: st.name, Stream: st.stream, Line: line}
}

// release drops p's hold on path; the tailer closes after the last holder.
func (tt *tailTable) release(p *Proc, path string) {
	path = filepath.Clean(path)
	tt.mu.Lock()
	st := tt.m[path]
	if st == nil {
		tt.mu.Unlock()
		return
	}
	if r, ok := st.refs[p]; ok {
		st.last = r
	}
	delete(st.refs, p)
	last := len(st.refs) == 0
	if last {
		delete(tt.m, path)
	}
	tt.mu.Unlock()
	if last {
		st.t.Close() // outside the lock: the tail goroutine may be waiting for it
	}
}
