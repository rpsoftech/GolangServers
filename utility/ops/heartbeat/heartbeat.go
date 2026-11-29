// Package heartbeat implements a dead man's switch client: it calls a push URL
// of an outside monitor (for example an Uptime Kuma push monitor) on an
// interval, only while a health function reports ok. When the pings stop, the
// outside monitor raises the alarm. The URL carries a token, so it is never
// logged: only the host appears in logs and errors.
package heartbeat

import (
	"context"
	"errors"
	"log/slog"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Defaults.
const (
	DefaultInterval = 60 * time.Second
	DefaultTimeout  = 10 * time.Second
	DefaultJitter   = 0.1
)

// Client sends heartbeats. Fields must be set before Run or Beat.
type Client struct {
	URL      string        // push URL; empty = disabled
	Method   string        // GET (default) or POST
	Interval time.Duration // default 60s
	Jitter   float64       // fraction of Interval added at random, default 0.1
	Timeout  time.Duration // per request, default 10s
	// Healthy decides whether a ping is sent. nil = always. The string is the
	// reason shown in Status when not healthy.
	Healthy func() (bool, string)
	Logger  *slog.Logger
	HTTP    *http.Client
	// Test hooks.
	After func(time.Duration) <-chan time.Time // default time.After
	Rand  func() float64                       // default rand.Float64
	Now   func() time.Time                     // default time.Now

	mu   sync.Mutex
	stat Status
}

// Status is the heartbeat state for dashboards. It never contains the URL.
type Status struct {
	Configured bool      `json:"configured"`
	Host       string    `json:"host,omitempty"`
	LastOK     time.Time `json:"last_ok,omitempty"`
	LastError  string    `json:"last_error,omitempty"`
	LastErrAt  time.Time `json:"last_error_at,omitempty"`
	Skipped    string    `json:"skipped,omitempty"` // why the last beat was not sent (unhealthy)
	Sent       int64     `json:"sent"`
}

// Host returns the host of a push URL, or "" when it does not parse.
func Host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// Validate checks a push URL: absolute http or https with a host.
func Validate(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("heartbeat URL must be an absolute http or https URL")
	}
	return nil
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) interval() time.Duration {
	if c.Interval > 0 {
		return c.Interval
	}
	return DefaultInterval
}

// Status returns a copy of the current state.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.stat
	s.Configured = c.URL != ""
	s.Host = Host(c.URL)
	return s
}

// scrub removes everything secret about the URL from an error text.
func scrub(raw string, err error) string {
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		msg = ue.Err.Error()
	}
	u, perr := url.Parse(raw)
	for _, s := range []string{raw} {
		msg = strings.ReplaceAll(msg, s, "<heartbeat url>")
	}
	if perr == nil {
		for _, s := range []string{u.RawQuery, strings.Trim(u.Path, "/"), u.User.String()} {
			if len(s) >= 3 {
				msg = strings.ReplaceAll(msg, s, "<redacted>")
			}
		}
	}
	return msg
}

// Beat sends one heartbeat if the health function allows it. It returns nil
// when nothing was sent because the client is unhealthy or disabled.
func (c *Client) Beat(ctx context.Context) error {
	if c.URL == "" {
		return nil
	}
	if c.Healthy != nil {
		if ok, why := c.Healthy(); !ok {
			c.mu.Lock()
			c.stat.Skipped = why
			if c.stat.Skipped == "" {
				c.stat.Skipped = "unhealthy"
			}
			c.mu.Unlock()
			if c.Logger != nil {
				c.Logger.Warn("heartbeat not sent: hub is not healthy", "reason", why, "host", Host(c.URL))
			}
			return nil
		}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	method := c.Method
	if method == "" {
		method = http.MethodGet
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, method, c.URL, nil)
	if err != nil {
		return c.fail(errors.New(scrub(c.URL, err)))
	}
	cl := c.HTTP
	if cl == nil {
		cl = http.DefaultClient
	}
	resp, err := cl.Do(req)
	if err != nil {
		return c.fail(errors.New(scrub(c.URL, err)))
	}
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return c.fail(errors.New("monitor answered HTTP " + resp.Status))
	}
	c.mu.Lock()
	c.stat.LastOK = c.now()
	c.stat.LastError = ""
	c.stat.Skipped = ""
	c.stat.Sent++
	c.mu.Unlock()
	return nil
}

func (c *Client) fail(err error) error {
	c.mu.Lock()
	c.stat.LastError = err.Error()
	c.stat.LastErrAt = c.now()
	c.mu.Unlock()
	if c.Logger != nil {
		c.Logger.Warn("heartbeat failed", "host", Host(c.URL), "error", err.Error())
	}
	return err
}

// Delay is the wait before the next beat: Interval plus up to Jitter of it.
func (c *Client) Delay() time.Duration {
	iv := c.interval()
	j := c.Jitter
	if j == 0 {
		j = DefaultJitter
	}
	r := rand.Float64
	if c.Rand != nil {
		r = c.Rand
	}
	return iv + time.Duration(float64(iv)*j*r())
}

// Run beats until ctx ends: one beat at once, then one per Delay.
func (c *Client) Run(ctx context.Context) {
	if c.URL == "" {
		return
	}
	after := c.After
	if after == nil {
		after = time.After
	}
	for {
		_ = c.Beat(ctx)
		select {
		case <-ctx.Done():
			return
		case <-after(c.Delay()):
		}
	}
}
