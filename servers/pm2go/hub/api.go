package hub

import (
	"embed"
	"encoding/json"
	"github.com/rpsoftech/golang-servers/utility/ops/requestid"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

//go:embed ui
var uiFS embed.FS

type API struct {
	wsTimeout time.Duration // websocket write timeout, 0 = 10 s (tests shorten it)
	cfg       Config
	auth      *auth
	store     *Store
	reg       *Registry
	engine    *Engine
	notif     *Dispatcher
	logdb     *LogStore      // persistent log search, nil in tests that do not need it
	profiles  *Profiles      // remote profiling storage, nil in tests that do not need it
	backup    *BackupManager // backups (backup_sched.go), nil in tests that do not need it
	ops       *Heartbeat     // dead man's switch (heartbeat.go), nil in tests that do not need it
	mcol      *Collector     // Prometheus collector (api_metrics.go), built on first use
	tgbot     *TelegramBot   // Telegram inline buttons (telegram_bot.go), nil in tests that do not need it
	oidcSvc   *oidcService   // single sign-on state and caches (oidc.go), built on first use
	oidcOnce  sync.Once

	limitClock func() time.Time // clock of the rate limits (ratelimit.go), nil = time.Now
	limitCfg   *rateConfig      // tests set limits here; nil = from the environment

	status     *statusPage // public status page (statuspage.go), built on first use
	statusOnce sync.Once
}

func (a *API) role(min string) func(http.HandlerFunc) http.HandlerFunc {
	return func(h http.HandlerFunc) http.HandlerFunc { return a.auth.requireRole(min, h) }
}

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	ui, _ := fs.Sub(uiFS, "ui")
	mux.Handle("GET /", http.FileServer(http.FS(ui)))

	// Route table. Public: UI files, /healthz, /api/login, /api/logout, /agent/ws (agent key).
	// Every other route names the minimum role it needs; the table is in docs/knowledge-base/pm2go-accounts.md.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /agent/ws", a.agentWS)
	mux.HandleFunc("POST /api/login", a.login)
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) { a.auth.logout(w, r); w.WriteHeader(204) })

	viewer, operator, admin := a.role(roleViewer), a.role(roleOperator), a.role(roleAdmin)
	// any signed-in user, even one who still has to change the password
	mux.HandleFunc("GET /api/me", a.auth.guard(roleViewer, true, false, a.me))
	mux.HandleFunc("POST /api/password", a.auth.guard(roleViewer, true, true, a.changePassword))

	mux.HandleFunc("GET /api/servers", viewer(a.servers))
	mux.HandleFunc("GET /api/servers/{name}", viewer(a.server))
	mux.HandleFunc("GET /api/servers/{name}/metrics", viewer(csvOr(a.metrics, a.metricsCSV)))
	mux.HandleFunc("GET /api/servers/{name}/logs", viewer(a.logs))
	mux.HandleFunc("POST /api/servers/{name}/command", operator(a.command)) // actions "delete" and "start" need admin, checked in the handler
	a.tagRoutes(mux, viewer, operator)                                      // server tags and groups (api_tags.go)
	a.tracingRoutes(mux, viewer)                                            // route statistics and traces (api_traces.go)
	a.customRoutes(mux, viewer, operator)                                   // custom metrics and action calls (api_custom.go)
	a.profileRoutes(mux, viewer, operator, admin)                           // remote profiling (api_profiles.go)
	a.updateRoutes(mux, viewer, operator, admin)                            // over-the-air updates and rollouts (api_updates.go)
	mux.HandleFunc("GET /api/logs/ws", viewer(a.logsWS))
	mux.HandleFunc("GET /api/logs/search", viewer(a.logSearch))
	mux.HandleFunc("GET /api/logs/context", viewer(a.logContext))
	mux.HandleFunc("GET /api/logs/stats", viewer(a.logStats))
	mux.HandleFunc("PUT /api/logs/retention", admin(a.logSetRetention))
	mux.HandleFunc("DELETE /api/logs", admin(a.logDelete))
	mux.HandleFunc("GET /api/events", viewer(a.events))
	mux.HandleFunc("GET /api/deployments", viewer(csvOr(a.deployments, a.deploymentsCSV)))
	mux.HandleFunc("GET /api/issues", viewer(csvOr(a.issues, a.issuesCSV)))
	mux.HandleFunc("POST /api/issues/status", operator(a.issueStatus))

	mux.HandleFunc("GET /api/alerts/rules", viewer(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.engine.Rules()) }))
	mux.HandleFunc("POST /api/alerts/rules", admin(a.addRule))
	mux.HandleFunc("PUT /api/alerts/rules/{id}", admin(a.updateRule))
	mux.HandleFunc("DELETE /api/alerts/rules/{id}", admin(a.deleteRule))
	mux.HandleFunc("GET /api/alerts/active", viewer(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.engine.Active()) }))
	mux.HandleFunc("GET /api/alerts/history", viewer(csvOr(a.history, a.historyCSV)))

	mux.HandleFunc("GET /api/settings/info", viewer(a.info)) // agent_key only in the admin view
	a.ackRoutes(mux, viewer, operator, admin)                // acknowledge, flapping, workflow settings: api_ack.go
	a.channelRoutes(mux, viewer, operator, admin)            // channels, silences, deliveries: api_channels.go
	a.telegramBotRoutes(mux, admin)                          // Telegram inline buttons settings: api_telegram_bot.go

	mux.HandleFunc("GET /api/users", admin(a.listUsers))
	mux.HandleFunc("POST /api/users", a.auth.requireSession(roleAdmin, a.createUser))
	mux.HandleFunc("PUT /api/users/{id}", a.auth.requireSession(roleAdmin, a.updateUser))
	mux.HandleFunc("DELETE /api/users/{id}", a.auth.requireSession(roleAdmin, a.deleteUser))
	mux.HandleFunc("POST /api/users/{id}/password", a.auth.requireSession(roleAdmin, a.resetUserPassword))
	mux.HandleFunc("POST /api/users/{id}/revoke-sessions", a.auth.requireSession(roleAdmin, a.revokeUserSessions))
	mux.HandleFunc("GET /api/tokens", a.auth.requireSession(roleViewer, a.listTokens))
	mux.HandleFunc("POST /api/tokens", a.auth.requireSession(roleViewer, a.createToken))
	mux.HandleFunc("DELETE /api/tokens/{id}", a.auth.requireSession(roleViewer, a.deleteToken))
	mux.HandleFunc("POST /api/sessions/revoke-all", a.auth.requireSession(roleViewer, a.revokeMySessions))
	mux.HandleFunc("GET /api/audit", admin(csvOr(a.auditLog, a.auditCSV)))
	a.agentKeyRoutes(mux, viewer)                                                        // per-host agent keys (api_agentkeys.go)
	a.installRoutes(mux)                                                                 // add-server dialog backend and /install.sh (api_install.go)
	a.opsRoutes(mux, admin)                                                              // hub name and heartbeat settings (api_ops.go)
	a.oidcRoutes(mux, admin)                                                             // single sign-on (api_oidc.go)
	a.hostMetricRoutes(mux, viewer, admin)                                               // mounts, interfaces, fds history and the storing interval (hostmetrics.go)
	a.statusRoutes(mux, admin)                                                           // public status page and its settings (statuspage.go)
	a.backupRoutes(mux, admin)                                                           // backups (api_backup.go)
	a.configRoutes(mux, admin)                                                           // export and import of the configuration (api_config.go)
	a.openAPIRoutes(mux, viewer)                                                         // OpenAPI spec (api_openapi.go)
	a.metricsRoutes(mux)                                                                 // GET /metrics, API token only (api_metrics.go)
	mux.HandleFunc("GET /api/csrf", a.auth.guard(roleViewer, true, true, a.csrfHandler)) // csrf.go
	return a.observe(secureHeaders(a.auth.trust, rateLimit(a.rates(), a.auth.trust, a.limitClock, csrfProtect(a.cfg.SessionSecret, httpMetrics(mux)))))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// httpErr answers with {"error": msg, "request_id": id}. The id is the one the
