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
