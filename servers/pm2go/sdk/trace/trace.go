package trace

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/sdk"
)

// Defaults (see Configure).
const (
	DefaultSampleRate   = 0.1
	DefaultSlow         = time.Second
	DefaultMaxSpans     = 100
	DefaultFlushEvery   = 2 * time.Second
	DefaultStatsEvery   = 10 * time.Second
	defaultMaxRoutes    = 200
	defaultTracesPerSec = 50
	maxPendingTraces    = 256
	maxPendingStats     = 3000 // finished route entries kept while the daemon is away
	maxStatsPerMessage  = 100
	maxStatsMessages    = 10 // per flush
	maxAttrs            = 10
	maxAttrValue        = 256
	maxSpanName         = 200
	maxErrText          = 500
	SQLKind             = SQLMode(0) // record the statement kind only (default)
	SQLRedacted         = SQLMode(1) // also record the statement with literals replaced by ?
)

// SQLMode says how much of a SQL statement a database span records.
type SQLMode int

type config struct {
	sampleRate float64
	slow       time.Duration
	maxSpans   int
	flushEvery time.Duration
	statsEvery time.Duration
	maxRoutes  int
	tracesPerS float64
	sql        SQLMode
}

// Option changes how traces are recorded.
type Option func(*config)

// WithSampleRate sets the share of requests whose trace is kept (default 0.1).
// Errors and slow requests are kept whatever the rate. Route statistics are
// never sampled.
func WithSampleRate(r float64) Option { return func(c *config) { c.sampleRate = min(max(r, 0), 1) } }

// WithSlowThreshold sets the duration from which a request is always kept (default 1 s).
func WithSlowThreshold(d time.Duration) Option { return func(c *config) { c.slow = d } }

// WithMaxSpans caps the spans of one trace (default 100, the root span counts).
func WithMaxSpans(n int) Option { return func(c *config) { c.maxSpans = max(n, 1) } }

// WithFlushInterval sets how often kept traces are sent (default 2 s) and
// WithStatsInterval how often route statistics are sent (default 10 s). Both
// apply when the background goroutine starts.
func WithFlushInterval(d time.Duration) Option {
	return func(c *config) { c.flushEvery = max(d, 10*time.Millisecond) }
}
func WithStatsInterval(d time.Duration) Option {
	return func(c *config) { c.statsEvery = max(d, 10*time.Millisecond) }
}

// WithMaxRoutes caps the distinct (method, route) labels (default 200); the
// rest is counted under "(other)".
func WithMaxRoutes(n int) Option { return func(c *config) { c.maxRoutes = max(n, 1) } }

// WithSQL selects what database spans record (default SQLKind).
func WithSQL(m SQLMode) Option { return func(c *config) { c.sql = m } }

// Configure changes the defaults. Call it once at startup, before serving.
func Configure(opts ...Option) { def.configure(opts...) }

// Attr is a span attribute. Values are cut at 256 bytes; at most 10 per span.
type Attr struct{ Key, Value string }

// A returns an attribute.
func A(key, value string) Attr { return Attr{key, value} }

type spanRec struct {
	id, parent int32
	name, kind string
	startUs    int64
	durUs      int64
	attrs      []Attr
	err        string
	done       bool
	discard    bool
}

// traceState is the record of one request. It is recycled through tsPool, so
// every handle that points at it (Span) carries the generation it was issued
// for and is ignored once the state serves another request.
type traceState struct {
	c       *collector
	start   time.Time
	sampled bool

	mu       sync.Mutex
	gen      uint64
	root     spanRec   // span 1
	children []spanRec // spans 2, 3, ...
	dropped  int
	finished bool
	route    string
	maxSpans int

	rootSpan *Span // the handle of span 1, also the context value of the request
	rw       respWriter
}

var tsPool = sync.Pool{New: func() any { return &traceState{} }}

