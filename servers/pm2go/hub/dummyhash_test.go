package hub

import (
	"strings"
	"testing"
)

// The dummy hash must not be made at program start: it costs 64 MiB and four
// threads, and every pm2go command links this package. It is made on first use.
func TestDummyHashIsMadeOnDemand(t *testing.T) {
	h := dummyHash()
	if !strings.HasPrefix(h, "$argon2id$") {
		t.Fatalf("dummy hash = %q", h)
	}
	if verifyPassword(h, "anything") {
		t.Fatal("the dummy hash must not verify a password")
	}
	if dummyHash() != h {
		t.Fatal("the dummy hash changed between calls")
	}
}

// The hub warms the dummy hash when it starts, so a first login with an
// unknown name costs the same as any other. Concurrent first calls share one hash.
func TestDummyHashConcurrentCallsAgree(t *testing.T) {
	const n = 8
	out := make(chan string, n)
	for i := 0; i < n; i++ {
		go func() { out <- dummyHash() }()
	}
	first := <-out
	for i := 1; i < n; i++ {
		if got := <-out; got != first {
			t.Fatal("concurrent callers got different dummy hashes")
		}
	}
}
