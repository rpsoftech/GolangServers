package hub

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

type atomicBool struct{ v atomic.Bool }

func (b *atomicBool) Set(v bool) { b.v.Store(v) }
func (b *atomicBool) Get() bool  { return b.v.Load() }

type atomicCounter struct {
	mu sync.Mutex
	m  map[string]int
}

func (c *atomicCounter) Add(k string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]int{}
	}
	c.m[k]++
}

func (c *atomicCounter) Get(k string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[k]
}

func newCountingServer(t *testing.T, c *atomicCounter) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.Add(r.URL.Path) }))
	t.Cleanup(srv.Close)
	return srv
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