// acquire returns a clean state for a new request.
func acquire(c *collector, start time.Time, maxSpans int, sampled bool) *traceState {
	ts := tsPool.Get().(*traceState)
	ts.mu.Lock()
	ts.gen++
	ts.c, ts.start, ts.sampled, ts.maxSpans = c, start, sampled, maxSpans
	ts.root = spanRec{id: 1, kind: "server"}
	ts.dropped, ts.finished, ts.route = 0, false, ""
	ts.rootSpan = &Span{ts: ts, id: 1, gen: ts.gen} // never embedded: a stale pointer must keep its own generation
	ts.rw = respWriter{}
	ts.mu.Unlock()
	return ts
}

// release ends the use of ts: handles issued for it stop working.
func (ts *traceState) release() {
	ts.mu.Lock()
	ts.finished = true
	clear(ts.children)
	ts.children = ts.children[:0]
	ts.root = spanRec{}
	ts.c, ts.rw.ResponseWriter, ts.rootSpan = nil, nil, nil
	ts.mu.Unlock()
	tsPool.Put(ts)
}

type ctxKey struct{}

// Span is one timed step of a trace. A nil *Span is valid and does nothing,
// so code can use spans without checking whether tracing is on. The Span
// stored in a request context is also the context value, so StartSpan costs
// one allocation for the span and one for the derived context.
type Span struct {
	ts    *traceState
	id    int32
	gen   uint64
	start time.Time
}

func fromContext(ctx context.Context) (*Span, bool) {
	sp, ok := ctx.Value(ctxKey{}).(*Span)
	return sp, ok
}

// StartSpan starts a child span of the span in ctx. Without a trace in ctx
// (no middleware, or the request is not traced) it returns ctx and a nil
// span. Spans beyond the cap of the trace are counted and not recorded.
func StartSpan(ctx context.Context, name string, attrs ...Attr) (context.Context, *Span) {
	return startKind(ctx, "internal", name, attrs)
}

func startKind(ctx context.Context, kind, name string, attrs []Attr) (context.Context, *Span) {
	parent, ok := fromContext(ctx)
	if !ok {
		return ctx, nil
	}
	ts := parent.ts
	now := time.Now()
	ts.mu.Lock()
	if ts.gen != parent.gen || ts.finished {
		ts.mu.Unlock()
		return ctx, nil
	}
	if len(ts.children)+1 >= ts.maxSpans {
		ts.dropped++
		ts.mu.Unlock()
		return ctx, nil
	}
	if ts.children == nil {
		ts.children = make([]spanRec, 0, 4)
	}
	id := int32(len(ts.children) + 2)
	ts.children = append(ts.children, spanRec{id: id, parent: parent.id, name: clip(name, maxSpanName), kind: kind,
		startUs: now.Sub(ts.start).Microseconds(), attrs: clipAttrs(attrs)})
	gen := ts.gen
	ts.mu.Unlock()
	sp := &Span{ts: ts, id: id, gen: gen, start: now}
	return context.WithValue(ctx, ctxKey{}, sp), sp
}

// SpanFromContext returns the current span of ctx, or nil. In a handler that
// is the request's root span: SpanFromContext(r.Context()).SetError(err)
// marks the request as failed in the trace.
func SpanFromContext(ctx context.Context) *Span {
	sp, _ := fromContext(ctx)
	return sp
}

// lock returns the record of the span with ts.mu held, or nil (mu not held)
// when the span belongs to a finished or recycled request.
func (s *Span) lock() *spanRec {
	if s == nil {
		return nil
	}
	s.ts.mu.Lock()
	if s.ts.gen != s.gen || s.ts.finished {
		s.ts.mu.Unlock()
		return nil
	}
	return s.ts.rec(s.id)
}

// End finishes the span. Calling it twice is harmless.
func (s *Span) End() {
	if s == nil || s.start.IsZero() {
		return
	}
	end := time.Now()
	if r := s.lock(); r != nil {
		if !r.done {
			// Measure from the trace start like startUs does, so a child that
			// ends before its parent can never end a microsecond after it
			// because of two independent roundings.
			r.done, r.durUs = true, max(end.Sub(s.ts.start).Microseconds()-r.startUs, 0)
		}
		s.ts.mu.Unlock()
	}
}