// request id middleware put on the response, so it matches the access log line.
func httpErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "request_id": requestid.FromResponse(w)})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		httpErr(w, 400, "bad json: "+err.Error())
		return false
	}
	return true
}

// ---- agents ----

var agentUp = websocket.Upgrader{ReadBufferSize: 1 << 16, WriteBufferSize: 1 << 16,
	CheckOrigin: func(*http.Request) bool { return true }} // agents are not browsers; auth is the key

func (a *API) agentWS(w http.ResponseWriter, r *http.Request) {
	ident, ok := a.auth.agentAuth(w, r) // writes the refusal itself (agentkeys.go)
	if !ok {
		return
	}
	conn, err := agentUp.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(8 << 20)
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var env common.Envelope
	if err := conn.ReadJSON(&env); err != nil || env.Type != common.MsgHello {
		return
	}
	var h common.Hello
	if json.Unmarshal(env.Data, &h) != nil || h.Machine == "" || len(h.Machine) > 100 {
		return
	}
	if msg, ok := a.auth.agentMachineOK(r, ident, h.Machine, true); !ok {
		closeAgent(&agentConn{conn: conn}, msg)
		return
	}
	ag := a.reg.Attach(conn, h)
	defer a.reg.Detach(ag)
	a.reg.setKey(ag, ident.KeyID)
	if msg, ok := a.auth.agentKeyUsable(ident); !ok { // revoked between the check and the attach
		closeAgent(ag, msg)
		return
	}
	done := make(chan struct{})
	defer close(done)
	go a.watchAgentKey(ag, ident, agentKeyRecheck, done)
	ping := func(string) error { conn.SetReadDeadline(time.Now().Add(60 * time.Second)); return nil }
	conn.SetPingHandler(func(s string) error {
		_ = ping(s)
		ag.wmu.Lock()
		defer ag.wmu.Unlock()
		return conn.WriteControl(websocket.PongMessage, []byte(s), time.Now().Add(5*time.Second))
	})
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for {
		var env common.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			return
		}
		conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		switch env.Type {
		case common.MsgSnapshot:
			var s common.Snapshot
			if json.Unmarshal(env.Data, &s) == nil {
				a.reg.OnSnapshot(ag.name, s)
			}
		case common.MsgEvent:
			var e common.Event
			if json.Unmarshal(env.Data, &e) == nil {
				a.reg.OnEvent(ag.name, e)
			}
		case common.MsgLogs:
			var l []common.LogLine
			if json.Unmarshal(env.Data, &l) == nil {
				a.reg.OnLogs(ag.name, l)
			}
		case common.MsgUpdateStatus:
			var u common.UpdateStatus
			if json.Unmarshal(env.Data, &u) == nil {
				a.reg.OnUpdateStatus(ag.name, u)
			}
		case common.MsgAppError:
			var e common.AppError
			if json.Unmarshal(env.Data, &e) == nil {
				a.reg.OnAppError(ag.name, e)
			}
		case common.MsgTrace:
			var t common.TraceReport
			if json.Unmarshal(env.Data, &t) == nil {
				a.reg.Trace.OnTrace(ag.name, t)
			}
		case common.MsgRouteStats:
			var st common.RouteStatsReport
			if json.Unmarshal(env.Data, &st) == nil {
				a.reg.Trace.OnRouteStats(ag.name, st)
			}
		case common.MsgResult:
			var res common.CommandResult
			if json.Unmarshal(env.Data, &res) == nil {
				ag.resolve(res)
			}
		}
	}
}

