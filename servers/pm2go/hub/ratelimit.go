package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rate limits for the /api/ routes (docs/knowledge-base/pm2go-security.md).
//
// Every request is counted twice: per client address (the same address logic
// as the access log, so PMGO_TRUST_PROXY applies) and, for requests that carry
// a Bearer token, per token. Three classes have their own budget: login, writes
// (any method except GET, HEAD and OPTIONS) and reads. A budget is a token
// bucket: it holds up to `burst` requests and refills `perMin` per minute.
// Agents (/agent/...), /healthz, /metrics and the UI files are not limited.

// limitClass is one budget: perMin requests per minute, bursts up to burst.
type limitClass struct {
	perMin float64
	burst  float64
}

// rateConfig holds the budgets. A nil *rateConfig or Off means no limiting.
type rateConfig struct {
	Off                bool
	Read, Write, Login limitClass
}

const (
	envRateLimit = "PMGO_RATE_LIMIT" // "off", "0" or "false" switches all limits off
	envRateRead  = "PMGO_RATE_LIMIT_READ"
	envRateWrite = "PMGO_RATE_LIMIT_WRITE"
	envRateLogin = "PMGO_RATE_LIMIT_LOGIN"
)

func defaultRateConfig() rateConfig {
	return rateConfig{
		Read:  limitClass{perMin: 600, burst: 150},
		Write: limitClass{perMin: 120, burst: 30},
		Login: limitClass{perMin: 20, burst: 10},
	}
}

// rateConfigFromEnv reads the switches. A value that is not a positive whole
// number keeps the default and is reported in the returned problems.
func rateConfigFromEnv(get func(string) string) (rateConfig, []string) {
	c := defaultRateConfig()
	var problems []string
	switch strings.ToLower(strings.TrimSpace(get(envRateLimit))) {
	case "off", "0", "false", "no":
		c.Off = true
	}
	set := func(name string, cl *limitClass, burstDiv float64) {
		v := strings.TrimSpace(get(name))
		if v == "" {
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			problems = append(problems, fmt.Sprintf("%s=%q is not a positive whole number of requests per minute, keeping %v", name, v, cl.perMin))
			return
		}
		cl.perMin = float64(n)
		cl.burst = math.Max(1, math.Floor(float64(n)/burstDiv))
	}
	set(envRateRead, &c.Read, 4)
	set(envRateWrite, &c.Write, 4)
	set(envRateLogin, &c.Login, 2)
	return c, problems
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

// rateLimiter is a set of token buckets keyed by string.
type rateLimiter struct {
	now func() time.Time

	mu      sync.Mutex
	buckets map[string]*tokenBucket
	max     int
}

func newRateLimiter(now func() time.Time) *rateLimiter {
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{now: now, buckets: map[string]*tokenBucket{}, max: 20000}
}

// allow takes one request from the bucket of key. When the bucket is empty it
// returns false and how long until a request is allowed again.
func (l *rateLimiter) allow(key string, c limitClass) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		l.makeRoom(now, c)
		b = &tokenBucket{tokens: c.burst, last: now}
		l.buckets[key] = b
	}
	if el := now.Sub(b.last); el > 0 {
		b.tokens = math.Min(c.burst, b.tokens+el.Minutes()*c.perMin)
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / c.perMin * float64(time.Minute))
	return false, wait
}

// makeRoom keeps the table bounded when many addresses or bad tokens show up:
// drop buckets idle for 10 minutes first (they are full again), then any.
func (l *rateLimiter) makeRoom(now time.Time, c limitClass) {
	if len(l.buckets) < l.max {
		return
	}
	for k, b := range l.buckets {
		if now.Sub(b.last) > 10*time.Minute {
			delete(l.buckets, k)
		}
	}
	for k := range l.buckets {
		if len(l.buckets) < l.max {
			break
		}
		delete(l.buckets, k)
	}
}

func isWriteMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

// rateClass names the budget a request counts against.
func rateClass(r *http.Request) string {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/login":
		return "login"
	case isWriteMethod(r.Method):
		return "write"
	}
	return "read"
}

func (c rateConfig) class(name string) limitClass {
	switch name {
	case "login":
		return c.Login
	case "write":
		return c.Write
	}
	return c.Read
}

// tokenKey identifies a Bearer credential without keeping the secret itself.
func tokenKey(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.TrimPrefix(h, "Bearer ")))
	return "tok:" + hex.EncodeToString(sum[:8])
}

// rateLimit wraps next with the limits. trust is the PMGO_TRUST_PROXY setting.
func rateLimit(cfg rateConfig, trust bool, now func() time.Time, next http.Handler) http.Handler {
	if cfg.Off {
		return next
	}
	lim := newRateLimiter(now)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		class := rateClass(r)
		c := cfg.class(class)
		keys := []string{"ip:" + clientIP(r, trust) + "|" + class}
		if t := tokenKey(r); t != "" {
			keys = append(keys, t+"|"+class)
		}
		for _, k := range keys {
			if ok, wait := lim.allow(k, c); !ok {
				secs := int(math.Ceil(wait.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				httpErr(w, http.StatusTooManyRequests, "rate limit exceeded, retry in "+strconv.Itoa(secs)+" s")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// rateConfigFromProcessEnv is rateConfigFromEnv on the real environment; the
// problems are logged once.
func rateConfigFromProcessEnv() rateConfig {
	c, problems := rateConfigFromEnv(os.Getenv)
	for _, p := range problems {
		slog.Warn("rate limit setting ignored: " + p)
	}
	return c
}

// rates returns the limits of this API: the test override or the environment.
func (a *API) rates() rateConfig {
	if a.limitCfg != nil {
		return *a.limitCfg
	}
	return rateConfigFromProcessEnv()
}
