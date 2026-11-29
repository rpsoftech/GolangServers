package envcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAllProblemsAtOnce(t *testing.T) {
	var c Checker
	c.Required("name", "")
	c.ListenAddr("listen", "nonsense")
	c.ListenAddr("listen2", ":99999")
	c.URL("public_url", "htp//bad")
	c.URL("hook", "ftp://x.example", "http", "https")
	c.ReadableFile("cert", filepath.Join(t.TempDir(), "missing.pem"))
	c.IntRange("retention", 9999, 1, 365, true)
	c.DurationRange("interval", time.Millisecond, time.Second, time.Hour)
	c.Pair("tls_cert", "a", "tls_key", "")
	err := c.Err()
	if err == nil {
		t.Fatal("expected error")
	}
	if len(c.Problems()) != 9 {
		t.Fatalf("want 9 problems, got %d: %v", len(c.Problems()), err)
	}
	for _, want := range []string{"name is required", "not a valid listen address", "invalid port", "public_url", "must use http or https", "missing.pem", "retention is 9999", "interval is", "must be set together"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestValidPasses(t *testing.T) {
	f := filepath.Join(t.TempDir(), "a.pem")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var c Checker
	c.Required("n", "x")
	c.ListenAddr("l", ":8080")
	c.ListenAddr("l", "127.0.0.1:0")
	c.ListenAddr("l", "")
	c.URL("u", "https://example.com/x", "https")
	c.URL("u", "")
	c.ReadableFile("f", f)
	c.ReadableFile("f", "")
	c.IntRange("r", 0, 1, 5, true)
	c.IntRange("r", 3, 1, 5, false)
	c.Pair("a", "", "b", "")
	if err := c.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestDirectoryNotFile(t *testing.T) {
	var c Checker
	c.ReadableFile("cert", t.TempDir())
	if c.Err() == nil {
		t.Fatal("directory accepted")
	}
}