// ---- servers ----

type serverSummary struct {
	Name      string               `json:"name"`
	Online    bool                 `json:"online"`
	Hostname  string               `json:"hostname"`
	OS        string               `json:"os,omitempty"` // runtime.GOOS of the agent: linux, windows, darwin
	LastSeen  int64                `json:"last_seen"`
	System    *common.SystemSample `json:"system,omitempty"`
	Total     int                  `json:"processes"`
	Running   int                  `json:"online_processes"`
	Errored   int                  `json:"errored_processes"`
	AlertsMax string               `json:"alert_level,omitempty"`
	Version   string               `json:"version,omitempty"`
	// UpdateAvailable is set when a newer pm2go release exists for the host's channel.
	UpdateAvailable bool   `json:"update_available,omitempty"`
	UpdateState     string `json:"update_state,omitempty"`
	// Protocol is the agent protocol; Skew is "older", "newer" or empty (version_skew.go).
	Protocol int    `json:"protocol,omitempty"`
	Skew     string `json:"skew,omitempty"`
	SkewText string `json:"skew_text,omitempty"`
}

func (a *API) servers(w http.ResponseWriter, r *http.Request) {
	states := a.reg.States()
	worst := map[string]string{}
	for _, al := range a.engine.Active() {
		if al.State == "firing" && levelRank[al.Level] > levelRank[worst[al.Server]] {
			worst[al.Server] = al.Level
		}
	}
	out := make([]serverSummary, 0, len(states))
	for _, s := range states {
		sum := serverSummary{Name: s.Name, Online: s.Online, Hostname: s.Hello.Hostname, OS: s.Hello.OS, LastSeen: s.LastSeen, AlertsMax: worst[s.Name]}
		uv := a.reg.updateViewOf(s)
		sum.Version, sum.UpdateAvailable, sum.UpdateState = uv.Version, uv.Available, uv.State
		sum.Protocol, sum.Skew, sum.SkewText = ProtocolOf(s.Hello), skewOf(s.Hello), skewText(s.Hello)
		if s.Snapshot != nil {
			sy := s.Snapshot.System
			sum.System = &sy
			sum.Total = len(s.Snapshot.Processes)
			for _, p := range s.Snapshot.Processes {
				switch p.Status {
				case common.StatusOnline:
					sum.Running++
				case common.StatusErrored:
					sum.Errored++
				}
			}
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, out)
}

func (a *API) server(w http.ResponseWriter, r *http.Request) {
	s, ok := a.reg.State(r.PathValue("name"))
	if !ok {
		httpErr(w, 404, "unknown server")
		return
	}
	writeJSON(w, s)
}

var ranges = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

func (a *API) metrics(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	d, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		d = time.Hour
	}
	from := time.Now().Add(-d).UnixMilli()
	step := max(d.Milliseconds()/240, 10_000)
	type sysPt struct {
		TS      int64   `json:"ts"`
		CPU     float64 `json:"cpu"`
		MemPct  float64 `json:"mem_pct"`
		Load1   float64 `json:"load1"`
		DiskPct float64 `json:"disk_pct"`
		Rx      float64 `json:"rx"`
		Tx      float64 `json:"tx"`
	}
	type procPt struct {
		TS       int64   `json:"ts"`
		CPU      float64 `json:"cpu"`
		Mem      float64 `json:"mem"`
		Restarts int64   `json:"restarts"`
	}
	resp := struct {
		System []sysPt             `json:"system"`
		Procs  map[string][]procPt `json:"procs"`
	}{System: []sysPt{}, Procs: map[string][]procPt{}}

	rows, err := a.store.db.Query(`SELECT (ts/?)*? b, AVG(cpu), AVG(mem_pct), AVG(load1), AVG(disk_pct), AVG(rx), AVG(tx)
		FROM sys_metrics WHERE server=? AND ts>=? GROUP BY b ORDER BY b`, step, step, name, from)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	for rows.Next() {
		var p sysPt
		if rows.Scan(&p.TS, &p.CPU, &p.MemPct, &p.Load1, &p.DiskPct, &p.Rx, &p.Tx) == nil {
			resp.System = append(resp.System, p)
		}
	}
	rows.Close()
	rows, err = a.store.db.Query(`SELECT name, (ts/?)*? b, AVG(c), AVG(m), MAX(r) FROM
		(SELECT name, ts, SUM(cpu) c, SUM(mem) m, SUM(restarts) r FROM proc_metrics WHERE server=? AND ts>=? GROUP BY name, ts)
		GROUP BY name, b ORDER BY b`, step, step, name, from)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	for rows.Next() {
		var n string
		var p procPt
		if rows.Scan(&n, &p.TS, &p.CPU, &p.Mem, &p.Restarts) == nil {
			resp.Procs[n] = append(resp.Procs[n], p)
		}
	}
	rows.Close()
	writeJSON(w, resp)
}

