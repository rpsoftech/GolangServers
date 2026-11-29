package sdk

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime/pprof"
	"sync/atomic"
	"time"
)

// Remote profiling (docs/knowledge-base/pm2go-profiling.md). The daemon sends
// profile_call; the SDK captures one profile with runtime/pprof and answers
// with profile_chunk messages (or one profile_error). It is always on: no
// registration is needed, and nothing happens until the dashboard asks.

const (
	profileChunkSize = 256 << 10 // raw bytes per profile_chunk message
	maxProfileBytes  = 64 << 20  // hard cap of a captured profile
	maxCPUSeconds    = 60
)

// Profile kinds the SDK can capture.
var profileKinds = map[string]bool{"cpu": true, "heap": true, "goroutine": true, "mutex": true, "block": true}

// profileMax and profileCount are variables so tests can shrink the cap and
// fake an app without contention events.
var (
	profileMax   = maxProfileBytes
	profileCount = func(p *pprof.Profile) int { return p.Count() }
)

// profileBusy lets one capture run at a time in the process: a second CPU
// profile cannot run anyway, and captures cost CPU.
var profileBusy atomic.Bool

// capLimit errors once more than max bytes were written.
type capLimit struct {
	buf      bytes.Buffer
	max      int
	exceeded bool
}

func (w *capLimit) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.max {
		w.exceeded = true
		return 0, errors.New("profile too large")
	}
	return w.buf.Write(p)
}

// captureProfile returns a gzip-compressed pprof protobuf of the given kind.
// seconds only matters for "cpu" (1 to 60). It never panics.
func captureProfile(ctx context.Context, kind string, seconds int) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("profile panicked: %v", r)
		}
	}()
	if !profileKinds[kind] {
		return nil, fmt.Errorf("unknown profile kind %q (cpu, heap, goroutine, mutex or block)", kind)
	}
	if kind == "cpu" && (seconds < 1 || seconds > maxCPUSeconds) {
		return nil, fmt.Errorf("seconds must be between 1 and %d", maxCPUSeconds)
	}
	if !profileBusy.CompareAndSwap(false, true) {
		return nil, errors.New("a profile capture is already running in this process")
	}
	defer profileBusy.Store(false)
	w := &capLimit{max: profileMax}
	if kind == "cpu" {
		if err := pprof.StartCPUProfile(w); err != nil {
			return nil, fmt.Errorf("cpu profiling is already in use in this process: %v", err)
		}
		t := time.NewTimer(time.Duration(seconds) * time.Second)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
		}
		pprof.StopCPUProfile()
		if err := ctx.Err(); err != nil {
			return nil, errors.New("capture cancelled")
		}
	} else {
		p := pprof.Lookup(kind)
		if p == nil {
			return nil, fmt.Errorf("profile %q is not available", kind)
		}
		if (kind == "mutex" || kind == "block") && profileCount(p) == 0 {
			hint := "runtime.SetMutexProfileFraction(5)"
			if kind == "block" {
				hint = "runtime.SetBlockProfileRate(1000)"
			}
			return nil, fmt.Errorf("no %s events recorded: the app must call %s at startup (it is off by default)", kind, hint)
		}
		_ = p.WriteTo(w, 0)
	}
	if w.exceeded {
		return nil, fmt.Errorf("profile is larger than the limit of %d bytes", profileMax)
	}
	return w.buf.Bytes(), nil
}

// profileCall runs one profile_call from the daemon and streams the answer.
func (c *client) profileCall(ctx context.Context, m inMsg) {
	defer c.wg.Done()
	send := func(msg map[string]any) bool {
		select {
		case c.out <- mustJSON(msg):
			return true
		case <-ctx.Done():
			return false
		}
	}
	data, err := captureProfile(ctx, m.Kind, m.Seconds)
	if err != nil {
		send(map[string]any{"type": "profile_error", "id": m.ID, "message": err.Error()})
		return
	}
	streamProfile(m.ID, data, send)
}

// streamProfile sends data as profile_chunk messages of profileChunkSize bytes
// (at least one, so an empty profile still ends with a "last" chunk).
func streamProfile(id string, data []byte, send func(map[string]any) bool) {
	n := max((len(data)+profileChunkSize-1)/profileChunkSize, 1)
	for seq := 0; seq < n; seq++ {
		lo, hi := seq*profileChunkSize, min((seq+1)*profileChunkSize, len(data))
		if !send(map[string]any{"type": "profile_chunk", "id": id, "seq": seq,
			"data": base64.StdEncoding.EncodeToString(data[lo:hi]), "last": seq == n-1}) {
			return
		}
	}
}
