package trace

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The overhead benchmark: the same handler behind a real loopback HTTP server,
// bare and wrapped by the middleware, at the default sampling rate (10 percent)
// with the default slow threshold. The handler does what a typical request
// does: two child spans and a small response. Compare ns/op of the two:
//
//	go test -run XXX -bench Overhead -benchtime 3s -count 5 ./servers/pm2go/sdk/trace
func benchHandler() http.Handler {
	body := strings.Repeat("x", 512)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, s1 := StartSpan(r.Context(), "db.query", A("op", "SELECT"))
		s1.End()
		_, s2 := StartSpan(ctx, "cache.get")
		s2.End()
		io.WriteString(w, body)
	})
}

func benchServer(b *testing.B, h http.Handler) {
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	defer client.CloseIdleConnections()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := client.Get(srv.URL + "/x")
			if err != nil {
				b.Error(err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	})
}

func BenchmarkOverheadBare(b *testing.B) { benchServer(b, benchHandler()) }

func BenchmarkOverheadTraced(b *testing.B) {
	c := newCollector()
	c.active = func() bool { return true }
	c.publish = func([]byte) bool { return true }
	c.configure(WithFlushInterval(2*time.Second), WithStatsInterval(10*time.Second)) // defaults: 10 % sampling, 1 s slow
	defer c.shutdown()
	benchServer(b, c.middleware(benchHandler()))
}

// The cost of the middleware alone, without the network.
func BenchmarkMiddlewareOnly(b *testing.B) {
	c := newCollector()
	c.active = func() bool { return true }
	c.publish = func([]byte) bool { return true }
	defer c.shutdown()
	h := c.middleware(benchHandler())
	req := httptest.NewRequest("GET", "/x", nil)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			h.ServeHTTP(discardWriter{}, req)
		}
	})
}

type discardWriter struct{}

func (discardWriter) Header() http.Header         { return http.Header{} }
func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriter) WriteHeader(int)             {}

// BenchmarkHandlerOnly is the same handler without the middleware, as the baseline of MiddlewareOnly.
func BenchmarkHandlerOnly(b *testing.B) {
	h := benchHandler()
	req := httptest.NewRequest("GET", "/x", nil)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			h.ServeHTTP(discardWriter{}, req)
		}
	})
}
