package hub

import (
	"bytes"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/rpsoftech/golang-servers/utility/ops/envcheck"
)

// CheckFlags are the start options that take part in the configuration check.
type CheckFlags struct {
	TLS        TLSOptions // after command line flags are applied over config.json
	Listen     string     // effective listen address
	TrustProxy bool
	LogLevel   string
	LogFormat  string
}

// configKeys lists the JSON keys config.json accepts.
func configKeys() map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeOf(Config{})
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			keys[name] = true
		}
	}
	return keys
}

// unknownKeys returns the keys of a config.json document that Config does not know.
func unknownKeys(raw []byte) ([]string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	known := configKeys()
	var bad []string
	for k := range m {
		if !known[k] {
			bad = append(bad, k)
		}
	}
	sort.Strings(bad)
	return bad, nil
}

func unknownKeyMessage(k string) string {
	if k == "trust_proxy" {
		return `config.json key "trust_proxy" is not read from the file: use --trust-proxy or PMGO_TRUST_PROXY=1`
	}
	return fmt.Sprintf("config.json has an unknown key %q (typo?)", k)
}

// CheckConfig validates config.json, the command line flags and the settings
// stored in the database without starting the hub or changing any file. It
// returns every problem it finds.
func CheckConfig(home string, f CheckFlags) []string {
	var c envcheck.Checker
	cfg := Config{}
	path := filepath.Join(home, "config.json")
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if bad, err := unknownKeys(raw); err != nil {
			c.Addf("config.json is not valid JSON: %v", err)
		} else {
			for _, k := range bad {
				c.Addf("%s", unknownKeyMessage(k))
			}
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			var te *json.UnmarshalTypeError
			if errors.As(err, &te) {
				c.Addf("config.json key %q has the wrong type (want %s)", te.Field, te.Type)
			}
		}
	case os.IsNotExist(err):
		// first start creates it with defaults: nothing to check
	default:
		c.Addf("config.json cannot be read: %v", err)
	}
	listen := f.Listen
	if listen == "" {
		listen = cfg.Listen
	}
	if listen == "" {
		listen = ":8080"
	}
	c.ListenAddr("listen address", listen)
	c.IntRange("retention_days", cfg.RetentionDays, 1, 3650, true)
	c.IntRange("log_retention_days", cfg.LogRetentionDays, 1, 3650, true)
	c.IntRange("log_max_mb", cfg.LogMaxMB, 1, 1<<20, true)
	c.IntRange("log_rate_per_sec", cfg.LogRatePerSec, 1, 1_000_000, true)
	c.IntRange("profile_max_count", cfg.ProfileMaxCount, 1, 100_000, true)
	c.IntRange("profile_max_days", cfg.ProfileMaxDays, 1, 3650, true)
	c.URL("public_url", cfg.PublicURL, "http", "https")

	t := f.TLS
	c.Pair("tls_cert (--tls-cert)", t.CertFile, "tls_key (--tls-key)", t.KeyFile)
	if t.CertFile != "" && t.ACMEDomain != "" {
		c.Addf("use either tls_cert/tls_key or acme_domain, not both")
	}
	if t.ACMEHTTP != "" && !t.Enabled() {
		c.Addf("acme_http needs tls_cert/tls_key or acme_domain")
	}
	c.ReadableFile("tls_cert", t.CertFile)
	c.ReadableFile("tls_key", t.KeyFile)
	if t.CertFile != "" && t.KeyFile != "" {
		if _, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile); err != nil {
			c.Addf("tls_cert and tls_key do not form a valid pair: %v", err)
		}
	}
	if d := t.ACMEDomain; d != "" {
		if strings.ContainsAny(d, "/: ") || !strings.Contains(d, ".") {
			c.Addf("acme_domain %q must be a plain host name such as hub.example.com", d)
		}
		if t.ACMEHTTP != "" {
			c.ListenAddr("acme_http", t.ACMEHTTP)
			if _, port, err := net.SplitHostPort(t.ACMEHTTP); err == nil && port != "80" {
				c.Addf("acme_http %q: Let's Encrypt validates over port 80, so the HTTP-01 listener must be reachable on port 80", t.ACMEHTTP)
			}
		}
	}
	if f.TrustProxy && !loopbackAddr(listen) && os.Getenv("PMGO_TRUST_PROXY_ACK") != "1" {
		c.Addf("trust-proxy is on while the hub listens on %s (not loopback): anyone who reaches that port directly can forge X-Forwarded-For. Listen on 127.0.0.1 behind the proxy, or set PMGO_TRUST_PROXY_ACK=1 when a firewall or container network lets only the proxy reach it", listen)
	}
	if _, err := parseLogLevel(f.LogLevel); err != nil {
		c.Addf("log level %q is not valid (use debug, info, warn or error)", f.LogLevel)
	}
	if f.LogFormat != "" && f.LogFormat != "json" && f.LogFormat != "text" {
		c.Addf("log format %q is not valid (use json or text)", f.LogFormat)
	}
	checkStoredSettings(home, &c)
	return c.Problems()
}