// SetError marks the span as failed with err's text. nil is ignored.
func (s *Span) SetError(err error) {
	if err == nil || s == nil {
		return
	}
	msg := clip(err.Error(), maxErrText)
	if r := s.lock(); r != nil {
		r.err = msg
		s.ts.mu.Unlock()
	}
}

// SetAttr adds an attribute (ignored beyond 10 per span).
func (s *Span) SetAttr(key, value string) {
	if s == nil {
		return
	}
	if r := s.lock(); r != nil {
		if len(r.attrs) < maxAttrs {
			r.attrs = append(r.attrs, Attr{clip(key, 64), clip(value, maxAttrValue)})
		}
		s.ts.mu.Unlock()
	}
}

// rec returns the record of span id. Caller holds ts.mu.
func (ts *traceState) rec(id int32) *spanRec {
	if id == 1 {
		return &ts.root
	}
	return &ts.children[id-2]
}

func (s *Span) discard() {
	if r := s.lock(); r != nil {
		r.discard = true
		s.ts.mu.Unlock()
	}
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func clipAttrs(in []Attr) []Attr {
	if len(in) == 0 {
		return nil
	}
	out := make([]Attr, 0, min(len(in), maxAttrs))
	for _, a := range in {
		if len(out) == maxAttrs {
			break
		}
		out = append(out, Attr{clip(a.Key, 64), clip(a.Value, maxAttrValue)})
	}
	return out
}

// ---- collector ----

type tracedRequest struct {
	ts      int64
	durUs   int64
	method  string
	route   string
	status  int
	err     string
	dropped int
	spans   []spanRec
}

type collector struct {
	cfg atomic.Pointer[config]

	// active reports whether requests should be traced; tests replace it.
	active  func() bool
	publish func([]byte) bool
	now     func() time.Time

	started atomic.Bool
	stop    chan struct{}
	wg      sync.WaitGroup

	routes  sync.Map // "METHOD route" -> *routeAcc
	nroutes atomic.Int32
	statsMu sync.Mutex
	backlog []routeEntry // finished entries the daemon did not take yet

	tmu     sync.Mutex
	pending []tracedRequest
	tokens  float64
	tlast   time.Time

	droppedTraces atomic.Int64
	sentTraces    atomic.Int64
}

var def = newCollector()

func newCollector() *collector {
	c := &collector{active: sdk.Enabled, publish: sdk.Publish, now: time.Now, stop: make(chan struct{})}
	c.cfg.Store(&config{sampleRate: DefaultSampleRate, slow: DefaultSlow, maxSpans: DefaultMaxSpans, flushEvery: DefaultFlushEvery,
		statsEvery: DefaultStatsEvery, maxRoutes: defaultMaxRoutes, tracesPerS: defaultTracesPerSec})
	return c
}

func (c *collector) configure(opts ...Option) {
	n := *c.cfg.Load()
	for _, o := range opts {
		o(&n)
	}
	c.cfg.Store(&n)
}

// ensure starts the background sender the first time tracing is used under pm2go.
func (c *collector) ensure() bool {
	if c.started.Load() {
		return true
	}
	if !c.active() {
		return false
	}
	if c.started.CompareAndSwap(false, true) {
		c.wg.Add(1)
		go c.loop()
	}
	return true
}

func (c *collector) loop() {
	defer c.wg.Done()
	cfg := c.cfg.Load()
	tf, sf := time.NewTicker(cfg.flushEvery), time.NewTicker(cfg.statsEvery)
	defer tf.Stop()
	defer sf.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-tf.C:
			c.flushTraces()
		case <-sf.C:
			c.flushStats()
		}
	}
}

// shutdown stops the sender after a last flush.
func (c *collector) shutdown() {
	if c.started.CompareAndSwap(true, false) {
		close(c.stop)
		c.wg.Wait()
		c.stop = make(chan struct{})
	}
	c.flush()
}

func (c *collector) flush() {
	c.flushTraces()
	c.flushStats()
}

// Flush sends the kept traces and route statistics now.
func Flush() { def.flush() }

