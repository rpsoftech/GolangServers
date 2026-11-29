package common

// Transaction tracing (issue #104). The app side is servers/pm2go/sdk/trace,
// the wire format is documented in docs/knowledge-base/pm2go-sdk-protocol.md.
// The daemon adds the process identity and forwards both reports to the hub.

const (
	MsgTrace      = "trace"       // agent -> hub, one kept request trace (TraceReport)
	MsgRouteStats = "route_stats" // agent -> hub, route statistics delta (RouteStatsReport)
)

// TraceSpan is one step of a request. Times are microseconds from the start of the trace.
type TraceSpan struct {
	ID      int               `json:"id"`
	Parent  int               `json:"parent"` // 0 for the root span
	Name    string            `json:"name"`
	Kind    string            `json:"kind"` // server, db, http, internal
	StartUs int64             `json:"start_us"`
	DurUs   int64             `json:"dur_us"`
	Attrs   map[string]string `json:"attrs,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// TraceReport is one request trace.
type TraceReport struct {
	TraceID      string      `json:"trace_id"`
	TS           int64       `json:"ts"` // start of the request, unix ms
	DurationUs   int64       `json:"duration_us"`
	Method       string      `json:"method"`
	Route        string      `json:"route"`
	Status       int         `json:"status"`
	Error        string      `json:"error,omitempty"`
	DroppedSpans int         `json:"dropped_spans,omitempty"`
	Spans        []TraceSpan `json:"spans"`
	// set by the daemon
	Name     string `json:"name"`
	ID       int    `json:"id"`
	Instance int    `json:"instance"`
}

// RouteStat is the unsampled statistics of one route in one minute (or a part of it).
// Buckets is a sparse latency histogram: bucket i holds durations d in
// microseconds with 1.05^(i-1) < d <= 1.05^i.
type RouteStat struct {
	Route   string         `json:"route"`
	Method  string         `json:"method"`
	TS      int64          `json:"ts"` // start of the minute, unix ms
	Count   int64          `json:"count"`
	Errors  int64          `json:"errors"`
	SumUs   int64          `json:"sum_us"`
	MaxUs   int64          `json:"max_us"`
	First   int64          `json:"first"` // unix ms of the first and last request counted
	Last    int64          `json:"last"`
	Buckets map[int]uint32 `json:"buckets"`
}

// RouteStatsReport carries route statistics deltas of one app process.
type RouteStatsReport struct {
	TS       int64       `json:"ts"`
	WindowMs int         `json:"window_ms"`
	Routes   []RouteStat `json:"routes"`
	// set by the daemon
	Name     string `json:"name"`
	ID       int    `json:"id"`
	Instance int    `json:"instance"`
}
