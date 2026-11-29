package sdk

import (
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Metric types as they appear in the protocol.
const (
	TypeGauge     = "gauge"
	TypeCounter   = "counter"
	TypeMeter     = "meter"
	TypeHistogram = "histogram"
)

const (
	maxNameLen    = 128
	maxMetrics    = 200 // per process, the daemon enforces the same cap
	histReservoir = 1024
	meterWindowS  = 60
)

// now is replaced in tests.
var now = time.Now

// collector reports its current values: one name per call of emit.
type collector interface {
	collect(emit func(name string, v float64, typ string))
}

var registry = struct {
	mu sync.Mutex
	m  map[string]collector
}{m: map[string]collector{}}

// register stores c under name. It returns the collector already registered
// under that name when keep says it can be reused, and false when the name is
// invalid or the registry is full (the caller then keeps a detached metric
// that works but is never reported).
func register(name string, c collector, reuse func(collector) bool) (collector, bool) {
	if name == "" || len(name) > maxNameLen {
		return c, false
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if old, ok := registry.m[name]; ok {
		if reuse != nil && reuse(old) {
			return old, true
		}
		registry.m[name] = c // replaces a different kind or an old function
		return c, true
	}
	if len(registry.m) >= maxMetrics {
		return c, false
	}
	registry.m[name] = c
	return c, true
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// atomicFloat is a float64 with atomic load, store and add.
type atomicFloat struct{ bits atomic.Uint64 }

func (a *atomicFloat) load() float64   { return math.Float64frombits(a.bits.Load()) }
func (a *atomicFloat) store(v float64) { a.bits.Store(math.Float64bits(v)) }
func (a *atomicFloat) add(d float64) {
	for {
		old := a.bits.Load()
		if a.bits.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+d)) {
			return
		}
	}
}

// GaugeMetric is a value that goes up and down.
type GaugeMetric struct {
	name string
	v    atomicFloat
}

// NewGauge returns the gauge with that name, creating it on first use.
// It is safe and cheap to use when the app does not run under pm2go.
func NewGauge(name string) *GaugeMetric {
	g := &GaugeMetric{name: name}
	c, _ := register(name, g, func(o collector) bool { _, ok := o.(*GaugeMetric); return ok })
	if r, ok := c.(*GaugeMetric); ok {
		return r
	}
	return g
}

// Set stores the current value. NaN and infinite values are ignored.
func (g *GaugeMetric) Set(v float64) {
	if finite(v) {
		g.v.store(v)
	}
}

// Add changes the current value by d.
func (g *GaugeMetric) Add(d float64) {
	if finite(d) {
		g.v.add(d)
	}
}

func (g *GaugeMetric) collect(emit func(string, float64, string)) {
	emit(g.name, g.v.load(), TypeGauge)
}

type gaugeFunc struct {
	name string
	fn   func() float64
}

func (g *gaugeFunc) collect(emit func(string, float64, string)) {
	defer func() { _ = recover() }() // a panicking callback must not stop the report
	if v := g.fn(); finite(v) {
		emit(g.name, v, TypeGauge)
	}
}

// Gauge registers fn, which is called every time metrics are reported, as a
// gauge. Registering the same name again replaces the function.
func Gauge(name string, fn func() float64) {
	if fn == nil {
		return
	}
	register(name, &gaugeFunc{name: name, fn: fn}, nil)
}

// CounterMetric only goes up.
type CounterMetric struct {
	name string
	v    atomicFloat
}

// NewCounter returns the counter with that name, creating it on first use.
func NewCounter(name string) *CounterMetric {
	c := &CounterMetric{name: name}
	r, _ := register(name, c, func(o collector) bool { _, ok := o.(*CounterMetric); return ok })
	if x, ok := r.(*CounterMetric); ok {
		return x
	}
	return c
}

// Inc adds one.
func (c *CounterMetric) Inc() { c.v.add(1) }

// Add adds d; negative, NaN and infinite values are ignored.
func (c *CounterMetric) Add(d float64) {
	if finite(d) && d > 0 {
		c.v.add(d)
	}
}

func (c *CounterMetric) collect(emit func(string, float64, string)) {
	emit(c.name, c.v.load(), TypeCounter)
}

// MeterMetric measures events per second over the last minute.
type MeterMetric struct {
	name string
	mu   sync.Mutex
	b    [meterWindowS]float64 // events per second slot
	last int64                 // unix second of the newest slot
	born int64                 // unix second of creation
}

// NewMeter returns the meter with that name, creating it on first use.
func NewMeter(name string) *MeterMetric {
	m := &MeterMetric{name: name, born: now().Unix()}
	r, _ := register(name, m, func(o collector) bool { _, ok := o.(*MeterMetric); return ok })
	if x, ok := r.(*MeterMetric); ok {
		return x
	}
	return m
}

// advance moves the window to second s. Caller holds m.mu.
func (m *MeterMetric) advance(s int64) {
	if m.last == 0 || s-m.last >= meterWindowS {
		m.b = [meterWindowS]float64{}
		m.last = s
		return
	}
	for ; m.last < s; m.last++ {
		m.b[(m.last+1)%meterWindowS] = 0
	}
}

// Mark records one event.
func (m *MeterMetric) Mark() { m.MarkN(1) }

// MarkN records n events.
func (m *MeterMetric) MarkN(n float64) {
	if !finite(n) || n <= 0 {
		return
	}
	s := now().Unix()
	m.mu.Lock()
	if s >= m.last {
		m.advance(s)
		m.b[s%meterWindowS] += n
	}
	m.mu.Unlock()
}

// Rate returns events per second over the last minute (or since creation
// when the meter is younger).
func (m *MeterMetric) Rate() float64 {
	s := now().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	if s > m.last {
		m.advance(s)
	}
	var sum float64
	for _, v := range m.b {
		sum += v
	}
	w := s - m.born + 1
	if w > meterWindowS {
		w = meterWindowS
	}
	if w < 1 {
		w = 1
	}
	return sum / float64(w)
}

func (m *MeterMetric) collect(emit func(string, float64, string)) {
	emit(m.name, m.Rate(), TypeMeter)
}

// HistogramMetric keeps the last 1024 observations and reports percentiles.
type HistogramMetric struct {
	name  string
	mu    sync.Mutex
	vals  []float64
	next  int
	count float64 // observations since start
}

// NewHistogram returns the histogram with that name, creating it on first use.
// It is reported as name.count, name.mean, name.p50, name.p95 and name.p99.
func NewHistogram(name string) *HistogramMetric {
	h := &HistogramMetric{name: name}
	r, _ := register(name, h, func(o collector) bool { _, ok := o.(*HistogramMetric); return ok })
	if x, ok := r.(*HistogramMetric); ok {
		return x
	}
	return h
}

// Observe records one value (a duration in milliseconds, a size, ...).
func (h *HistogramMetric) Observe(v float64) {
	if !finite(v) {
		return
	}
	h.mu.Lock()
	if len(h.vals) < histReservoir {
		h.vals = append(h.vals, v)
	} else {
		h.vals[h.next] = v
		h.next = (h.next + 1) % histReservoir
	}
	h.count++
	h.mu.Unlock()
}

// ObserveDuration records d in milliseconds.
func (h *HistogramMetric) ObserveDuration(d time.Duration) {
	h.Observe(float64(d) / float64(time.Millisecond))
}

func (h *HistogramMetric) collect(emit func(string, float64, string)) {
	h.mu.Lock()
	vals := append([]float64(nil), h.vals...)
	count := h.count
	h.mu.Unlock()
	if len(vals) == 0 {
		return
	}
	sort.Float64s(vals)
	var sum float64
	for _, v := range vals {
		sum += v
	}
	pct := func(p float64) float64 { return vals[int(math.Ceil(p*float64(len(vals))))-1] }
	emit(h.name+".count", count, TypeHistogram)
	emit(h.name+".mean", sum/float64(len(vals)), TypeHistogram)
	emit(h.name+".p50", pct(0.50), TypeHistogram)
	emit(h.name+".p95", pct(0.95), TypeHistogram)
	emit(h.name+".p99", pct(0.99), TypeHistogram)
}

// collectAll gathers every registered metric.
func collectAll() (values map[string]float64, types map[string]string) {
	registry.mu.Lock()
	cs := make([]collector, 0, len(registry.m))
	for _, c := range registry.m {
		cs = append(cs, c)
	}
	registry.mu.Unlock()
	values, types = map[string]float64{}, map[string]string{}
	for _, c := range cs {
		c.collect(func(name string, v float64, typ string) {
			if name != "" && len(name) <= maxNameLen+len(".count") && finite(v) {
				values[name], types[name] = v, typ
			}
		})
	}
	return values, types
}
