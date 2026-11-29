package hub

import (
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Scheduled backups, run history, retention ladder, staleness and retry.
// Behaviour and reasons: docs/knowledge-base/pm2go-backup.md.

const schemaV14 = `
CREATE TABLE IF NOT EXISTS backup_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  started_at INTEGER NOT NULL,
  finished_at INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL CHECK (kind IN ('scheduled','catchup','manual','cli')),
  status TEXT NOT NULL CHECK (status IN ('running','ok','failed','gave_up','pruned')),
  bytes INTEGER NOT NULL DEFAULT 0,
  files INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  path TEXT NOT NULL DEFAULT '',
  sha256 TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS backup_runs_started ON backup_runs(started_at);
`

// Setting keys (table settings).
const (
	setBackupSchedule  = "backup_schedule"       // "" (off), "daily HH:MM" or "every <duration>"
	setBackupKeepHours = "backup_keep_hours"     // keep every backup of the last N hours (default 24)
	setBackupMaxAge    = "backup_max_age"        // duration, "backup_stale" after this long without a good backup (default 36h)
	setBackupHeartbeat = "heartbeat_backup_url"  // pinged after a verified backup
	setBackupSince     = "backup_schedule_since" // unix ms the schedule was first set, reference while nothing succeeded yet
)

const (
	defaultKeepHours = 24
	defaultMaxAge    = 36 * time.Hour
	backupTries      = 5
	catchUpDelay     = 30 * time.Second
	stepEvery        = 15 * time.Second
	minEvery         = 5 * time.Minute
)

var retryBackoff = []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

// BackupRun is one row of backup_runs.
type BackupRun struct {
	ID         int64  `json:"id"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Bytes      int64  `json:"bytes"`
	Files      int    `json:"files"`
	Error      string `json:"error,omitempty"`
	Path       string `json:"-"`
	SHA256     string `json:"sha256,omitempty"`
}

func (s *Store) startBackupRun(kind string, at time.Time) (int64, error) {
	r, err := s.db.Exec(`INSERT INTO backup_runs(started_at,kind,status) VALUES(?,?,'running')`, at.UnixMilli(), kind)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Store) finishBackupRun(id int64, status string, at time.Time, bytes int64, files int, errText, path, sum string) error {
	_, err := s.db.Exec(`UPDATE backup_runs SET status=?, finished_at=?, bytes=?, files=?, error=?, path=?, sha256=? WHERE id=?`,
		status, at.UnixMilli(), bytes, files, errText, path, sum, id)
	return err
}

// RecordBackupRun stores a finished run (the command line records its runs this way).
func (s *Store) RecordBackupRun(r BackupRun) error {
	_, err := s.db.Exec(`INSERT INTO backup_runs(started_at,finished_at,kind,status,bytes,files,error,path,sha256) VALUES(?,?,?,?,?,?,?,?,?)`,
		r.StartedAt, r.FinishedAt, r.Kind, r.Status, r.Bytes, r.Files, r.Error, r.Path, r.SHA256)
	return err
}

func scanRuns(s *Store, where string, args ...any) ([]BackupRun, error) {
	rows, err := s.db.Query(`SELECT id,started_at,finished_at,kind,status,bytes,files,error,path,sha256 FROM backup_runs `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BackupRun
	for rows.Next() {
		var r BackupRun
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.FinishedAt, &r.Kind, &r.Status, &r.Bytes, &r.Files, &r.Error, &r.Path, &r.SHA256); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// BackupRuns lists the newest runs first.
func (s *Store) BackupRuns(limit int) ([]BackupRun, error) {
	return scanRuns(s, `ORDER BY id DESC LIMIT ?`, limit)
}

// BackupRun returns one run.
func (s *Store) BackupRun(id int64) (BackupRun, error) {
	rs, err := scanRuns(s, `WHERE id=?`, id)
	if err != nil || len(rs) == 0 {
		return BackupRun{}, errors.New("backup not found")
	}
	return rs[0], nil
}

// LastGoodBackup returns the newest run with status ok, if any.
func (s *Store) LastGoodBackup() (BackupRun, bool) {
	rs, err := scanRuns(s, `WHERE status='ok' ORDER BY finished_at DESC, id DESC LIMIT 1`)
	if err != nil || len(rs) == 0 {
		return BackupRun{}, false
	}
	return rs[0], true
}

// LastBackupOutcome returns the newest finished run of any status.
func (s *Store) LastBackupOutcome() (BackupRun, bool) {
	rs, err := scanRuns(s, `WHERE status<>'running' AND status<>'pruned' ORDER BY id DESC LIMIT 1`)
	if err != nil || len(rs) == 0 {
		return BackupRun{}, false
	}
	return rs[0], true
}

// BackupSettings are the effective backup settings.
type BackupSettings struct {
	Schedule     string        `json:"schedule"`
	KeepHours    int           `json:"keep_hours"`
	MaxAge       string        `json:"max_age"`
	HeartbeatSet bool          `json:"heartbeat_set"`
	maxAge       time.Duration `json:"-"`
	heartbeat    string
}

func (s *Store) backupSettings() BackupSettings {
	b := BackupSettings{KeepHours: defaultKeepHours, maxAge: defaultMaxAge}
	_, _ = s.GetSetting(setBackupSchedule, &b.Schedule)
	var kh int
	if ok, _ := s.GetSetting(setBackupKeepHours, &kh); ok && kh > 0 {
		b.KeepHours = kh
	}
	var ma string
	if ok, _ := s.GetSetting(setBackupMaxAge, &ma); ok {
		if d, err := time.ParseDuration(ma); err == nil && d >= time.Hour {
			b.maxAge = d
		}
	}
	b.MaxAge = b.maxAge.String()
	_, _ = s.GetSetting(setBackupHeartbeat, &b.heartbeat)
	b.HeartbeatSet = b.heartbeat != ""
	return b
}

// schedule is a parsed backup_schedule.
type schedule struct {
	daily bool
	h, m  int
	every time.Duration
}

func parseSchedule(s string) (schedule, error) {
	f := strings.Fields(strings.TrimSpace(s))
	switch {
	case len(f) == 2 && f[0] == "daily":
		hm := strings.Split(f[1], ":")
		if len(hm) != 2 {
			break
		}
		h, e1 := strconv.Atoi(hm[0])
		m, e2 := strconv.Atoi(hm[1])
		if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
			break
		}
		return schedule{daily: true, h: h, m: m}, nil
	case len(f) == 2 && f[0] == "every":
		d, err := time.ParseDuration(f[1])
		if err != nil || d < minEvery || d > 7*24*time.Hour {
			return schedule{}, fmt.Errorf("every: need a duration between %s and 168h", minEvery)
		}
		return schedule{every: d}, nil
	}
	return schedule{}, errors.New(`schedule must be empty (off), "daily HH:MM" or "every <duration>" such as "every 6h"`)
}

// next is the first run time after t.
func (s schedule) next(t time.Time) time.Time {
	if !s.daily {
		return t.Add(s.every)
	}
	n := time.Date(t.Year(), t.Month(), t.Day(), s.h, s.m, 0, 0, t.Location())
	if !n.After(t) {
		n = time.Date(t.Year(), t.Month(), t.Day()+1, s.h, s.m, 0, 0, t.Location())
	}
	return n
}

// ladderKeep decides which backups to keep: every one of the last keepHours
// hours, then the newest of each day for 7 days, of each ISO week for 5
// weeks, of each month for 12 months and of each year forever. The newest
// backup is always kept. Pure function of the times and now.
func ladderKeep(ts []time.Time, now time.Time, keepHours int) []bool {
	keep := make([]bool, len(ts))
	if len(ts) == 0 {
		return keep
	}
	newest := 0
	win := map[string]int{}
	consider := func(key string, i int) {
		if j, ok := win[key]; !ok || ts[i].After(ts[j]) {
			win[key] = i
		}
	}
	for i, t := range ts {
		if t.After(ts[newest]) {
			newest = i
		}
		u := t.UTC()
		age := now.Sub(t)
		if age < time.Duration(keepHours)*time.Hour {
			keep[i] = true
		}
		if age < 7*24*time.Hour {
			consider("d"+u.Format("2006-01-02"), i)
		}
		if age < 35*24*time.Hour {
			y, w := u.ISOWeek()
			consider(fmt.Sprintf("w%d-%02d", y, w), i)
		}
		if t.After(now.UTC().AddDate(0, -12, 0)) {
			consider("m"+u.Format("2006-01"), i)
		}
		consider("y"+u.Format("2006"), i)
	}
	for _, i := range win {
		keep[i] = true
	}
	keep[newest] = true
	return keep
}

// BackupManager runs backups on schedule and on request. One backup at a time.
type BackupManager struct {
	store *Store
	home  string
	now   func() time.Time
	rnd   func() float64
	ping  func(url string) error // heartbeat, replaced in tests

	run sync.Mutex // held while a backup runs

	mu       sync.Mutex // guards the scheduler state below
	started  time.Time
	nextAt   time.Time
	failures int
	retryAt  time.Time
	caughtUp bool
	staleEv  bool
}

// NewBackupManager marks runs left over from a crash as failed.
func NewBackupManager(store *Store, home string) *BackupManager {
	m := &BackupManager{store: store, home: home, now: time.Now, rnd: rand.Float64, ping: httpPing}
	m.started = m.now()
	_, _ = store.db.Exec(`UPDATE backup_runs SET status='failed', finished_at=?, error='interrupted by a hub restart' WHERE status='running'`, m.now().UnixMilli())
	return m
}

// Dir is where archives are written.
func (m *BackupManager) Dir() string { return filepath.Join(m.home, "backups") }

// RunNow makes one backup and records it. kind is scheduled, catchup or manual.
func (m *BackupManager) RunNow(kind string) (BackupRun, error) {
	if !m.run.TryLock() {
		return BackupRun{}, errors.New("a backup is already running")
	}
	defer m.run.Unlock()
	start := m.now()
	id, err := m.store.startBackupRun(kind, start)
	if err != nil {
		return BackupRun{}, err
	}
	dest := filepath.Join(m.Dir(), fmt.Sprintf("pm2go-hub-%s-%d.tar.gz", start.UTC().Format("20060102T150405Z"), id))
	res, err := CreateBackup(m.home, dest, BackupOptions{Now: m.now})
	if err == nil {
		// Only a backup that reads back with matching checksums counts as good.
		_, err = ReadArchive(dest, "")
	}
	end := m.now()
	if err != nil {
		os.Remove(dest)
		_ = m.store.finishBackupRun(id, "failed", end, 0, 0, err.Error(), "", "")
		r, _ := m.store.BackupRun(id)
		return r, err
	}
	if err := m.store.finishBackupRun(id, "ok", end, res.Bytes, res.Files, "", dest, res.SHA256); err != nil {
		return BackupRun{}, err
	}
	m.prune()
	if u := m.store.backupSettings().heartbeat; u != "" {
		if err := m.ping(u); err != nil {
			log.Printf("backup heartbeat failed: %v", err)
		}
	}
	r, _ := m.store.BackupRun(id)
	return r, nil
}

// prune applies the retention ladder to the good backups that are still on disk.
func (m *BackupManager) prune() {
	runs, err := scanRuns(m.store, `WHERE status='ok' ORDER BY id`)
	if err != nil {
		return
	}
	var live []BackupRun
	var ts []time.Time
	for _, r := range runs {
		if _, err := os.Stat(r.Path); err != nil {
			continue
		}
		live = append(live, r)
		ts = append(ts, time.UnixMilli(r.StartedAt))
	}
	keep := ladderKeep(ts, m.now(), m.store.backupSettings().KeepHours)
	for i, r := range live {
		if keep[i] {
			continue
		}
		if err := os.Remove(r.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("backup prune: %v", err)
			continue
		}
		_, _ = m.store.db.Exec(`UPDATE backup_runs SET status='pruned', path='' WHERE id=?`, r.ID)
	}
	// Old history rows of failed runs do not need to live forever.
	_, _ = m.store.db.Exec(`DELETE FROM backup_runs WHERE status IN ('failed','gave_up','pruned') AND started_at<?`, m.now().AddDate(-1, 0, 0).UnixMilli())
}

func (m *BackupManager) event(typ, reason string) {
	_, err := m.store.db.Exec(`INSERT INTO events(ts,server,name,inst,type,status,exit_code,reason,manual) VALUES(?,?,?,?,?,?,?,?,0)`,
		m.now().UnixMilli(), "hub", "backup", 0, typ, "", nil, reason)
	if err != nil {
		log.Printf("store event: %v", err)
	}
}

// staleness returns how old the last good backup is (or how long the
// schedule runs without one) and whether that is past the limit.
func (s *Store) backupAge(now time.Time, limit time.Duration, started time.Time) (time.Duration, bool) {
	var ref time.Time
	if r, ok := s.LastGoodBackup(); ok {
		ref = time.UnixMilli(r.FinishedAt)
	} else {
		var since int64
		if ok, _ := s.GetSetting(setBackupSince, &since); ok && since > 0 {
			ref = time.UnixMilli(since)
		} else {
			ref = started
		}
	}
	age := now.Sub(ref)
	return age, age > limit
}

func jitter(d time.Duration, f float64) time.Duration {
	return time.Duration(float64(d) * (0.8 + 0.4*f))
}

// Step does one scheduler pass at time now: runs a due backup, retries a
// failed one with backoff, runs a catch-up when the last good backup is
// stale, and raises or clears the stale event. Run calls it every 15 s;
// tests call it with a fake clock.
func (m *BackupManager) Step(now time.Time) {
	st := m.store.backupSettings()
	sc, err := parseSchedule(st.Schedule)
	if st.Schedule == "" || err != nil {
		m.mu.Lock()
		m.nextAt, m.failures = time.Time{}, 0
		m.mu.Unlock()
		return
	}
	var since int64
	if ok, _ := m.store.GetSetting(setBackupSince, &since); !ok {
		_ = m.store.PutSetting(setBackupSince, now.UnixMilli())
	}
	m.mu.Lock()
	if m.nextAt.IsZero() {
		m.nextAt = sc.next(now)
	}
	kind, due := "", false
	switch {
	case m.failures > 0:
		due, kind = !now.Before(m.retryAt), "scheduled"
	case !now.Before(m.nextAt):
		due, kind = true, "scheduled"
	case !m.caughtUp && now.Sub(m.started) >= catchUpDelay:
		m.caughtUp = true
		if _, stale := m.store.backupAge(now, st.maxAge, m.started); stale {
			due, kind = true, "catchup"
		}
	}
	if due && m.failures == 0 {
		m.nextAt = sc.next(now)
	}
	m.mu.Unlock()
	m.checkStale(now, st.maxAge)
	if due {
		m.attempt(kind, now)
		m.checkStale(now, st.maxAge)
	}
}

// checkStale raises the backup_stale event once per stale period.
func (m *BackupManager) checkStale(now time.Time, limit time.Duration) {
	_, stale := m.store.backupAge(now, limit, m.started)
	m.mu.Lock()
	raise := stale && !m.staleEv
	m.staleEv = stale
	m.mu.Unlock()
	if raise {
		m.event("backup_stale", fmt.Sprintf("no good backup for more than %s", limit))
	}
}

func (m *BackupManager) attempt(kind string, now time.Time) {
	run, err := m.RunNow(kind)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		m.failures = 0
		return
	}
	if run.ID == 0 { // never started (for example another backup was running)
		m.retryAt = now.Add(time.Minute)
		if m.failures == 0 {
			m.failures = 1
		}
		return
	}
	m.failures++
	log.Printf("backup failed (try %d of %d): %v", m.failures, backupTries, err)
	if m.failures >= backupTries {
		_, _ = m.store.db.Exec(`UPDATE backup_runs SET status='gave_up' WHERE id=?`, run.ID)
		m.event("backup_failed", fmt.Sprintf("backup failed %d times, giving up until the next scheduled run: %v", backupTries, err))
		m.failures = 0
		return
	}
	m.retryAt = now.Add(jitter(retryBackoff[m.failures-1], m.rnd()))
}

// Run steps the scheduler until stop closes.
func (m *BackupManager) Run(stop <-chan struct{}) {
	t := time.NewTicker(stepEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			m.Step(m.now())
		}
	}
}

// httpPing is the heartbeat: a GET that must answer 2xx. The URL may carry a
// token, so it is never logged.
func httpPing(url string) error {
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// startBackups creates the manager and starts its scheduler until stop closes.
func startBackups(store *Store, home string, stop <-chan struct{}) *BackupManager {
	m := NewBackupManager(store, home)
	go m.Run(stop)
	return m
}