func (a *API) logs(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n <= 0 || n > 2000 {
		n = 200
	}
	l := a.reg.RecentLogs(r.PathValue("name"), r.URL.Query().Get("proc"), n)
	if l == nil {
		l = []logEntry{}
	}
	writeJSON(w, l)
}

var allowedActions = map[string]bool{"restart": true, "reload": true, "stop": true, "delete": true, "flush": true, "scale": true, "start": true, "save": true}

func (a *API) command(w http.ResponseWriter, r *http.Request) {
	var c common.Command
	if !readJSON(w, r, &c) {
		return
	}
	if !allowedActions[c.Action] {
		httpErr(w, 400, "unknown action")
		return
	}
	if c.Action != "save" && c.Action != "start" && c.Target == "" {
		httpErr(w, 400, "target required")
		return
	}
	server := r.PathValue("name")
	// delete removes a process; start runs an arbitrary command (script,
	// interpreter, arguments, environment) as the daemon's user on that host.
	if (c.Action == "delete" || c.Action == "start") && roleRank[principalOf(r).Role] < roleRank[roleAdmin] {
		a.audit(r, "command", server+"/"+c.Target, c.Action+" denied: requires admin", false)
		httpErr(w, 403, "forbidden: "+c.Action+" requires role admin")
		return
	}
	if msg := a.monitorOnlyRefusal(server, c); msg != "" { // see monitor_only.go
		a.audit(r, "command", server+"/"+c.Target, c.Action+" refused: monitor-only", false)
		httpErr(w, 400, msg)
		return
	}
	detail := c.Action
	if c.Action == "scale" {
		detail += " " + strconv.Itoa(c.Count)
	}
	if err := a.reg.Command(server, c); err != nil {
		a.audit(r, "command", server+"/"+c.Target, detail+": "+err.Error(), false)
		httpErr(w, 502, err.Error())
		return
	}
	a.audit(r, "command", server+"/"+c.Target, detail, true)
	writeJSON(w, map[string]bool{"ok": true})
}

