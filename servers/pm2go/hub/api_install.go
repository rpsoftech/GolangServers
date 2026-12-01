package hub

import (
	_ "embed"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Add-server flow (docs/knowledge-base/pm2go-add-server.md): the hub serves the
// checksum-verifying install script and an admin endpoint mints a per-host
// agent key together with the one-line command that installs and links a host.

// installScript is a copy of packaging/install.sh (go:embed cannot reach a
// parent directory); TestInstallScriptCopyMatches keeps the two identical.
//
//go:embed installscript/install.sh
var installScript []byte

func (a *API) installRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /install.sh", serveInstallScript)
	mux.HandleFunc("POST /api/servers/add", a.auth.requireSession(roleAdmin, a.addServer))
}

// serveInstallScript is public on purpose: it is the same script as in the
// repository and contains no secret; the key travels in the command line.
func serveInstallScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(installScript)
}

var (
	addMachineRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	addHostRE    = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]{1,253}$`)
	addVersionRE = regexp.MustCompile(`^(pm2go-)?v?[0-9][0-9A-Za-z.+~-]{0,40}$`)
)

// hubOrigin is the address a new host should dial: public_url when configured,
// else the scheme and host the admin used to reach the dashboard.
func (a *API) hubOrigin(r *http.Request) (string, bool) {
	if u := strings.TrimRight(a.cfg.PublicURL, "/"); u != "" {
		return u, shellSafeURL(u)
	}
	scheme := "http"
	if isHTTPS(r, a.auth.trust) {
		scheme = "https"
	}
	if !addHostRE.MatchString(r.Host) {
		return "", false
	}
	return scheme + "://" + r.Host, true
}

var urlSafeRE = regexp.MustCompile(`^https?://[A-Za-z0-9._:\[\]/-]+$`)

func shellSafeURL(u string) bool { return urlSafeRE.MatchString(u) }

// shQuote single-quotes s for a POSIX shell. Inputs are validated first, so
// this is a second line of defence.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (a *API) addServer(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Machine     string `json:"machine"`
		ExpiresDays int    `json:"expires_days"`
		Version     string `json:"version"`
		Sudo        *bool  `json:"sudo"`
	}
	if !readJSON(w, r, &b) {
		return
	}
	b.Machine = strings.TrimSpace(b.Machine)
	if !addMachineRE.MatchString(b.Machine) {
		httpErr(w, 400, "machine must be 1-63 characters: letters, digits, dot, underscore, dash, starting with a letter or digit")
		return
	}
	if b.ExpiresDays < 0 || b.ExpiresDays > 3650 {
		httpErr(w, 400, "expires_days must be between 0 (never) and 3650")
		return
	}
	if b.Version != "" && !addVersionRE.MatchString(b.Version) {
		httpErr(w, 400, "version must look like pm2go-v1.2.3")
		return
	}
	origin, ok := a.hubOrigin(r)
	if !ok {
		httpErr(w, 400, "cannot build a safe hub address: set public_url in the hub config.json")
		return
	}
	now := a.auth.now()
	var exp int64
	if b.ExpiresDays > 0 {
		exp = now.Add(time.Duration(b.ExpiresDays) * 24 * time.Hour).UnixMilli()
	}
	k, secret, err := a.store.CreateAgentKey(b.Machine, b.Machine, principalOf(r).User.Username, exp, now.UnixMilli())
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	sh := "sudo sh"
	if b.Sudo != nil && !*b.Sudo {
		sh = "sh"
	}
	cmd := fmt.Sprintf("curl -fsSL %s | %s -s -- --hub %s --key %s --name %s", shQuote(origin+"/install.sh"), sh, shQuote(origin), shQuote(secret), shQuote(b.Machine))
	if b.Version != "" {
		cmd += " --version " + shQuote(b.Version)
	}
	a.audit(r, "server.add", b.Machine, fmt.Sprintf("key_id=%d expires_days=%d", k.ID, b.ExpiresDays), true)
	writeJSON(w, map[string]any{"command": cmd, "key": secret, "hub": origin, "info": a.agentKeyView(k, now.UnixMilli(), true, nil)})
}
