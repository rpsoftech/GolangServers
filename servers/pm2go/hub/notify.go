package hub

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const settingChannels = "channels"

// maxQueued bounds the backlog per destination. A destination that is down
// for long loses the oldest-first overflow instead of growing memory.
const maxQueued = 256

// Route says where a message goes. Both lists empty means every enabled
// destination whose minimum level allows it. Chats are Telegram chat ids and
// exist so rules written before destinations keep working.
type Route struct {
	Destinations []string
	Chats        []string
	HistoryID    int64 // alert_history row the delivery results attach to, 0 = none
}

type job struct {
	ch   Channel
	d    Destination
	msg  Message
	hist int64
}

type destQueue struct {
	jobs    []job
	running bool
	last    time.Time
}

// lastResult is the newest recorded delivery of a destination.
type lastResult struct {
	TS     int64  `json:"ts"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// Delivery statuses.
const (
	DeliveryOK         = "ok"
	DeliveryFailed     = "failed"
	DeliverySuppressed = "suppressed" // quiet hours
	DeliveryDropped    = "dropped"    // queue full
)

// Dispatcher owns the configured destinations and delivers messages to them:
// one queue and worker per destination (a slow destination never delays
// another), a minimum interval between sends, retries with backoff for
// transient failures, and a recorded result per delivery.
type Dispatcher struct {
	store   *Store
	client  *http.Client
	apiBase string      // Telegram API base, overridable for tests
	smtpTLS *tls.Config // nil = verify normally; tests trust their own certificate
	// interval is the minimum gap between two sends to one destination.
	interval func(kind string) time.Duration
	// backoff is the wait before retry number attempt (1 = first retry).
	backoff     func(attempt int) time.Duration
	maxAttempts int

	mu      sync.Mutex
	dests   []Destination
	queues  map[string]*destQueue
	pending atomic.Int64
}

// Notifier is the former name of Dispatcher.
type Notifier = Dispatcher

func defaultInterval(kind string) time.Duration {
	switch kind {
	case KindTelegram:
		return 1100 * time.Millisecond // Telegram allows about one message per second per chat
	case KindSlack:
		return time.Second // Slack incoming webhooks: about one per second
	}
	return 0
}

func NewDispatcher(store *Store) *Dispatcher {
	d := &Dispatcher{store: store, client: &http.Client{Timeout: 10 * time.Second}, apiBase: "https://api.telegram.org",
		interval: defaultInterval, maxAttempts: 4, queues: map[string]*destQueue{},
		backoff: func(attempt int) time.Duration { return time.Duration(1<<attempt) * time.Second }} // 2 s, 4 s, 8 s
	var list []Destination
	if ok, err := store.GetSetting(settingChannels, &list); err != nil {
		log.Printf("alert channels: cannot read settings: %v", err)
	} else if ok {
		d.dests = list
	}
	return d
}

// NewNotifier is the former constructor name.
func NewNotifier(store *Store) *Dispatcher { return NewDispatcher(store) }

// Pending is the number of messages queued or being delivered.
func (d *Dispatcher) Pending() int { return int(d.pending.Load()) }

func (d *Dispatcher) opts() chanOpts {
	return chanOpts{client: d.client, telegramBase: d.apiBase, smtpTLS: d.smtpTLS}
}

// ---- destination CRUD ----

func copyDest(x Destination) Destination {
	x.To = append([]string(nil), x.To...)
	if x.QuietHours != nil {
		q := *x.QuietHours
		x.QuietHours = &q
	}
	return x
}

// List returns every destination including secrets. Callers expose view() only.
func (d *Dispatcher) List() []Destination {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Destination, len(d.dests))
	for i, x := range d.dests {
		out[i] = copyDest(x)
	}
	return out
}

func (d *Dispatcher) Get(id string) (Destination, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, x := range d.dests {
		if x.ID == id {
			return copyDest(x), true
		}
	}
	return Destination{}, false
}

func (d *Dispatcher) persist() error { return d.store.PutSetting(settingChannels, d.dests) }

// Create validates and stores a new destination and returns it with its id.
func (d *Dispatcher) Create(x Destination) (Destination, error) {
	if err := x.Validate(); err != nil {
		return x, err
	}
	if err := x.requireSecrets(); err != nil {
		return x, err
	}
	x.ID = x.Kind + "-" + randHex(4)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dests = append(d.dests, copyDest(x))
	if err := d.persist(); err != nil {
		d.dests = d.dests[:len(d.dests)-1]
		return x, err
	}
	return copyDest(x), nil
}

// Update replaces a destination. An empty secret keeps the stored one.
// clearSecret drops the webhook signing secret; an empty smtp_user drops the SMTP password.
func (d *Dispatcher) Update(id string, x Destination, clearSecret bool) (Destination, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	idx := -1
	for i, o := range d.dests {
		if o.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		return x, errNoDestination
	}
	old := d.dests[idx]
	x.ID = id
	if x.Kind == "" {
		x.Kind = old.Kind
	}
	if x.Kind != old.Kind {
		return x, errors.New("kind cannot change")
	}
	if x.BotToken == "" {
		x.BotToken = old.BotToken
	}
	if x.URL == "" {
		x.URL = old.URL
	}
	if x.Secret == "" && !clearSecret {
		x.Secret = old.Secret
	}
	if x.SMTPPassword == "" && x.SMTPUser != "" {
		x.SMTPPassword = old.SMTPPassword
	}
	if err := x.Validate(); err != nil {
		return x, err
	}
	if err := x.requireSecrets(); err != nil {
		return x, err
	}
	d.dests[idx] = copyDest(x)
	if err := d.persist(); err != nil {
		d.dests[idx] = old
		return x, err
	}
	return copyDest(x), nil
}

var errNoDestination = errors.New("destination not found")

func (d *Dispatcher) Delete(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, o := range d.dests {
		if o.ID == id {
			old := append([]Destination(nil), d.dests...)
			d.dests = append(d.dests[:i:i], d.dests[i+1:]...)
			if err := d.persist(); err != nil {
				d.dests = old
				return err
			}
			return nil
		}
	}
	return errNoDestination
}

// ---- routing and queueing ----

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (r Route) selects(x Destination) bool {
	if len(r.Destinations) == 0 && len(r.Chats) == 0 {
		return true
	}
	return containsStr(r.Destinations, x.ID) || (x.Kind == KindTelegram && containsStr(r.Chats, x.ChatID))
}

// Notify queues m for every destination the route selects whose minimum
// level allows it. Messages below a destination's quiet-hours level are not
// queued; a "suppressed" delivery is recorded instead. It returns the number
// of destinations the message was queued for.
func (d *Dispatcher) Notify(m Message, r Route) int {
	if m.Time.IsZero() {
		m.Time = time.Now()
	}
	var start []string
	queued := 0
	d.mu.Lock()
	for _, x := range d.dests {
		if !x.Enabled || !r.selects(x) || levelRank[m.Level] < levelRank[x.MinLevel] {
			continue
		}
		if q := x.QuietHours; q != nil && q.active(m.Time) && levelRank[m.Level] < levelRank[q.MinLevel] {
			go d.record(r.HistoryID, x, DeliverySuppressed, 0, "quiet hours until "+q.End+" "+q.TZ)
			continue
		}
		ch := x.build(d.opts())
		if ch == nil {
			continue
		}
		dq := d.queues[x.ID]
		if dq == nil {
			dq = &destQueue{}
			d.queues[x.ID] = dq
		}
		if len(dq.jobs) >= maxQueued {
			log.Printf("alert channel %q: queue full, dropping a message", x.Name)
			go d.record(r.HistoryID, x, DeliveryDropped, 0, "queue full")
			continue
		}
		dq.jobs = append(dq.jobs, job{ch: ch, d: copyDest(x), msg: m, hist: r.HistoryID})
		d.pending.Add(1)
		queued++
		if !dq.running {
			dq.running = true
			start = append(start, x.ID)
		}
	}
	d.mu.Unlock()
	for _, id := range start {
		go d.work(id)
	}
	return queued
}

func (d *Dispatcher) work(id string) {
	for {
		d.mu.Lock()
		dq := d.queues[id]
		if len(dq.jobs) == 0 {
			dq.running = false
			d.mu.Unlock()
			return
		}
		j := dq.jobs[0]
		dq.jobs = dq.jobs[1:]
		wait := d.interval(j.d.Kind) - time.Since(dq.last)
		d.mu.Unlock()
		if wait > 0 {
			time.Sleep(wait)
		}
		attempts, err := d.deliver(j)
		d.mu.Lock()
		dq.last = time.Now()
		d.mu.Unlock()
		if err != nil {
			d.record(j.hist, j.d, DeliveryFailed, attempts, err.Error())
		} else {
			d.record(j.hist, j.d, DeliveryOK, attempts, "")
		}
		d.pending.Add(-1)
	}
}

// deliver sends with retries on transient failures (network, 5xx, 429). The
// returned error never contains a secret.
func (d *Dispatcher) deliver(j job) (int, error) {
	var err error
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = j.ch.Send(ctx, j.msg)
		cancel()
		if err == nil {
			return attempt, nil
		}
		shown := redactAll(err.Error(), j.d.secrets()...)
		retry, after := retryable(err)
		log.Printf("alert channel %q (%s): attempt %d failed: %s", j.d.Name, j.d.Kind, attempt, shown)
		if !retry || attempt >= d.maxAttempts {
			return attempt, errors.New(shown)
		}
		if after <= 0 {
			after = d.backoff(attempt)
		}
		time.Sleep(after)
	}
}

// record stores one delivery result and updates the alert history row.
func (d *Dispatcher) record(hist int64, x Destination, status string, attempts int, msg string) {
	msg = clip(redactAll(msg, x.secrets()...), 300)
	_, err := d.store.db.Exec(`INSERT INTO alert_deliveries(ts,history_id,destination_id,destination,kind,status,attempts,error) VALUES(?,?,?,?,?,?,?,?)`,
		time.Now().UnixMilli(), hist, x.ID, x.Name, x.Kind, status, attempts, msg)
	if err != nil {
		log.Printf("record delivery: %v", err)
	}
	if hist == 0 {
		return
	}
	switch status {
	case DeliveryOK:
		_, err = d.store.db.Exec(`UPDATE alert_history SET notified=notified+1 WHERE id=?`, hist)
	case DeliveryFailed, DeliveryDropped:
		_, err = d.store.db.Exec(`UPDATE alert_history SET notify_error=? WHERE id=?`, clip(x.Name+": "+msg, 300), hist)
	}
	if err != nil {
		log.Printf("update alert history: %v", err)
	}
}

// Test sends one message to a destination right now (no queue, no retries, no
// quiet hours) and returns the delivery error, if any.
func (d *Dispatcher) Test(ctx context.Context, id string) error {
	x, ok := d.Get(id)
	if !ok {
		return errNoDestination
	}
	ch := x.build(d.opts())
	err := ch.Send(ctx, Message{State: StateTest, Level: "info", Rule: "Test message from pm2go", Server: "hub",
		Detail: "If you can read this, alerts to this destination work.", Time: time.Now()})
	if err != nil {
		err = errors.New(redactAll(err.Error(), x.secrets()...))
		d.record(0, x, DeliveryFailed, 1, err.Error())
		return err
	}
	d.record(0, x, DeliveryOK, 1, "")
	return nil
}

// LastDeliveries maps destination id to its newest recorded delivery.
func (d *Dispatcher) LastDeliveries() map[string]lastResult {
	out := map[string]lastResult{}
	rows, err := d.store.db.Query(`SELECT destination_id, ts, status, error FROM alert_deliveries
		WHERE id IN (SELECT MAX(id) FROM alert_deliveries GROUP BY destination_id)`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var r lastResult
		if rows.Scan(&id, &r.TS, &r.Status, &r.Error) == nil {
			out[id] = r
		}
	}
	return out
}

// Deliveries lists recorded results, newest first. historyID 0 = all.
func (d *Dispatcher) Deliveries(historyID int64, limit int) ([]map[string]any, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q, args := `SELECT id,ts,history_id,destination_id,destination,kind,status,attempts,error FROM alert_deliveries`, []any{}
	if historyID > 0 {
		q += ` WHERE history_id=?`
		args = append(args, historyID)
	}
	rows, err := d.store.db.Query(q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, ts, hist, attempts int64
		var did, name, kind, status, msg string
		if err := rows.Scan(&id, &ts, &hist, &did, &name, &kind, &status, &attempts, &msg); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "ts": ts, "history_id": hist, "destination_id": did, "destination": name,
			"kind": kind, "status": status, "attempts": attempts, "error": msg})
	}
	return out, rows.Err()
}

// ---- migration of the single Telegram setting ----

// legacyTelegram is the settings value `telegram` written before destinations existed.
type legacyTelegram struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token"`
	Chats    []struct {
		Name     string `json:"name"`
		ChatID   string `json:"chat_id"`
		MinLevel string `json:"min_level"`
	} `json:"chats"`
}

