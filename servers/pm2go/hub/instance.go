package hub

import (
	"net/http"
	"time"
)

// Instance is a complete hub (store, registry, alert engine, dispatcher, HTTP
// API) without a listener or signal handling, for tests in other packages that
// need a real hub behind httptest (servers/pm2go/e2e). Run builds the same
// pieces for production; keep the two in step when the wiring changes.
type Instance struct {
	api   *API
	stop  chan struct{}
	store *Store
	logs  *LogStore
	Cfg   Config
}

// InstanceOptions are the knobs tests need.
type InstanceOptions struct {
	// TelegramBase replaces https://api.telegram.org, for a fake Telegram server.
	TelegramBase string
	// EvaluateEvery is the alert engine period (default 200 ms, production uses 2 s).
	EvaluateEvery time.Duration
}

// NewInstance opens the databases under home and starts the background loops.
// cfg needs AdminPassword, AgentKey and SessionSecret (see LoadConfig).
func NewInstance(home string, cfg Config, o InstanceOptions) (*Instance, error) {
	store, err := OpenStore(home)
	if err != nil {
		return nil, err
	}
	issues := NewIssues(store)
	reg := NewRegistry(store, issues)
	logs, err := OpenLogStore(home, LogOptions{RetentionDays: cfg.LogRetentionDays, MaxMB: cfg.LogMaxMB, RatePerSec: cfg.LogRatePerSec})
	if err != nil {
		store.Close()
		return nil, err
	}
	reg.AttachLogStore(logs)
	notif := NewNotifier(store)
	if o.TelegramBase != "" {
		notif.apiBase = o.TelegramBase
	}
	notif.interval = func(string) time.Duration { return 0 }
	notif.backoff = func(int) time.Duration { return 50 * time.Millisecond }
	engine, err := NewEngine(store, reg, notif)
	if err != nil {
		logs.Close()
		store.Close()
		return nil, err
	}
	au, err := newAuth(cfg, store)
	if err != nil {
		logs.Close()
		store.Close()
		return nil, err
	}
	profiles, err := NewProfiles(store, home, cfg.ProfileMaxCount, cfg.ProfileMaxDays)
	if err != nil {
		logs.Close()
		store.Close()
		return nil, err
	}
	stop := make(chan struct{})
	every := o.EvaluateEvery
	if every <= 0 {
		every = 200 * time.Millisecond
	}
	go issues.RunFlusher(stop)
	go reg.Trace.Run(stop)
	go engine.Run(every, stop)
	api := &API{cfg: cfg, auth: au, store: store, logdb: logs, reg: reg, engine: engine, notif: notif, profiles: profiles}
	api.backup = startBackups(store, home, stop)
	return &Instance{api: api, stop: stop, store: store, logs: logs, Cfg: cfg}, nil
}

// Handler is the hub's HTTP handler (UI, API and the agent WebSocket).
func (i *Instance) Handler() http.Handler { return i.api.Handler() }

// Close stops the background loops and closes the databases. Close the HTTP
// server first.
func (i *Instance) Close() {
	close(i.stop)
	i.logs.Close()
	i.store.Close()
}
