package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ByteSize is a size given as a number of bytes or a string such as "512M".
// In JSON and YAML both 536870912 and "512M" are accepted; it is kept as a string.
type ByteSize string

func (b *ByteSize) UnmarshalJSON(data []byte) error {
	var n json.Number
	if err := json.Unmarshal(data, &n); err == nil {
		*b = ByteSize(n.String())
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return errors.New("memory_limit must be a size such as 512M or a number of bytes")
	}
	*b = ByteSize(strings.TrimSpace(s))
	return nil
}

// ParseByteSize parses "512M", "2G", "1.5G", "512MB", "512MiB", "100k" or a
// plain number of bytes. Units are powers of 1024 (K, M, G, T), case-insensitive.
func ParseByteSize(s string) (int64, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return 0, errors.New("empty size")
	}
	mult := float64(1)
	for _, u := range []struct {
		suffix string
		mult   float64
	}{{"kib", 1 << 10}, {"mib", 1 << 20}, {"gib", 1 << 30}, {"tib", 1 << 40},
		{"kb", 1 << 10}, {"mb", 1 << 20}, {"gb", 1 << 30}, {"tb", 1 << 40},
		{"k", 1 << 10}, {"m", 1 << 20}, {"g", 1 << 30}, {"t", 1 << 40}, {"b", 1}} {
		if strings.HasSuffix(t, u.suffix) {
			t = strings.TrimSpace(strings.TrimSuffix(t, u.suffix))
			mult = u.mult
			break
		}
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid size %q (use bytes or a number with K, M, G or T)", s)
	}
	if v <= 0 {
		return 0, fmt.Errorf("size %q must be greater than zero", s)
	}
	n := v * mult
	if n >= math.MaxInt64 {
		return 0, fmt.Errorf("size %q is too large", s)
	}
	return int64(n), nil
}

// MemoryLimitBytes is memory_limit in bytes, 0 when unset.
func (c AppConfig) MemoryLimitBytes() (int64, error) {
	if c.MemoryLimit == "" {
		return 0, nil
	}
	n, err := ParseByteSize(string(c.MemoryLimit))
	if err != nil {
		return 0, fmt.Errorf("memory_limit: %w", err)
	}
	return n, nil
}

// HasLimits reports whether any cgroup limit is configured.
func (c AppConfig) HasLimits() bool {
	return c.MemoryLimit != "" || c.CPULimit != 0 || c.PidsLimit != 0
}

// ValidateLimits checks memory_limit, cpu_limit and pids_limit.
func (c AppConfig) ValidateLimits() error {
	if _, err := c.MemoryLimitBytes(); err != nil {
		return err
	}
	if c.CPULimit < 0 || math.IsNaN(c.CPULimit) || math.IsInf(c.CPULimit, 0) || (c.CPULimit != 0 && c.CPULimit < 0.01) || c.CPULimit > 4096 {
		return fmt.Errorf("cpu_limit %v must be a number of cores between 0.01 and 4096", c.CPULimit)
	}
	if c.PidsLimit < 0 {
		return fmt.Errorf("pids_limit %d must be greater than zero", c.PidsLimit)
	}
	return nil
}

// LimitInfo is the cgroup view of one process: current memory and how often a
// limit was hit since the daemon started supervising it.
type LimitInfo struct {
	MemoryCurrent int64  `json:"memory_current"`   // bytes in the cgroup now, 0 when not running
	OOMKills      int64  `json:"oom_kills"`        // memory.events oom_kill
	Throttled     int64  `json:"throttled"`        // cpu.stat nr_throttled
	ThrottledMs   int64  `json:"throttled_ms"`     // cpu.stat throttled_usec in ms
	Cgroup        string `json:"cgroup,omitempty"` // path of the leaf cgroup
}
