package daemon

import (
	"encoding/json"
	"errors"
	"sync"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Daemon side of transaction tracing (issue #104): the SDK message types
// "trace" and "route_stats". The daemon validates and bounds them, adds the
// process identity and hands them to the agent, which forwards them to the
// hub. Nothing is stored here.

const (
	sdkMaxSpans        = 100
	sdkMaxRoutesPerMsg = 200
	sdkMaxRouteLen     = 200
	sdkMaxSpanName     = 200
	sdkMaxAttrs        = 10
	sdkMaxAttrLen      = 256
	sdkMaxBuckets      = 512
)

type traceHooks struct {
	mu    sync.RWMutex
	trace func(common.TraceReport)
	stats func(common.RouteStatsReport)
}

// SetTraceHooks registers the receivers of trace and route statistics
// reports; they must not block.
func (m *Manager) SetTraceHooks(trace func(common.TraceReport), stats func(common.RouteStatsReport)) {
	m.traces.mu.Lock()
	m.traces.trace, m.traces.stats = trace, stats
	m.traces.mu.Unlock()
}

func (s *sdkServer) registerTrace() {
	// The SDK sends at most ~50 traces a second in batches every 2 s.
	s.handle("trace", 200, 100, (*sdkConn).onTrace)
	s.handle("route_stats", 20, 2, (*sdkConn).onRouteStats)
}

func (c *sdkConn) onTrace(raw []byte) error {
	var t common.TraceReport
	if err := json.Unmarshal(raw, &t); err != nil {
		return err
	}
	if t.Route == "" || len(t.Spans) == 0 {
		return errors.New("route and spans are required")
	}
	cfg, _ := c.proc.config()
	t.Name, t.ID, t.Instance = cfg.Name, c.proc.id, c.proc.instance
	t.TraceID, t.Route, t.Method = clip(t.TraceID, 64), clip(t.Route, sdkMaxRouteLen), clip(t.Method, 16)
	t.Error = clip(t.Error, 500)
	if t.DurationUs < 0 {
		t.DurationUs = 0
	}
	if len(t.Spans) > sdkMaxSpans {
		t.DroppedSpans += len(t.Spans) - sdkMaxSpans
		t.Spans = t.Spans[:sdkMaxSpans]
	}
	for i := range t.Spans {
		sp := &t.Spans[i]
		sp.Name, sp.Kind, sp.Error = clip(sp.Name, sdkMaxSpanName), clip(sp.Kind, 16), clip(sp.Error, 500)
		if len(sp.Attrs) > sdkMaxAttrs {
			kept := make(map[string]string, sdkMaxAttrs)
			for k, v := range sp.Attrs {
				if len(kept) == sdkMaxAttrs {
					break
				}
				kept[k] = v
			}
			sp.Attrs = kept
		}
		for k, v := range sp.Attrs {
			if len(k) > 64 || len(v) > sdkMaxAttrLen {
				delete(sp.Attrs, k)
				sp.Attrs[clip(k, 64)] = clip(v, sdkMaxAttrLen)
			}
		}
	}
	h := &c.s.m.traces
	h.mu.RLock()
	f := h.trace
	h.mu.RUnlock()
	if f != nil {
		f(t)
	}
	return nil
}

func (c *sdkConn) onRouteStats(raw []byte) error {
	var r common.RouteStatsReport
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	if len(r.Routes) > sdkMaxRoutesPerMsg {
		r.Routes = r.Routes[:sdkMaxRoutesPerMsg]
	}
	kept := r.Routes[:0]
	for _, e := range r.Routes {
		if e.Route == "" || e.Count <= 0 || e.TS <= 0 || e.Errors < 0 || e.Errors > e.Count || e.SumUs < 0 {
			continue
		}
		e.Route, e.Method = clip(e.Route, sdkMaxRouteLen), clip(e.Method, 16)
		if len(e.Buckets) > sdkMaxBuckets {
			continue
		}
		kept = append(kept, e)
	}
	r.Routes = kept
	if len(r.Routes) == 0 {
		return nil
	}
	cfg, _ := c.proc.config()
	r.Name, r.ID, r.Instance = cfg.Name, c.proc.id, c.proc.instance
	h := &c.s.m.traces
	h.mu.RLock()
	f := h.stats
	h.mu.RUnlock()
	if f != nil {
		f(r)
	}
	return nil
}
