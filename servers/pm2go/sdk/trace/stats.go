package trace

import (
	"math"
	"math/rand/v2"
	"sync"
)

// Latency histogram. Bucket i holds durations d (microseconds) with
// gamma^(i-1) < d <= gamma^i, which bounds the relative error of any
// percentile read from it to (gamma-1)/(gamma+1), about 2.4 percent. The hub
// uses the same constants (hub/tracing.go); changing them breaks the wire
// format, so they are part of the protocol.
const (
	histGamma  = 1.05
	histMaxIdx = 511 // 1.05^511 microseconds is far above one hour
)

var histLogGamma = math.Log(histGamma)

// bucketOf returns the histogram bucket of a duration in microseconds.
func bucketOf(us int64) int {
	if us <= 1 {
		return 0
	}
	i := int(math.Ceil(math.Log(float64(us)) / histLogGamma))
	if i > histMaxIdx {
		i = histMaxIdx
	}
	return i
}

// delta is the part of a route's statistics that was not sent yet.
type delta struct {
	minute  int64 // start of the minute (unix ms) all observations fall in
	count   int64
	errors  int64
	sumUs   int64
	maxUs   int64
	first   int64 // unix ms of the first and the last observation
	last    int64
	buckets []uint32 // histMaxIdx+1 entries, allocated on first use
}

func (d *delta) sparse() map[int]uint32 {
	m := map[int]uint32{}
	for i, n := range d.buckets {
		if n > 0 {
			m[i] = n
		}
	}
	return m
}

// routeEntry is one finished delta as it goes on the wire.
type routeEntry struct {
	Route   string         `json:"route"`
	Method  string         `json:"method"`
	TS      int64          `json:"ts"` // start of the minute, unix ms
	Count   int64          `json:"count"`
	Errors  int64          `json:"errors"`
	SumUs   int64          `json:"sum_us"`
	MaxUs   int64          `json:"max_us"`
	First   int64          `json:"first"`
	Last    int64          `json:"last"`
	Buckets map[int]uint32 `json:"buckets"`
}

// accShards spreads the lock of one busy route over several cache lines.
const accShards = 4

type accShard struct {
	mu   sync.Mutex
	cur  delta
	done []routeEntry
	_    [40]byte // keep shards on separate cache lines
}

// routeAcc accumulates the statistics of one (method, route). Observations go
// to a random shard, so concurrent requests of the same route rarely wait for
// each other; drain merges the shards.
type routeAcc struct {
	method, route string
	shards        [accShards]accShard
}

func (a *routeAcc) observe(nowMs, durUs int64, isErr bool) {
	minute := nowMs / 60000 * 60000
	sh := &a.shards[rand.Uint32()%accShards]
	sh.mu.Lock()
	if sh.cur.count > 0 && sh.cur.minute != minute {
		sh.rotate(a)
	}
	d := &sh.cur
	startMs := nowMs - durUs/1000 // the request began this long ago
	if d.count == 0 {
		d.minute, d.first = minute, startMs
		if d.buckets == nil {
			d.buckets = make([]uint32, histMaxIdx+1)
		}
	} else if startMs < d.first {
		d.first = startMs
	}
	d.count++
	d.sumUs += durUs
	if durUs > d.maxUs {
		d.maxUs = durUs
	}
	if isErr {
		d.errors++
	}
	d.last = nowMs
	d.buckets[bucketOf(durUs)]++
	sh.mu.Unlock()
}

// rotate moves the current delta to the finished list. Caller holds sh.mu.
func (sh *accShard) rotate(a *routeAcc) {
	d := &sh.cur
	if d.count == 0 {
		return
	}
	sh.done = append(sh.done, routeEntry{Route: a.route, Method: a.method, TS: d.minute, Count: d.count, Errors: d.errors,
		SumUs: d.sumUs, MaxUs: d.maxUs, First: d.first, Last: d.last, Buckets: d.sparse()})
	b := d.buckets
	clear(b)
	*d = delta{buckets: b}
}

// drain returns everything not sent yet, including the running minute, with
// the shards merged into one entry per minute.
func (a *routeAcc) drain() []routeEntry {
	byMinute := map[int64]*routeEntry{}
	var order []int64
	for i := range a.shards {
		sh := &a.shards[i]
		sh.mu.Lock()
		sh.rotate(a)
		done := sh.done
		sh.done = nil
		sh.mu.Unlock()
		for _, e := range done {
			m := byMinute[e.TS]
			if m == nil {
				e := e
				byMinute[e.TS] = &e
				order = append(order, e.TS)
				continue
			}
			m.Count += e.Count
			m.Errors += e.Errors
			m.SumUs += e.SumUs
			m.MaxUs = max(m.MaxUs, e.MaxUs)
			m.First = min(m.First, e.First)
			m.Last = max(m.Last, e.Last)
			for b, n := range e.Buckets {
				m.Buckets[b] += n
			}
		}
	}
	out := make([]routeEntry, 0, len(order))
	for _, ts := range order {
		out = append(out, *byMinute[ts])
	}
	return out
}