// migrateTelegramToChannels turns the `telegram` setting into one telegram
// destination per chat (key `channels`). It does nothing when `channels`
// exists or `telegram` does not. The old setting stays as it was. Rules keep
// working unchanged: Rule.Chats lists chat ids, which Route.Chats matches.
func migrateTelegramToChannels(tx *sql.Tx) error {
	var have int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM settings WHERE key=?`, settingChannels).Scan(&have); err != nil || have > 0 {
		return err
	}
	var raw string
	err := tx.QueryRow(`SELECT value FROM settings WHERE key='telegram'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var old legacyTelegram
	if json.Unmarshal([]byte(raw), &old) != nil {
		return nil
	}
	dests := []Destination{}
	used := map[string]bool{}
	for _, c := range old.Chats {
		if c.ChatID == "" {
			continue
		}
		id := "telegram-" + sanitizeID(c.ChatID)
		for n := 2; used[id]; n++ {
			id = fmt.Sprintf("telegram-%s-%d", sanitizeID(c.ChatID), n)
		}
		used[id] = true
		name := c.Name
		if name == "" {
			name = c.ChatID
		}
		lvl := c.MinLevel
		if !validLevel(lvl) {
			lvl = "warning"
		}
		dests = append(dests, Destination{ID: id, Kind: KindTelegram, Name: name, Enabled: old.Enabled && old.BotToken != "",
			MinLevel: lvl, BotToken: old.BotToken, ChatID: c.ChatID})
	}
	b, err := json.Marshal(dests)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?)`, settingChannels, string(b))
	return err
}

func sanitizeID(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}
