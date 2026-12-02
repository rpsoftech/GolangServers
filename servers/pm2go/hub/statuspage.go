package hub

import (
	"database/sql"
	"embed"
	"encoding/json"
	"io/fs"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Public read-only status page (issue 198, docs/knowledge-base/pm2go-status-page.md).
// Off by default. The admin picks processes or server groups; the public page
// and /status/data.json show only a name the admin chose, up or down, an uptime
// percentage and the time of the last incident, plus an optional title and a
// manual incident message. Nothing else is ever put into the payload: the
// payload is built from the statusItem type below and from nothing else.

//go:embed statusui
var statusFS embed.FS

// settingStatusPage is the settings-table key of the status page configuration.
const settingStatusPage = "status_page"

const (
	statusWindow       = 30 * 24 * time.Hour // uptime is computed over this window
	statusCacheTTL     = 15 * time.Second    // the public payload is rebuilt at most this often
	statusMaxItems     = 50
	statusMaxLabel     = 60
	statusMaxTitle     = 80
	statusMaxIncident  = 500
	envStatusRateLimit = "PMGO_STATUS_RATE_LIMIT" // requests per minute per client address, "off" disables
)

// Status item kinds.
const (
	statusKindProcess = "process" // one process (all instances) on one server
	statusKindGroup   = "group"   // every process on the servers of one server group
)

// StatusItemConfig is one opted-in item. Server and Name (process) or Group are
// private: they select what is measured and are never published. Label is the
// public name.
type StatusItemConfig struct {
	Kind   string `json:"kind"`
	Server string `json:"server,omitempty"`
	Name   string `json:"name,omitempty"`
	Group  string `json:"group,omitempty"`
	Label  string `json:"label"`
}

// StatusPageSettings is the stored configuration.
type StatusPageSettings struct {
	Enabled  bool               `json:"enabled"`
	Title    string             `json:"title,omitempty"`
	Incident string             `json:"incident,omitempty"` // manual message, empty = none
	Items    []StatusItemConfig `json:"items"`
}

// LoadStatusPageSettings reads the settings; the zero value is "disabled".
func LoadStatusPageSettings(s *Store) StatusPageSettings {
	var c StatusPageSettings
	_, _ = s.GetSetting(settingStatusPage, &c)
	if c.Items == nil {
		c.Items = []StatusItemConfig{}
	}
	return c
}

func statusOneLine(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validate trims the settings and returns the first problem.
func (c *StatusPageSettings) validate() string {
	c.Title = strings.TrimSpace(c.Title)
	c.Incident = strings.TrimSpace(c.Incident)
	if utf8.RuneCountInString(c.Title) > statusMaxTitle || !statusOneLine(c.Title) {
		return "title must be one line of at most 80 characters"
	}
	if utf8.RuneCountInString(c.Incident) > statusMaxIncident {
		return "incident message is longer than 500 characters"
	}
	for _, r := range c.Incident {
		if unicode.IsControl(r) && r != '\n' {
			return "incident message must not contain control characters"
		}
	}
	if len(c.Items) > statusMaxItems {
		return "at most 50 items"
	}
	seen := map[string]bool{}
	for i := range c.Items {
		it := &c.Items[i]
		it.Label = strings.TrimSpace(it.Label)
		if it.Label == "" || utf8.RuneCountInString(it.Label) > statusMaxLabel || !statusOneLine(it.Label) {
			return "every item needs a public name of one line and at most 60 characters"
		}
		switch it.Kind {
		case statusKindProcess:
			if it.Server == "" || it.Name == "" {
				return "a process item needs server and name"
			}
			it.Group = ""
		case statusKindGroup:
			if it.Group == "" {
				return "a group item needs a group"
			}
			it.Server, it.Name = "", ""
		default:
			return `item kind must be "process" or "group"`
		}
		key := it.Kind + "|" + it.Server + "|" + it.Name + "|" + it.Group
		if seen[key] {
			return "the same process or group is listed twice"
		}
		seen[key] = true
	}
	return ""
}

// statusItem is one entry of the public payload. These four fields are the
// whole public surface per item.
type statusItem struct {
	Name         string   `json:"name"`
	Status       string   `json:"status"`        // up, down or unknown
	UptimePct    *float64 `json:"uptime_pct"`    // over the last 30 days, null without data
	LastIncident *int64   `json:"last_incident"` // unix seconds of the last unplanned stop or crash, null if none
}

// statusPayload is the public JSON. Fixed shape on purpose.
type statusPayload struct {
	Title      string       `json:"title"`
	Incident   string       `json:"incident,omitempty"`
	Overall    string       `json:"overall"` // ok, degraded or unknown
	UpdatedAt  int64        `json:"updated_at"`
	WindowDays int          `json:"window_days"`
	Items      []statusItem `json:"items"`
}

// uptimeEvent is one stored process event reduced to what the calculation needs.
type uptimeEvent struct {
	ts     int64 // unix ms
	server string
	name   string
	inst   int
	up     bool
	manual bool
}

// itemMatcher decides whether a process belongs to an item.
type itemMatcher func(server, name string) bool

// computeUptime replays events (sorted by ts) over [from, to] and returns the
// share of known time during which the item was up, and the time of the last
// unplanned transition to down. A process is up while at least one of its
// instances is up; an item is up while all of its known processes are up. Time
// before the first event of any process of the item is unknown and not counted.
// Events before from only set the starting state.
func computeUptime(evs []uptimeEvent, match itemMatcher, from, to time.Time) (pct *float64, lastIncident *int64) {
	fromMs, toMs := from.UnixMilli(), to.UnixMilli()
	inst := map[string]map[int]bool{} // "server|name" -> instance -> up
	itemUp := func() (up, known bool) {
		if len(inst) == 0 {
			return false, false
		}
		for _, m := range inst {
			anyUp := false
			for _, u := range m {
				if u {
					anyUp = true
				}
			}
			if !anyUp {
				return false, true
			}
		}
		return true, true
	}
	var upMs, downMs int64
	cursor := fromMs
	account := func(until int64) {
		if until <= cursor {
			return
		}
		if up, known := itemUp(); known {
			if up {
				upMs += until - cursor
			} else {
				downMs += until - cursor
			}
		}
		cursor = until
	}
	var last int64
	for _, e := range evs {
		if !match(e.server, e.name) || e.ts > toMs {
			continue
		}
		if e.ts > fromMs {
			account(e.ts)
		}
		wasUp, wasKnown := itemUp()
		k := e.server + "|" + e.name
		if inst[k] == nil {
			inst[k] = map[int]bool{}
		}
		inst[k][e.inst] = e.up
		if nowUp, _ := itemUp(); e.ts >= fromMs && wasKnown && wasUp && !nowUp && !e.manual {
			last = e.ts
		}
	}
	account(toMs)
	if last > 0 {
		s := last / 1000
		lastIncident = &s
	}
	if total := upMs + downMs; total > 0 {
		v := math.Floor(float64(upMs)/float64(total)*10000) / 100
		pct = &v
	}
	return pct, lastIncident
}

// statusPage builds, caches and serves the public payload.
type statusPage struct {
	api *API
	now func() time.Time

	mu      sync.Mutex
	cached  []byte
	builtAt time.Time

	lim    *rateLimiter
	limCls limitClass
	limOff bool
}

func (a *API) statusPage() *statusPage {
	a.statusOnce.Do(func() {
		sp := &statusPage{api: a, now: a.limitClock}
		if sp.now == nil {
			sp.now = time.Now
		}
		sp.lim = newRateLimiter(sp.now)
		sp.limCls, sp.limOff = statusRateFromEnv(os.Getenv(envStatusRateLimit))
		a.status = sp
	})
	return a.status
}

// statusRateFromEnv parses PMGO_STATUS_RATE_LIMIT (per minute); default 60 with a burst of 20.
func statusRateFromEnv(v string) (limitClass, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	def := limitClass{perMin: 60, burst: 20}
	switch v {
	case "":
		return def, false
	case "off", "0", "false", "no":
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return def, false
	}
	return limitClass{perMin: float64(n), burst: math.Max(1, math.Floor(float64(n)/3))}, false
}

// invalidate drops the cached payload (settings changed).
func (s *statusPage) invalidate() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

// payload returns the cached JSON, rebuilding it when it is older than the TTL.
func (s *statusPage) payload() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.cached != nil && now.Sub(s.builtAt) < statusCacheTTL && !now.Before(s.builtAt) {
		return s.cached
	}
	b, _ := json.Marshal(s.build(now))
	s.cached, s.builtAt = b, now
	return b
}

func (s *statusPage) build(now time.Time) statusPayload {
	cfg := LoadStatusPageSettings(s.api.store)
	p := statusPayload{Title: cfg.Title, Incident: cfg.Incident, UpdatedAt: now.Unix(),
		WindowDays: int(statusWindow / (24 * time.Hour)), Items: []statusItem{}}
	if p.Title == "" {
		p.Title = "Status"
	}
	groups := map[string]map[string]bool{} // group -> servers
	if labels, err := s.api.store.ListLabels(); err == nil {
		for _, l := range labels {
			if l.Group != "" {
				if groups[l.Group] == nil {
					groups[l.Group] = map[string]bool{}
				}
				groups[l.Group][l.Server] = true
			}
		}
	}
	states := s.api.reg.States()
	byServer := map[string]ServerState{}
	for _, st := range states {
		byServer[st.Name] = st
	}
	from := now.Add(-statusWindow)
	for _, it := range cfg.Items {
		var match itemMatcher
		switch it.Kind {
		case statusKindProcess:
			it := it
			match = func(server, name string) bool { return server == it.Server && name == it.Name }
		default:
			servers := groups[it.Group]
			match = func(server, name string) bool { return servers[server] }
		}
		out := statusItem{Name: it.Label, Status: liveStatus(it, groups, byServer)}
		out.UptimePct, out.LastIncident = computeUptime(s.api.loadUptimeEvents(it, groups, from), match, from, now)
		p.Items = append(p.Items, out)
	}
	p.Overall = "ok"
	known := 0
	for _, it := range p.Items {
		switch it.Status {
		case "down":
			p.Overall = "degraded"
			known++
		case "up":
			known++
		}
	}
	if known == 0 {
		p.Overall = "unknown"
	}
	return p
}

// liveStatus is the current state from the live registry: down when the server
// is offline or any instance of a selected process is not online.
func liveStatus(it StatusItemConfig, groups map[string]map[string]bool, byServer map[string]ServerState) string {
	var servers []string
	if it.Kind == statusKindProcess {
		servers = []string{it.Server}
	} else {
		for s := range groups[it.Group] {
			servers = append(servers, s)
		}
		sort.Strings(servers)
	}
	seen := false
	for _, name := range servers {
		st, ok := byServer[name]
		if !ok {
			continue
		}
		if !st.Online {
			return "down"
		}
		if st.Snapshot == nil {
			continue
		}
		for _, p := range st.Snapshot.Processes {
			if it.Kind == statusKindProcess && p.Name != it.Name {
				continue
			}
			seen = true
			if p.Status != common.StatusOnline {
				return "down"
			}
		}
	}
	if !seen {
		return "unknown"
	}
	return "up"
}

// loadUptimeEvents reads the stored events an item needs: those inside the
// window, and the newest one per instance before it, which gives the state at
// the start of the window.
func (a *API) loadUptimeEvents(it StatusItemConfig, groups map[string]map[string]bool, from time.Time) []uptimeEvent {
	var where string
	var args []any
	if it.Kind == statusKindProcess {
		where, args = `server=? AND name=?`, []any{it.Server, it.Name}
	} else {
		servers := groups[it.Group]
		if len(servers) == 0 {
			return nil
		}
		ph := make([]string, 0, len(servers))
		for s := range servers {
			ph = append(ph, "?")
			args = append(args, s)
		}
		where = `server IN (` + strings.Join(ph, ",") + `)`
	}
	const types = `type IN ('online','exit','errored','stopped')`
	fromMs := from.UnixMilli()
	q := `SELECT ts,server,name,inst,type,manual FROM events WHERE ` + where + ` AND ` + types + ` AND ts>=?
UNION ALL
SELECT e.ts,e.server,e.name,e.inst,e.type,e.manual FROM events e JOIN (
  SELECT MAX(id) AS mid FROM events WHERE ` + where + ` AND ` + types + ` AND ts<? GROUP BY server,name,inst) m ON e.id=m.mid
ORDER BY 1`
	// one grouped pass finds the newest event per instance, not one subquery per row
	a2 := append(append(append([]any{}, args...), fromMs), args...)
	a2 = append(a2, fromMs)
	rows, err := a.store.db.Query(q, a2...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	return scanUptimeEvents(rows)
}

func scanUptimeEvents(rows *sql.Rows) []uptimeEvent {
	var out []uptimeEvent
	for rows.Next() {
		var e uptimeEvent
		var typ string
		var manual int
		if rows.Scan(&e.ts, &e.server, &e.name, &e.inst, &typ, &manual) != nil {
			continue
		}
		e.up, e.manual = typ == "online", manual != 0
		out = append(out, e)
	}
	return out
}

// statusCSP is the policy of the public page: own script and style files only,
// no inline code, no images, no connections except to the hub itself.
const statusCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'none'; font-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// statusHandler serves /status, /status/data.json and the two static files. It
// answers 404 for everything while the page is disabled.
func (a *API) statusHandler() http.Handler {
	sub, _ := fs.Sub(statusFS, "statusui")
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sp := a.statusPage()
		h := w.Header()
		// Same-site frames are refused as well (decision: no embedding), see the doc.
		h.Set("Content-Security-Policy", statusCSP)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "public, max-age=15")
		if !LoadStatusPageSettings(a.store).Enabled {
			h.Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		if !sp.limOff {
			if ok, wait := sp.lim.allow("status:"+clientIP(r, a.auth.trust), sp.limCls); !ok {
				secs := int(math.Ceil(wait.Seconds()))
				if secs < 1 {
					secs = 1
				}
				h.Set("Retry-After", strconv.Itoa(secs))
				h.Set("Cache-Control", "no-store")
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
		}
		switch r.URL.Path {
		case "/status", "/status/":
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			files.ServeHTTP(w, r2)
		case "/status/data.json":
			h.Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(sp.payload())
		case "/status/status.js", "/status/status.css":
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/status")
			files.ServeHTTP(w, r2)
		default:
			http.NotFound(w, r)
		}
	})
}

// statusRoutes registers the public routes (no login, no cookie, own limiter
// and headers) and the admin settings.
func (a *API) statusRoutes(mux *http.ServeMux, admin func(http.HandlerFunc) http.HandlerFunc) {
	h := a.statusHandler()
	mux.Handle("GET /status", h)
	mux.Handle("GET /status/{file}", h)
	mux.HandleFunc("GET /api/settings/status-page", admin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, LoadStatusPageSettings(a.store))
	}))
	mux.HandleFunc("PUT /api/settings/status-page", admin(a.putStatusPage))
}

func (a *API) putStatusPage(w http.ResponseWriter, r *http.Request) {
	var in StatusPageSettings
	if !readJSON(w, r, &in) {
		return
	}
	if in.Items == nil {
		in.Items = []StatusItemConfig{}
	}
	if msg := in.validate(); msg != "" {
		httpErr(w, 400, msg)
		return
	}
	if err := a.store.PutSetting(settingStatusPage, in); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.statusPage().invalidate()
	state := "disabled"
	if in.Enabled {
		state = "enabled"
	}
	a.audit(r, "settings.status_page", "status-page", state+", "+strconv.Itoa(len(in.Items))+" items", true)
	writeJSON(w, in)
}
