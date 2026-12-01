package hub

import (
	"regexp"
	"strings"
	"testing"
)

var fingerprintShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

// FuzzFingerprint checks the error-line fingerprint on arbitrary text, invalid
// UTF-8 included: no panic, always 16 hex digits, deterministic. Lines that
// differ only in digits (ids, counters, ports) must group together.
func FuzzFingerprint(f *testing.F) {
	for _, s := range []string{
		"", "ERROR something failed", "panic: runtime error: index out of range [5] with length 3",
		"2026-01-02T03:04:05.678Z fatal: cannot open \"/var/x\"", "2026/01/02 03:04:05 error 0xdeadbeefcafe", "error 12345",
		"   \t spaced   error   line ", "\xff\xfe invalid utf8 error", strings.Repeat("error ", 200),
		"'quoted' and \"double\" error 3.14 deadbeef", "Traceback (most recent call last):", "\x00\x01 error",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		fp := Fingerprint(line)
		if !fingerprintShape.MatchString(fp) {
			t.Fatalf("fingerprint %q of %q has the wrong shape", fp, line)
		}
		if fp != Fingerprint(line) {
			t.Fatalf("fingerprint of %q is not deterministic", line)
		}
		if IsErrorLine(line) != IsErrorLine(line) {
			t.Fatal("IsErrorLine is not deterministic")
		}
		// A number in a line that has no other digits is replaced, so changing it keeps the fingerprint.
		if !strings.ContainsAny(line, "0123456789") {
			if a, b := Fingerprint(line+" 17"), Fingerprint(line+" 98765"); a != b {
				t.Fatalf("lines differing only in a number group apart: %q", line)
			}
		}
	})
}
