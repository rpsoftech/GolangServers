package hub

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/utility/ops/heartbeat"
)

// Heartbeat runs the dead man's switch of the hub: it pings the heartbeat_url
// push monitor while the hub is healthy, and the backup monitor after each good
// backup. See pm2go-ops-logging.md.
type Heartbeat struct {
	store  *Store
	health func() (bool, string)

	base    context.Context
	stopAll context.CancelFunc
	mu      sync.Mutex
	cancel  context.CancelFunc
	main    *heartbeat.Client
	backup  *heartbeat.Client
	done    chan struct{}
}

// NewHeartbeat builds the manager. Call Apply to start it.
func NewHeartbeat(store *Store, health func() (bool, string)) *Heartbeat {
	base, stop := context.WithCancel(context.Background())
	return &Heartbeat{store: store, health: health, base: base, stopAll: stop}
}

// Apply (re)starts the heartbeat from the current settings. It is called at
// start and after the settings change.
func (h *Heartbeat) Apply() {
	o := LoadOpsSettings(h.store)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
		<-h.done
		h.cancel = nil
	}
	h.main, h.backup = nil, nil
	if o.HeartbeatBackupURL != "" {
		h.backup = &heartbeat.Client{URL: o.HeartbeatBackupURL, Logger: slog.Default().With("component", "backup-heartbeat")}
	}
	if o.HeartbeatURL == "" {
		return
	}
	c := &heartbeat.Client{URL: o.HeartbeatURL, Interval: time.Duration(o.EffectiveInterval()) * time.Second,
		Logger: slog.Default().With("component", "heartbeat")}
	if o.EffectiveWhen() == HeartbeatWhenHealthy {
		c.Healthy = h.health
	}
	h.main = c
	ctx, cancel := context.WithCancel(h.base)
	h.cancel, h.done = cancel, make(chan struct{})
	go func() { defer close(h.done); c.Run(ctx) }()
	slog.Info("heartbeat started", "host", heartbeat.Host(o.HeartbeatURL), "interval_s", o.EffectiveInterval(), "when", o.EffectiveWhen())
}

// Stop ends the heartbeat loop.
func (h *Heartbeat) Stop() {
	h.stopAll()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
		<-h.done
		h.cancel = nil
	}
}

// PingBackup tells the backup monitor that a backup succeeded. The backup job
// (#133) calls it only after a good backup. It does nothing without
// heartbeat_backup_url.
func (h *Heartbeat) PingBackup(ctx context.Context) error {
	h.mu.Lock()
	c := h.backup
	h.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.Beat(ctx)
}

// HeartbeatStatus is what the dashboard shows.
type HeartbeatStatus struct {
	Main   heartbeat.Status `json:"main"`
	Backup heartbeat.Status `json:"backup"`
}

// Status returns the state of both heartbeats. It never contains a URL.
func (h *Heartbeat) Status() HeartbeatStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	var s HeartbeatStatus
	if h.main != nil {
		s.Main = h.main.Status()
	}
	if h.backup != nil {
		s.Backup = h.backup.Status()
	}
	return s
}

// logFlushFailures tracks log store write errors between health checks.
type healthState struct {
	mu         sync.Mutex
	lastWriteE int64
}

// hubHealth builds the health function of the heartbeat: database reachable,
// all migrations applied, agent ingest alive, alert engine ticked in the last
// minute and the last log flush without write errors.
func hubHealth(store *Store, reg *Registry, engine *Engine, logs *LogStore, now func() time.Time) func() (bool, string) {
	st := &healthState{}
	return func() (bool, string) {
		if err := store.db.Ping(); err != nil {
			return false, "database unreachable"
		}
		var cur int
		if err := store.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&cur); err != nil {
			return false, "database unreachable"
		}
		if want := migrations[len(migrations)-1].version; cur < want {
			return false, fmt.Sprintf("migration incomplete (at %d of %d)", cur, want)
		}
		if engine != nil {
			if t := engine.LastTick(); t.IsZero() || now().Sub(t) > time.Minute {
				return false, "alert engine has not run in the last minute"
			}
		}
		if reg != nil {
			if ok, why := reg.IngestHealthy(now()); !ok {
				return false, why
			}
		}
		if logs != nil {
			st.mu.Lock()
			n := logs.writeErrors.Load()
			bad := n > st.lastWriteE
			st.lastWriteE = n
			st.mu.Unlock()
			if bad {
				return false, "log store write failed since the last check"
			}
		}
		return true, ""
	}
}

// IngestHealthy reports whether connected agents deliver metrics: with at least
// one connected agent, some metric must have arrived in the last 3 minutes.
func (r *Registry) IngestHealthy(now time.Time) (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.agents) == 0 {
		return true, ""
	}
	var newest time.Time
	for _, t := range r.lastMet {
		if t.After(newest) {
			newest = t
		}
	}
	if !newest.IsZero() && now.Sub(newest) > 3*time.Minute {
		return false, "agents are connected but no metrics arrived for 3 minutes"
	}
	return true, ""
}

// LastTick is the time of the last alert rule evaluation (zero before the first).
func (e *Engine) LastTick() time.Time {
	n := e.tick.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}
