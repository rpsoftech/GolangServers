// Package hub is the web dashboard server: it accepts agent connections,
// stores metrics and events, evaluates alert rules and notifies Telegram.
package hub

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Config is stored in <home>/config.json. Secrets are generated on first run.
type Config struct {
	Listen        string `json:"listen"`
	AdminPassword string `json:"admin_password"`
	AgentKey      string `json:"agent_key"`
	SessionSecret string `json:"session_secret"`
	RetentionDays int    `json:"retention_days"`
	// Stored process logs (logs.db), see docs/knowledge-base/pm2go-log-search.md. Zero = default
	// (3 days, 512 MB, 500 lines/s per process). Logs can hold secrets: keep retention short.
	LogRetentionDays int `json:"log_retention_days,omitempty"`
	LogMaxMB         int `json:"log_max_mb,omitempty"`
	LogRatePerSec    int `json:"log_rate_per_sec,omitempty"`
	// Stored profiles (pm2go-profiling.md): keep at most this many, none older than this many days.
	// Zero = default (100 profiles, 14 days). Profiles can contain sensitive data.
	ProfileMaxCount int `json:"profile_max_count,omitempty"`
	ProfileMaxDays  int `json:"profile_max_days,omitempty"`
	// Optional built-in TLS; command line flags override these.
	TLSCert    string `json:"tls_cert,omitempty"`
	TLSKey     string `json:"tls_key,omitempty"`
	ACMEDomain string `json:"acme_domain,omitempty"`
	ACMEHTTP   string `json:"acme_http,omitempty"`
	// PublicURL is the address users reach the dashboard at (https://hub.example.com), optional.
	PublicURL string `json:"public_url,omitempty"`
	// MetricsListen is an extra listener that serves only GET /metrics (pm2go-metrics.md), for example
	// 127.0.0.1:9109. Loopback needs no token; another address needs MetricsListenForce and then a token.
	MetricsListen      string `json:"metrics_listen,omitempty"`
	MetricsListenForce bool   `json:"metrics_listen_force,omitempty"`
	// TrustProxy is set from --trust-proxy / PMGO_TRUST_PROXY at start, never read from the file.
	TrustProxy bool `json:"-"`
}

// Home is $PMGO_HUB_HOME or ~/.pm2go-hub.
func Home() string {
	if h := os.Getenv("PMGO_HUB_HOME"); h != "" {
		return h
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "pm2go-hub")
	}
	return filepath.Join(u, ".pm2go-hub")
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// LoadConfig reads the config, creating it with fresh secrets when absent.
// created reports whether a new file was written.
func LoadConfig(home string) (cfg Config, created bool, err error) {
	path := filepath.Join(home, "config.json")
	b, err := os.ReadFile(path)
	if err == nil {
		if bad, uerr := unknownKeys(b); uerr == nil && len(bad) > 0 {
			return cfg, false, fmt.Errorf("%s: %s (run pm2go hub --check-config for every problem)", path, unknownKeyMessage(bad[0]))
		}
		if err = json.Unmarshal(b, &cfg); err != nil {
			return cfg, false, err
		}
	} else if !os.IsNotExist(err) {
		return cfg, false, err
	} else {
		created = true
	}
	dirty := created
	set := func(p *string, v string) {
		if *p == "" {
			*p, dirty = v, true
		}
	}
	set(&cfg.Listen, ":8080")
	set(&cfg.AdminPassword, randHex(8))
	set(&cfg.AgentKey, randHex(16))
	set(&cfg.SessionSecret, randHex(32))
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays, dirty = 7, true
	}
	if dirty {
		if err := os.MkdirAll(home, 0o700); err != nil {
			return cfg, created, err
		}
		out, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(path, out, 0o600); err != nil {
			return cfg, created, err
		}
	}
	return cfg, created, nil
}
