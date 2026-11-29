package heartbeat

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bytes"
)

func TestPingsOnlyWhileHealthy(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	healthy := true
	c := &Client{URL: srv.URL + "/api/push/TOKENSECRET", Healthy: func() (bool, string) {
		if healthy {
			return true, ""
		}
		return false, "database unreachable"
	}}
	if err := c.Beat(context.Background()); err != nil || hits.Load() != 1 {
		t.Fatalf("hits=%d err=%v", hits.Load(), err)
	}
	if c.Status().LastOK.IsZero() {
		t.Fatal("last ok not set")
	}
	healthy = false
	_ = c.Beat(context.Background())
	_ = c.Beat(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("pinged while unhealthy: %d", hits.Load())
	}
	if s := c.Status(); s.Skipped != "database unreachable" {
		t.Fatalf("skip reason %q", s.Skipped)
	}
	healthy = true
	_ = c.Beat(context.Background())
	if hits.Load() != 2 || c.Status().Skipped != "" {
		t.Fatal("did not resume")
	}
}

func TestRunUsesFakeClock(t *testing.T) {
	var mu sync.Mutex
	var delays []time.Duration
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	tick := make(chan time.Time)
	c := &Client{URL: srv.URL, Interval: time.Minute, Jitter: 0.5, Rand: func() float64 { return 1 },
		After: func(d time.Duration) <-chan time.Time {
			mu.Lock()
			delays = append(delays, d)
			mu.Unlock()
			return tick
		}}
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	tick <- time.Now() // second beat
	tick <- time.Now() // third beat
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		mu.Lock()
		n := len(delays)
		mu.Unlock()
		if n >= 3 || time.Now().After(deadline) {
			break
		}
	}
	cancel()
	<-done
	if hits.Load() < 3 {
		t.Fatalf("hits %d", hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if delays[0] != 90*time.Second {
		t.Fatalf("delay %v", delays[0])
	}
}

func TestNeverLogsURLPathOrToken(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&buf, nil))
	// closed port: connection error text contains the URL
	c := &Client{URL: "http://127.0.0.1:1/api/push/TOKENSECRET?status=up", Logger: l, Timeout: 2 * time.Second}
	err := c.Beat(context.Background())
	if err == nil {
		t.Fatal("expected failure")
	}
	for _, s := range []string{buf.String(), err.Error(), c.Status().LastError} {
		if strings.Contains(s, "TOKENSECRET") || strings.Contains(s, "status=up") || strings.Contains(s, "/api/push") {
			t.Fatalf("secret leaked: %s", s)
		}
	}
	if !strings.Contains(buf.String(), "127.0.0.1:1") {
		t.Fatalf("host missing: %s", buf.String())
	}
	// unhealthy skip also logs host only
	buf.Reset()
	c.Healthy = func() (bool, string) { return false, "x" }
	_ = c.Beat(context.Background())
	if strings.Contains(buf.String(), "TOKENSECRET") {
		t.Fatal(buf.String())
	}
}

func TestBadStatusAndPost(t *testing.T) {
	var method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.WriteHeader(500)
		io.WriteString(w, "no")
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL + "/tok", Method: "POST"}
	if err := c.Beat(context.Background()); err == nil || method != "POST" {
		t.Fatalf("err=%v method=%s", err, method)
	}
	if c.Status().LastError == "" || c.Status().Host == "" {
		t.Fatal("status")
	}
}

func TestDisabledAndValidate(t *testing.T) {
	c := &Client{}
	if err := c.Beat(context.Background()); err != nil || c.Status().Configured {
		t.Fatal("disabled client must be silent")
	}
	for _, bad := range []string{"", "ftp://x", "/relative", "http://"} {
		if Validate(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if Validate("https://kuma.example.com/api/push/abc") != nil {
		t.Fatal("valid url rejected")
	}
	if d := (&Client{Rand: func() float64 { return 0 }}).Delay(); d != DefaultInterval {
		t.Fatalf("delay %v", d)
	}
}