// Shutdown flushes and stops the background goroutine. Tracing starts again
// by itself on the next request.
func Shutdown() { def.shutdown() }

// Dropped returns how many kept traces were dropped (queue full or the
// 50 per second cap); route statistics are not affected.
func Dropped() int64 { return def.droppedTraces.Load() }

func (c *collector) acc(method, route string, cfg *config) *routeAcc {
	key := method + " " + route
	if v, ok := c.routes.Load(key); ok {
		return v.(*routeAcc)
	}
	if int(c.nroutes.Load()) >= cfg.maxRoutes {
		route = overflowRoute
		key = method + " " + route
		if v, ok := c.routes.Load(key); ok {
			return v.(*routeAcc)
		}
	}
	a := &routeAcc{method: method, route: route}
	v, loaded := c.routes.LoadOrStore(key, a)
	if !loaded {
		c.nroutes.Add(1)
	}
	return v.(*routeAcc)
}

type finishInfo struct {
	method   string
	route    string
	status   int
	panicked bool
	panicMsg string
	end      time.Time
}

// finish records a finished request: statistics always, the trace when it is
// sampled, failed or slow.
func (c *collector) finish(ts *traceState, fi finishInfo) {
	cfg := c.cfg.Load()
	durUs := fi.end.Sub(ts.start).Microseconds()
	isErr := fi.status >= 500 || fi.panicked
	method := cleanMethod(fi.method)
	route := fi.route
	c.acc(method, route, cfg).observe(fi.end.UnixMilli(), durUs, isErr)

	ts.mu.Lock()
	ts.finished = true
	keep := ts.sampled || isErr || fi.end.Sub(ts.start) >= cfg.slow
	if !keep {
		ts.mu.Unlock()
		return
	}
	spans := make([]spanRec, 0, len(ts.children)+1)
	spans = append(spans, ts.root)
	for _, s := range ts.children {
		if s.discard {
			continue
		}
		if !s.done {
			s.durUs = max(durUs-s.startUs, 0)
		}
		spans = append(spans, s)
	}
	root := &spans[0]
	root.name, root.durUs, root.done = method+" "+route, durUs, true
	root.attrs = append(root.attrs, Attr{"http.status", itoa(fi.status)})
	errText := root.err
	if fi.panicked {
		errText = "panic: " + fi.panicMsg
		root.err = errText
	}
	if errText == "" && fi.status >= 500 {
		errText = "HTTP " + itoa(fi.status)
	}
	dropped := ts.dropped
	ts.mu.Unlock()

	tr := tracedRequest{ts: ts.start.UnixMilli(), durUs: durUs, method: method, route: route, status: fi.status,
		err: clip(errText, maxErrText), dropped: dropped, spans: spans}
	c.enqueueTrace(tr, cfg)
}

func (c *collector) enqueueTrace(tr tracedRequest, cfg *config) {
	now := c.now()
	c.tmu.Lock()
	defer c.tmu.Unlock()
	if c.tlast.IsZero() {
		c.tokens, c.tlast = cfg.tracesPerS*2, now
	}
	c.tokens = min(cfg.tracesPerS*2, c.tokens+now.Sub(c.tlast).Seconds()*cfg.tracesPerS)
	c.tlast = now
	if c.tokens < 1 || len(c.pending) >= maxPendingTraces {
		c.droppedTraces.Add(1)
		return
	}
	c.tokens--
	c.pending = append(c.pending, tr)
}

// ---- wire ----

type wireSpan struct {
	ID      int32             `json:"id"`
	Parent  int32             `json:"parent"`
	Name    string            `json:"name"`
	Kind    string            `json:"kind"`
	StartUs int64             `json:"start_us"`
	DurUs   int64             `json:"dur_us"`
	Attrs   map[string]string `json:"attrs,omitempty"`
	Error   string            `json:"error,omitempty"`
}