// checkStoredSettings reads the alert channels and the operations settings from
// hub.db (read-only, when it exists) and reports invalid ones.
func checkStoredSettings(home string, c *envcheck.Checker) {
	dbPath := filepath.Join(home, "hub.db")
	if _, err := os.Stat(dbPath); err != nil {
		if _, _, kerr := findSecretKey(home); kerr != nil { // a malformed key must not wait for the first start
			c.Addf("%v", kerr)
		}
		return
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return
	}
	defer db.Close()
	// Secret settings are encrypted: check the key first, then read them with it.
	var box *secretBox
	if src, ok, err := findSecretKey(home); err != nil {
		c.Addf("%v", err)
	} else if err := CheckSecretKeyFor(home, dbPath); err != nil {
		c.Addf("%v", err)
	} else if ok {
		box, _ = newSecretBox(src.key)
	}
	get := func(key string, out any) bool {
		var v string
		if err := db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
			return false
		}
		if isSealed(v) && box == nil {
			return false // the key problem is already reported
		}
		raw, err := box.settingJSON(key, v)
		if err != nil {
			c.Addf("stored setting %q: %v", key, err)
			return false
		}
		if err := json.Unmarshal(raw, out); err != nil {
			c.Addf("stored setting %q is not valid JSON: %v", key, err)
			return false
		}
		return true
	}
	var dests []Destination
	if get(settingChannels, &dests) {
		for _, d := range dests {
			if err := d.Validate(); err != nil {
				c.Addf("alert channel %q: %v", d.Name, err)
			}
		}
	}
	var o OpsSettings
	if get(settingOps, &o) {
		if o.HeartbeatURL != "" {
			c.URL("heartbeat_url", o.HeartbeatURL, "http", "https")
		}
		if v := o.HeartbeatInterval; v != 0 && (v < minHeartbeatInterval || v > maxHeartbeatInterval) {
			c.Addf("heartbeat_interval is %d, allowed range is %d to %d seconds", v, minHeartbeatInterval, maxHeartbeatInterval)
		}
		if w := o.HeartbeatWhen; w != "" && w != HeartbeatWhenHealthy && w != HeartbeatWhenAlways {
			c.Addf("heartbeat_when %q must be healthy or always", w)
		}
	}
	// environment fallbacks are checked too: a typo there must not be silent
	for _, name := range []string{"PMGO_HEARTBEAT_URL"} {
		c.URL(name, strings.TrimSpace(os.Getenv(name)), "http", "https")
	}
}

// formatProblems renders the check result for the terminal.
func formatProblems(p []string) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d configuration problem(s):\n", len(p))
	for _, x := range p {
		b.WriteString("  - " + x + "\n")
	}
	return b.String()
}

// checkFlagsFrom merges config.json TLS settings with the command line flags the
// same way Run does, so --check-config judges what a real start would use.
func checkFlagsFrom(listen string, proxy bool, tlsCert, tlsKey, acmeDomain, acmeHTTP, logLevel, logFormat string) CheckFlags {
	cfg, _, _ := readConfigLoose(Home())
	t := TLSOptions{CertFile: cfg.TLSCert, KeyFile: cfg.TLSKey, ACMEDomain: cfg.ACMEDomain, ACMEHTTP: cfg.ACMEHTTP}
	if tlsCert != "" {
		t.CertFile = tlsCert
	}
	if tlsKey != "" {
		t.KeyFile = tlsKey
	}
	if acmeDomain != "" {
		t.ACMEDomain = acmeDomain
	}
	if acmeHTTP != "" {
		t.ACMEHTTP = acmeHTTP
	}
	if listen == "" {
		listen = cfg.Listen
	}
	if logLevel == "" {
		logLevel = os.Getenv("PMGO_LOG_LEVEL")
	}
	if logFormat == "" {
		logFormat = os.Getenv("PMGO_LOG_FORMAT")
	}
	return CheckFlags{TLS: t, Listen: listen, TrustProxy: proxy || os.Getenv("PMGO_TRUST_PROXY") == "1", LogLevel: logLevel, LogFormat: logFormat}
}

// readConfigLoose reads config.json without creating it and without failing on
// problems (CheckConfig reports those).
func readConfigLoose(home string) (cfg Config, ok bool, err error) {
	b, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		return cfg, false, err
	}
	_ = json.Unmarshal(b, &cfg)
	return cfg, true, nil
}

// runCheckConfig implements `pm2go hub --check-config`.
func runCheckConfig(home string, f CheckFlags, out io.Writer) error {
	problems := CheckConfig(home, f)
	if len(problems) == 0 {
		fmt.Fprintln(out, "configuration ok")
		return nil
	}
	fmt.Fprint(out, formatProblems(problems))
	return ErrConfigInvalid
}

// ErrConfigInvalid is returned by --check-config when problems were printed.
var ErrConfigInvalid = errors.New("configuration check failed")