var browserUp = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		o := r.Header.Get("Origin")
		if o == "" {
			return true
		}
		u, err := url.Parse(o)
		return err == nil && u.Host == r.Host
	},
}

// writeTimeout bounds every write to a browser socket so a stalled client cannot pin a goroutine.
func (a *API) writeTimeout() time.Duration {
	if a.wsTimeout > 0 {
		return a.wsTimeout
	}
	return 10 * time.Second
}

// jsonConn is the part of a websocket connection writeBacklog needs.
type jsonConn interface {
	SetWriteDeadline(time.Time) error
	WriteJSON(any) error
}

// writeBacklog sends the history lines, arming a fresh write deadline before each
// write so a client that stops reading cannot block the handler.
func writeBacklog(conn jsonConn, timeout time.Duration, server, proc string, entries []logEntry) error {
	for _, e := range entries {
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
		if err := conn.WriteJSON(LogMsg{Server: server, Name: proc, logEntry: e}); err != nil {
			return err
		}
	}
	return nil
}

func (a *API) logsWS(w http.ResponseWriter, r *http.Request) {
	server, proc := r.URL.Query().Get("server"), r.URL.Query().Get("proc")
	if server == "" {
		httpErr(w, 400, "server required")
		return
	}
	conn, err := browserUp.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	sub := a.reg.Subscribe(server, proc)
	defer a.reg.Unsubscribe(sub)
	if proc != "" {
		if writeBacklog(conn, a.writeTimeout(), server, proc, a.reg.RecentLogs(server, proc, 200)) != nil {
			return
		}
	}
	gone := make(chan struct{})
	go func() { // detect client close
		defer close(gone)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-gone:
			return
		case m := <-sub.C:
			conn.SetWriteDeadline(time.Now().Add(a.writeTimeout()))
			if conn.WriteJSON(m) != nil {
				return
			}
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				return
			}
		}
	}
}