type wireTrace struct {
	Type         string     `json:"type"`
	TraceID      string     `json:"trace_id"`
	TS           int64      `json:"ts"`
	DurationUs   int64      `json:"duration_us"`
	Method       string     `json:"method"`
	Route        string     `json:"route"`
	Status       int        `json:"status"`
	Error        string     `json:"error,omitempty"`
	DroppedSpans int        `json:"dropped_spans,omitempty"`
	Spans        []wireSpan `json:"spans"`
}

func newTraceID() string {
	const hexd = "0123456789abcdef"
	var b [32]byte
	for i := 0; i < 32; i += 16 {
		v := rand.Uint64()
		for j := 0; j < 16; j++ {
			b[i+j] = hexd[v&15]
			v >>= 4
		}
	}
	return string(b[:])
}

func (t tracedRequest) wire() wireTrace {
	w := wireTrace{Type: "trace", TraceID: newTraceID(), TS: t.ts, DurationUs: t.durUs, Method: t.method, Route: t.route,
		Status: t.status, Error: t.err, DroppedSpans: t.dropped, Spans: make([]wireSpan, 0, len(t.spans))}
	for _, s := range t.spans {
		ws := wireSpan{ID: s.id, Parent: s.parent, Name: s.name, Kind: s.kind, StartUs: s.startUs, DurUs: s.durUs, Error: s.err}
		if len(s.attrs) > 0 {
			ws.Attrs = make(map[string]string, len(s.attrs))
			for _, a := range s.attrs {
				ws.Attrs[a.Key] = a.Value
			}
		}
		w.Spans = append(w.Spans, ws)
	}
	return w
}

func (c *collector) flushTraces() {
	c.tmu.Lock()
	list := c.pending
	c.pending = nil
	c.tmu.Unlock()
	for _, t := range list {
		b, err := json.Marshal(t.wire())
		if err != nil || !c.publish(append(b, '\n')) {
			c.droppedTraces.Add(1)
			continue
		}
		c.sentTraces.Add(1)
	}
}

type statsMsg struct {
	Type     string       `json:"type"`
	TS       int64        `json:"ts"`
	WindowMs int          `json:"window_ms"`
	Routes   []routeEntry `json:"routes"`
}

func (c *collector) flushStats() {
	c.statsMu.Lock()
	defer c.statsMu.Unlock()
	c.routes.Range(func(_, v any) bool {
		c.backlog = append(c.backlog, v.(*routeAcc).drain()...)
		return true
	})
	if n := len(c.backlog) - maxPendingStats; n > 0 {
		sort.SliceStable(c.backlog, func(i, j int) bool { return c.backlog[i].TS < c.backlog[j].TS })
		c.backlog = c.backlog[n:] // drop the oldest
	}
	for sent := 0; len(c.backlog) > 0 && sent < maxStatsMessages; sent++ {
		n := min(len(c.backlog), maxStatsPerMessage)
		b, err := json.Marshal(statsMsg{Type: "route_stats", TS: c.now().UnixMilli(), WindowMs: 60000, Routes: c.backlog[:n]})
		if err != nil {
			c.backlog = c.backlog[n:]
			continue
		}
		if len(b)+1 > 900<<10 { // far below the 1 MB line limit in practice; split anyway
			n = max(1, n/2)
			b, _ = json.Marshal(statsMsg{Type: "route_stats", TS: c.now().UnixMilli(), WindowMs: 60000, Routes: c.backlog[:n]})
		}
		if !c.publish(append(b, '\n')) {
			return // keep the rest for the next try
		}
		c.backlog = c.backlog[n:]
	}
}

func itoa(n int) string {
	if n >= 0 && n < 1000 {
		var b [3]byte
		i := len(b)
		for {
			i--
			b[i] = byte('0' + n%10)
			n /= 10
			if n == 0 {
				break
			}
		}
		return string(b[i:])
	}
	b, _ := json.Marshal(n)
	return string(b)
}

// sqlMode reads the SQL setting of the collector the request belongs to.
func (ts *traceState) sqlMode() SQLMode {
	ts.mu.Lock()
	c := ts.c
	ts.mu.Unlock()
	if c == nil {
		return SQLKind
	}
	return c.cfg.Load().sql
}
