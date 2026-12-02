package sdk

import "runtime"

// EnableRuntimeMetrics reports Go runtime numbers as gauges and one counter:
// go.goroutines, go.heap_alloc (bytes), go.gc_pause_ms (the latest pause) and
// go.gc_count. Calling it again does nothing.
func EnableRuntimeMetrics() {
	register("go.runtime", runtimeCollector{}, func(collector) bool { return true })
}

type runtimeCollector struct{}

func (runtimeCollector) collect(emit func(string, float64, string)) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var pause float64
	if ms.NumGC > 0 {
		pause = float64(ms.PauseNs[(ms.NumGC+255)%256]) / 1e6
	}
	emit("go.goroutines", float64(runtime.NumGoroutine()), TypeGauge)
	emit("go.heap_alloc", float64(ms.HeapAlloc), TypeGauge)
	emit("go.gc_pause_ms", pause, TypeGauge)
	emit("go.gc_count", float64(ms.NumGC), TypeCounter)
}