func (a *API) events(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT ts,server,name,inst,type,status,exit_code,reason,manual FROM events`
	args := []any{}
	if s := r.URL.Query().Get("server"); s != "" {
		q += ` WHERE server=?`
		args = append(args, s)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := a.store.db.Query(q, args...)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var ts, inst, manual int64
		var server, name, typ, status, reason string
		var code *int64
		if rows.Scan(&ts, &server, &name, &inst, &typ, &status, &code, &reason, &manual) != nil {
			continue
		}
		out = append(out, map[string]any{"ts": ts, "server": server, "name": name, "instance": inst, "type": typ,
			"status": status, "exit_code": code, "reason": reason, "manual": manual == 1})
	}
	writeJSON(w, out)
}

func (a *API) issues(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, a.reg.Issues.List(r.URL.Query().Get("status")))
}

func (a *API) issueStatus(w http.ResponseWriter, r *http.Request) {
	var b struct{ Server, Name, Fingerprint, Status string }
	if !readJSON(w, r, &b) {
		return
	}
	if b.Status != "open" && b.Status != "resolved" && b.Status != "ignored" {
		httpErr(w, 400, "bad status")
		return
	}
	if !a.reg.Issues.SetStatus(b.Server, b.Name, b.Fingerprint, b.Status) {
		httpErr(w, 404, "issue not found")
		return
	}
	a.audit(r, "issue.status", b.Server+"/"+b.Name, b.Status+" "+b.Fingerprint, true)
	writeJSON(w, map[string]bool{"ok": true})
}

// ---- alerts ----

func ruleID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpErr(w, 400, "bad id")
		return 0, false
	}
	return id, true
}

func (a *API) addRule(w http.ResponseWriter, r *http.Request) {
	var rule Rule
	if !readJSON(w, r, &rule) {
		return
	}
	out, err := a.engine.AddRule(rule)
	if err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	a.audit(r, "rule.create", strconv.FormatInt(out.ID, 10), ruleDetail(out), true)
	writeJSON(w, out)
}

func (a *API) updateRule(w http.ResponseWriter, r *http.Request) {
	id, ok := ruleID(w, r)
	if !ok {
		return
	}
	var rule Rule
	if !readJSON(w, r, &rule) {
		return
	}
	out, err := a.engine.UpdateRule(id, rule)
	if err != nil {
		httpErr(w, 400, err.Error())
		return
	}
	a.audit(r, "rule.update", strconv.FormatInt(id, 10), ruleDetail(out), true)
	writeJSON(w, out)
}

func (a *API) deleteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := ruleID(w, r)
	if !ok {
		return
	}
	if err := a.engine.DeleteRule(id); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	a.audit(r, "rule.delete", strconv.FormatInt(id, 10), "", true)
	w.WriteHeader(204)
}

func (a *API) history(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if n <= 0 || n > 500 {
		n = 100
	}
	h, err := a.engine.History(n)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, h)
}

// ---- settings ----

// info hides the agent key from everyone below admin: it lets a holder push data and receive commands.
func (a *API) info(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"retention_days": a.cfg.RetentionDays}
	if roleRank[principalOf(r).Role] >= roleRank[roleAdmin] {
		out["legacy_agent_key_enabled"] = a.store.LegacyAgentKeyEnabled()
		if a.store.LegacyAgentKeyEnabled() {
			out["agent_key"] = a.cfg.AgentKey // the legacy shared key, see pm2go-agent-keys.md
		}
	}
	writeJSON(w, out)
}
