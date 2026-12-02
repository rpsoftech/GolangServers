// Package envcheck collects configuration problems so a program can report all
// of them at once at startup instead of failing on the first one.
package envcheck

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Checker accumulates problems. The zero value is ready to use.
type Checker struct{ problems []string }

// Addf records one problem.
func (c *Checker) Addf(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

// Problems returns the recorded problems.
func (c *Checker) Problems() []string { return append([]string(nil), c.problems...) }

// Err returns nil when nothing was recorded, else one error listing every problem.
func (c *Checker) Err() error {
	if len(c.problems) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d configuration problem(s):", len(c.problems))
	for _, p := range c.problems {
		b.WriteString("\n  - " + p)
	}
	return errors.New(b.String())
}

// Required records a problem when value is empty.
func (c *Checker) Required(name, value string) {
	if strings.TrimSpace(value) == "" {
		c.Addf("%s is required", name)
	}
}

// ListenAddr checks a host:port listen address ("" is accepted: use Required for that).
func (c *Checker) ListenAddr(name, addr string) {
	if addr == "" {
		return
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		c.Addf("%s %q is not a valid listen address (want host:port or :port): %v", name, addr, err)
		return
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		c.Addf("%s %q has an invalid port %q", name, addr, port)
	}
}

// URL checks that value (when not empty) is an absolute URL with one of the schemes.
func (c *Checker) URL(name, value string, schemes ...string) {
	if value == "" {
		return
	}
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.Scheme == "" {
		c.Addf("%s is not a valid absolute URL", name)
		return
	}
	if len(schemes) > 0 {
		ok := false
		for _, s := range schemes {
			ok = ok || u.Scheme == s
		}
		if !ok {
			c.Addf("%s must use %s, not %q", name, strings.Join(schemes, " or "), u.Scheme)
		}
	}
}

// ReadableFile checks that path (when not empty) is a readable regular file.
func (c *Checker) ReadableFile(name, path string) {
	if path == "" {
		return
	}
	st, err := os.Stat(path)
	if err != nil {
		c.Addf("%s %q: %v", name, path, err)
		return
	}
	if st.IsDir() {
		c.Addf("%s %q is a directory, not a file", name, path)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		c.Addf("%s %q is not readable: %v", name, path, err)
		return
	}
	f.Close()
}

// IntRange checks lo <= v <= hi. Zero means "use the default" and is accepted
// when zeroOK is true.
func (c *Checker) IntRange(name string, v, lo, hi int, zeroOK bool) {
	if v == 0 && zeroOK {
		return
	}
	if v < lo || v > hi {
		c.Addf("%s is %d, allowed range is %d to %d", name, v, lo, hi)
	}
}

// DurationRange checks lo <= d <= hi.
func (c *Checker) DurationRange(name string, d, lo, hi time.Duration) {
	if d < lo || d > hi {
		c.Addf("%s is %s, allowed range is %s to %s", name, d, lo, hi)
	}
}

// Pair records a problem when exactly one of two related settings is set.
func (c *Checker) Pair(nameA, a, nameB, b string) {
	if (a == "") != (b == "") {
		c.Addf("%s and %s must be set together", nameA, nameB)
	}
}
