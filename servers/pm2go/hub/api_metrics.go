package hub

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Prometheus metrics endpoint. See docs/knowledge-base/pm2go-metrics.md.
//
// Two ways to scrape, never an unauthenticated public one:
//   - GET /metrics on the normal listener with an API token (Authorization:
//     Bearer pm2go_...). A session cookie is refused: a scraper has no browser.
//   - GET /metrics on a separate listener (config metrics_listen, for example
//     127.0.0.1:9109) that accepts no other route. Loopback needs no token.

// metricsCollector builds the collector from the API's own handles.
func (a *API) metricsCollector() *Collector {
	if a.mcol == nil {
		a.mcol = &Collector{Reg: a.reg, Engine: a.engine, Notif: a.notif, Logs: a.logdb, Store: a.store, Home: Home()}
	}
	return a.mcol
}

// serveMetrics writes the document. Auth is done by the caller.
func (a *API) serveMetrics(w http.ResponseWriter, r *http.Request) {
	pw := common.NewPromWriter()
	a.metricsCollector().Write(pw)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(pw.Bytes())
}

// metricsToken serves /metrics to API tokens only. Any token whose effective
// role is at least viewer reads metrics (the endpoint is read-only); create a
// token with role_cap viewer for the scraper.
func (a *API) metricsToken(w http.ResponseWriter, r *http.Request) {
	a.auth.requireRole(roleViewer, func(w http.ResponseWriter, r *http.Request) {
		if p := principalOf(r); p == nil || p.Via != "token" {
			httpErr(w, http.StatusForbidden, "forbidden: /metrics needs an API token, not a session")
			return
		}
		a.serveMetrics(w, r)
	})(w, r)
}

func (a *API) metricsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /metrics", a.metricsToken)
}

// isLoopbackAddr reports whether a listen address binds only the loopback
// interface. An empty host (":9109") binds every interface and is not loopback.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateMetricsListen refuses a metrics_listen address that is not loopback
// unless metrics_listen_force is set. A forced non-loopback listener still
// requires an API token.
func ValidateMetricsListen(addr string, force bool) error {
	if addr == "" {
		return nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("metrics_listen %q: %v", addr, err)
	}
	if !isLoopbackAddr(addr) && !force {
		return fmt.Errorf("metrics_listen %q is not a loopback address: use 127.0.0.1:PORT, or set metrics_listen_force to expose it (an API token is then required)", addr)
	}
	return nil
}

// metricsHandler is the handler of the separate listener: /metrics and nothing else.
func (a *API) metricsHandler(loopback bool) http.Handler {
	mux := http.NewServeMux()
	if loopback {
		mux.HandleFunc("GET /metrics", a.serveMetrics)
	} else {
		a.metricsRoutes(mux)
	}
	return httpMetrics(secureHeaders(a.auth.trust, mux))
}

// startMetricsListener opens the separate metrics listener; the returned
// server is nil when metrics_listen is empty.
func (a *API) startMetricsListener(errCh chan<- error) (*http.Server, error) {
	addr := a.cfg.MetricsListen
	if addr == "" {
		return nil, nil
	}
	if err := ValidateMetricsListen(addr, a.cfg.MetricsListenForce); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, errors.New("metrics_listen: " + err.Error())
	}
	srv := &http.Server{Handler: a.metricsHandler(isLoopbackAddr(addr)), ReadHeaderTimeout: 10 * time.Second}
	go func() { errCh <- srv.Serve(ln) }()
	return srv, nil
}
