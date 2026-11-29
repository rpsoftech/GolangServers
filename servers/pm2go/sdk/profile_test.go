package sdk

import (
	"bytes"
	"context"
	"encoding/base64"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/pprof/profile"
)

// collectProfile sends profile_call to the app and returns the reassembled
// bytes, or the profile_error message.
func collectProfile(t *testing.T, f *fakeDaemon, id, kind string, seconds int) ([]byte, string) {
	t.Helper()
	f.send(map[string]any{"type": "profile_call", "id": id, "kind": kind, "seconds": seconds})
	var out []byte
	next := 0
	for {
		select {
		case m := <-f.lines:
			if m["id"] != id {
				continue
			}
			switch m["type"] {
			case "profile_error":
				return nil, m["message"].(string)
			case "profile_chunk":
				if int(m["seq"].(float64)) != next {
					t.Fatalf("chunk %v, want %d", m["seq"], next)
				}
				next++
				b, err := base64.StdEncoding.DecodeString(m["data"].(string))
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, b...)
				if m["last"] == true {
					return out, ""
				}
			}
		case <-time.After(120 * time.Second):
			t.Fatal("no profile answer")
		}
	}
}

func startApp(t *testing.T) *fakeDaemon {
	reset(t)
	f := newFakeDaemon(t)
	Init(WithSocket(f.path), fast)
	f.next("hello")
	return f
}

func TestProfileKindsReturnValidPprof(t *testing.T) {
	f := startApp(t)
	oldM := runtime.SetMutexProfileFraction(1)
	runtime.SetBlockProfileRate(1)
	defer func() { runtime.SetMutexProfileFraction(oldM); runtime.SetBlockProfileRate(0) }()
	// a little contention so the mutex and block profiles have events
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				mu.Lock()
				time.Sleep(50 * time.Microsecond)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	stop := make(chan struct{})
	go func() { // burn CPU while the cpu profile runs
		for {
			select {
			case <-stop:
				return
			default:
				_ = strings.Repeat("x", 1000)
			}
		}
	}()
	defer close(stop)
	for _, kind := range []string{"cpu", "heap", "goroutine", "mutex", "block"} {
		data, errText := collectProfile(t, f, "id-"+kind, kind, 1)
		if errText != "" {
			t.Fatalf("%s: %s", kind, errText)
		}
		p, err := profile.Parse(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: not a pprof profile: %v", kind, err)
		}
		if len(p.SampleType) == 0 {
			t.Fatalf("%s: no sample types", kind)
		}
		if kind == "heap" && len(p.SampleType) < 4 {
			t.Fatalf("heap sample types: %v", p.SampleType)
		}
	}
}

func TestProfileErrors(t *testing.T) {
	f := startApp(t)
	if _, e := collectProfile(t, f, "k", "bogus", 1); !strings.Contains(e, "unknown profile kind") {
		t.Fatalf("bogus kind: %q", e)
	}
	for _, s := range []int{0, 61, -1} {
		if _, e := collectProfile(t, f, "s", "cpu", s); !strings.Contains(e, "between 1 and 60") {
			t.Fatalf("seconds %d: %q", s, e)
		}
	}
	// size cap
	old := profileMax
	profileMax = 10
	_, e := collectProfile(t, f, "cap", "heap", 0)
	profileMax = old
	if !strings.Contains(e, "larger than the limit") {
		t.Fatalf("cap: %q", e)
	}
	// mutex and block profiling are off: the error says how to switch them on
	oldCount := profileCount
	profileCount = func(*pprof.Profile) int { return 0 }
	defer func() { profileCount = oldCount }()
	if _, e := collectProfile(t, f, "m", "mutex", 0); !strings.Contains(e, "SetMutexProfileFraction") {
		t.Fatalf("mutex hint: %q", e)
	}
	if _, e := collectProfile(t, f, "b", "block", 0); !strings.Contains(e, "SetBlockProfileRate") {
		t.Fatalf("block hint: %q", e)
	}
}

func TestProfileOneAtATime(t *testing.T) {
	f := startApp(t)
	profileBusy.Store(true) // another capture is running
	_, e := collectProfile(t, f, "busy", "heap", 0)
	profileBusy.Store(false)
	if !strings.Contains(e, "already running") {
		t.Fatalf("busy: %q", e)
	}
	if _, e := collectProfile(t, f, "free", "heap", 0); e != "" {
		t.Fatalf("after the busy flag cleared: %q", e)
	}
}

func TestProfileCancelledWithTheSDK(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := captureProfile(ctx, "cpu", 60); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("cancelled capture: %v", err)
	}
	if profileBusy.Load() {
		t.Fatal("busy flag left set")
	}
}

func TestStreamProfileChunks(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), (profileChunkSize*5/2)/16) // 2.5 chunks
	var got []map[string]any
	streamProfile("x", data, func(m map[string]any) bool { got = append(got, m); return true })
	if len(got) != 3 {
		t.Fatalf("%d chunks", len(got))
	}
	var joined []byte
	for i, m := range got {
		if m["seq"] != i || m["last"] != (i == 2) || m["id"] != "x" {
			t.Fatalf("chunk %d: %v", i, m["seq"])
		}
		b, _ := base64.StdEncoding.DecodeString(m["data"].(string))
		if len(b) > profileChunkSize {
			t.Fatalf("chunk %d has %d bytes", i, len(b))
		}
		if len(m["data"].(string)) > maxLine/2 {
			t.Fatalf("encoded chunk is %d bytes, too close to the line limit", len(m["data"].(string)))
		}
		joined = append(joined, b...)
	}
	if !bytes.Equal(joined, data) {
		t.Fatal("reassembled bytes differ")
	}
	got = nil
	streamProfile("e", nil, func(m map[string]any) bool { got = append(got, m); return true })
	if len(got) != 1 || got[0]["last"] != true {
		t.Fatalf("empty profile: %v", got)
	}
}
