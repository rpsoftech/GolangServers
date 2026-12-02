package hub

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// mkHome creates a hub data directory with config, hub.db, logs.db and one profile file.
func mkHome(t *testing.T) (string, *Store, *LogStore) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "hub")
	if _, _, err := LoadConfig(home); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(home)
	if err != nil {
		t.Fatal(err)
	}
	lg, err := OpenLogStore(home, LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lg.Close(); st.Close() })
	if err := os.MkdirAll(filepath.Join(home, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "profiles", "p1.pprof.gz"), []byte("profile-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, st, lg
}

func openRO(path string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
}

func countRows(t *testing.T, home, db, q string) int {
	t.Helper()
	st := filepath.Join(home, db)
	d, err := openRO(st)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	if err := d.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBackupWhileWritingKeepsEveryEarlierRow(t *testing.T) {
	home, st, _ := mkHome(t)
	var n atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // a concurrent writer, like the agent ingest
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := st.db.Exec(`INSERT INTO events(ts,server,name,inst,type,status,exit_code,reason,manual) VALUES(?,?,?,?,?,?,?,?,0)`, time.Now().UnixMilli(), "s", "w", 0, "mark", "", nil, ""); err == nil {
				n.Add(1)
			}
		}
	}()
	for n.Load() < 200 {
		time.Sleep(time.Millisecond)
	}
	before := n.Load() // every row counted here is committed before the backup starts
	dest := filepath.Join(t.TempDir(), "b.tar.gz")
	res, err := CreateBackup(home, dest, BackupOptions{})
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if res.Files < 3 {
		t.Fatalf("files = %d", res.Files)
	}
	if fi, _ := os.Stat(dest); fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("archive mode = %v, want 0600", fi.Mode().Perm())
	}
	target := filepath.Join(t.TempDir(), "restored")
	if _, err := RestoreBackup(dest, target, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := checkIntegrity(filepath.Join(target, "hub.db")); err != nil {
		t.Fatal(err)
	}
	if got := int64(countRows(t, target, "hub.db", `SELECT COUNT(*) FROM events WHERE type='mark'`)); got < before {
		t.Fatalf("restored %d rows, want at least the %d written before the backup started", got, before)
	}
	if b, _ := os.ReadFile(filepath.Join(target, "profiles", "p1.pprof.gz")); string(b) != "profile-bytes" {
		t.Errorf("profile = %q", b)
	}
}

// rewrite rebuilds an archive: edit may change the manifest and the files (name to content).
func rewrite(t *testing.T, src, dst string, edit func(m *Manifest, files map[string][]byte)) {
	t.Helper()
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, _ := gzip.NewReader(f)
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	var m Manifest
	var order []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		if h.Name == manifestName {
			_ = json.Unmarshal(b, &m)
			continue
		}
		files[h.Name] = b
		order = append(order, h.Name)
	}
	edit(&m, files)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	put := func(name string, b []byte) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(b)
	}
	mb, _ := json.Marshal(m)
	put(manifestName, mb)
	for _, n := range order {
		if b, ok := files[n]; ok {
			put(n, b)
		}
	}
	for n, b := range files { // files added by edit
		found := false
		for _, o := range order {
			found = found || o == n
		}
		if !found {
			put(n, b)
		}
	}
	tw.Close()
	gw.Close()
	if err := os.WriteFile(dst, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestTamperedArchiveIsRejectedBeforeAnyChange(t *testing.T) {
	home, _, _ := mkHome(t)
	good := filepath.Join(t.TempDir(), "good.tar.gz")
	if _, err := CreateBackup(home, good, BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(t *testing.T, bad string){
		"changed byte": func(t *testing.T, bad string) {
			b, _ := os.ReadFile(good)
			b[len(b)/2] ^= 0xff
			os.WriteFile(bad, b, 0o600)
		},
		"changed content, manifest sums stale": func(t *testing.T, bad string) {
			rewrite(t, good, bad, func(m *Manifest, f map[string][]byte) { f["config.json"] = []byte(`{"tampered":true}`) })
		},
		"missing file": func(t *testing.T, bad string) {
			rewrite(t, good, bad, func(m *Manifest, f map[string][]byte) { delete(f, "profiles/p1.pprof.gz") })
		},
		"file not in manifest": func(t *testing.T, bad string) {
			rewrite(t, good, bad, func(m *Manifest, f map[string][]byte) { f["extra.txt"] = []byte("x") })
		},
		"path escape": func(t *testing.T, bad string) {
			rewrite(t, good, bad, func(m *Manifest, f map[string][]byte) {
				b := []byte("x")
				f["../evil"] = b
				m.Files = append(m.Files, BackupFile{Path: "../evil", Size: 1, SHA256: sum(b)})
			})
		},
		"wrong manifest version": func(t *testing.T, bad string) {
			rewrite(t, good, bad, func(m *Manifest, f map[string][]byte) { m.FormatVersion = 99 })
		},
		"schema newer than the binary": func(t *testing.T, bad string) {
			rewrite(t, good, bad, func(m *Manifest, f map[string][]byte) { m.Schemas["hub.db"] = 9999 })
		},
		"not an archive": func(t *testing.T, bad string) { os.WriteFile(bad, []byte("hello"), 0o600) },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			bad := filepath.Join(t.TempDir(), "bad.tar.gz")
			mk(t, bad)
			target := filepath.Join(t.TempDir(), "data")
			os.MkdirAll(target, 0o700)
			os.WriteFile(filepath.Join(target, "hub.db"), []byte("existing"), 0o600)
			_, err := RestoreBackup(bad, target, RestoreOptions{Force: true})
			if err == nil {
				t.Fatal("tampered archive was accepted")
			}
			if b, _ := os.ReadFile(filepath.Join(target, "hub.db")); string(b) != "existing" {
				t.Fatal("existing data was changed")
			}
			ents, _ := os.ReadDir(filepath.Dir(target))
			if len(ents) != 1 {
				t.Fatalf("leftovers next to the data directory: %v", ents)
			}
		})
	}
	if _, err := RestoreBackup(good, filepath.Join(t.TempDir(), "ok"), RestoreOptions{}); err != nil {
		t.Fatalf("untouched archive: %v", err)
	}
}

func TestRestoreRefusals(t *testing.T) {
	home, _, _ := mkHome(t)
	arch := filepath.Join(t.TempDir(), "a.tar.gz")
	if _, err := CreateBackup(home, arch, BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	target := filepath.Join(base, "data")
	os.MkdirAll(filepath.Join(target, "backups"), 0o700)
	os.WriteFile(filepath.Join(target, "hub.db"), []byte("old"), 0o600)
	os.WriteFile(filepath.Join(target, "backups", "keep.tar.gz"), []byte("prev"), 0o600)

	t.Run("existing data needs force", func(t *testing.T) {
		if _, err := RestoreBackup(arch, target, RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "--force") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a listener on the configured address refuses, even with force", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		os.WriteFile(filepath.Join(target, "config.json"), []byte(fmt.Sprintf(`{"listen":%q}`, ln.Addr().String())), 0o600)
		defer os.Remove(filepath.Join(target, "config.json"))
		if _, err := RestoreBackup(arch, target, RestoreOptions{Force: true}); err == nil || !strings.Contains(err.Error(), "listens") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a fresh pid file refuses, a stale one does not", func(t *testing.T) {
		pid := filepath.Join(target, "hub.pid")
		os.WriteFile(pid, []byte("1\n"), 0o600)
		if _, err := RestoreBackup(arch, target, RestoreOptions{Force: true}); err == nil || !strings.Contains(err.Error(), "hub is running") {
			t.Fatalf("err = %v", err)
		}
		old := time.Now().Add(-time.Hour)
		os.Chtimes(pid, old, old)
		if err := HubRunning(target); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("force keeps the previous data and the old archives", func(t *testing.T) {
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		res, err := RestoreBackup(arch, target, RestoreOptions{Force: true, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		if want := target + ".before-restore-20260102T030405Z"; res.Previous != want {
			t.Fatalf("previous = %q, want %q", res.Previous, want)
		}
		if b, _ := os.ReadFile(filepath.Join(res.Previous, "hub.db")); string(b) != "old" {
			t.Fatal("previous data was not kept")
		}
		if b, _ := os.ReadFile(filepath.Join(target, "backups", "keep.tar.gz")); string(b) != "prev" {
			t.Fatal("old archives were not carried over")
		}
		if err := checkIntegrity(filepath.Join(target, "hub.db")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRestoreWhenTheHomeCannotBeRenamed(t *testing.T) { // a Docker volume mount point
	home, _, _ := mkHome(t)
	arch := filepath.Join(t.TempDir(), "a.tar.gz")
	if _, err := CreateBackup(home, arch, BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "data")
	os.MkdirAll(filepath.Join(target, "backups"), 0o700)
	os.WriteFile(filepath.Join(target, "hub.db"), []byte("old"), 0o600)
	os.WriteFile(filepath.Join(target, "backups", "keep.tar.gz"), []byte("prev"), 0o600)
	rn := func(a, b string) error {
		if a == target {
			return fmt.Errorf("device or resource busy")
		}
		return os.Rename(a, b)
	}
	res, err := RestoreBackup(arch, target, RestoreOptions{Force: true, renameDir: rn})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(res.Previous, "hub.db")); string(b) != "old" {
		t.Fatal("previous data not kept")
	}
	if b, _ := os.ReadFile(filepath.Join(target, "backups", "keep.tar.gz")); string(b) != "prev" {
		t.Fatal("old archives lost")
	}
	if err := checkIntegrity(filepath.Join(target, "hub.db")); err != nil {
		t.Fatal(err)
	}
}

func TestNoLogsNoProfiles(t *testing.T) {
	home, _, _ := mkHome(t)
	arch := filepath.Join(t.TempDir(), "a.tar.gz")
	res, err := CreateBackup(home, arch, BackupOptions{NoLogs: true, NoProfiles: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Manifest.Files {
		if f.Path == "logs.db" || strings.HasPrefix(f.Path, "profiles/") {
			t.Errorf("unexpected %s", f.Path)
		}
	}
	if _, ok := res.Manifest.Schemas["logs.db"]; ok {
		t.Error("schema entry for logs.db")
	}
}

// ---- retention ladder ----

func TestLadderKeep(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var ts []time.Time
	for h := 0; h < 24*400; h += 6 { // a backup every 6 hours for 400 days
		ts = append(ts, now.Add(-time.Duration(h)*time.Hour))
	}
	keep := ladderKeep(ts, now, 24)
	var kept []time.Time
	for i, k := range keep {
		if k {
			kept = append(kept, ts[i])
		}
	}
	age := func(d time.Duration) (n int) {
		for _, k := range kept {
			if now.Sub(k) < d {
				n++
			}
		}
		return
	}
	if got := age(24 * time.Hour); got != 4 {
		t.Errorf("last 24 h: kept %d, want all 4", got)
	}
	if got := age(7 * 24 * time.Hour); got < 7 || got > 11 {
		t.Errorf("last 7 days: kept %d, want about one per day on top of the recent ones", got)
	}
	if len(kept) > 4+8+6+13+3 {
		t.Errorf("kept %d of %d: ladder does not thin out", len(kept), len(ts))
	}
	if !keep[0] {
		t.Error("newest backup must be kept")
	}
	// Deterministic: same input, same result.
	again := ladderKeep(ts, now, 24)
	for i := range keep {
		if keep[i] != again[i] {
			t.Fatal("not deterministic")
		}
	}
	// A single old backup is the newest good one and survives.
	old := []time.Time{now.Add(-3 * 365 * 24 * time.Hour)}
	if !ladderKeep(old, now, 24)[0] {
		t.Error("the only backup must never be pruned")
	}
}

// ---- scheduler with a fake clock ----

type clk struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clk) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clk) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newMgr(t *testing.T) (*BackupManager, *clk, string, *Store) {
	home, st, _ := mkHome(t)
	c := &clk{t: time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC)}
	m := NewBackupManager(st, home)
	m.now = c.now
	m.started = c.now()
	m.rnd = func() float64 { return 0.5 }
	m.ping = func(string) error { return nil }
	return m, c, home, st
}

func events(t *testing.T, st *Store, typ string) int {
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM events WHERE type=?`, typ).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestScheduledBackupRotationAndHeartbeat(t *testing.T) {
	m, c, home, st := newMgr(t)
	var pings atomic.Int32
	m.ping = func(string) error { pings.Add(1); return nil }
	st.PutSetting(setBackupSchedule, "daily 03:00")
	st.PutSetting(setBackupHeartbeat, "https://hc.example/ping/secret")
	st.PutSetting(setBackupKeepHours, 24)
	m.Step(c.now()) // arms the schedule
	for day := 0; day < 40; day++ {
		c.add(24 * time.Hour)
		m.Step(c.now())
	}
	runs, _ := st.BackupRuns(500)
	ok := 0
	for _, r := range runs {
		if r.Status == "ok" {
			ok++
		}
	}
	if ok == 0 || pings.Load() != 40 {
		t.Fatalf("ok runs = %d, heartbeats = %d, want 40 pings", ok, pings.Load())
	}
	files, _ := filepath.Glob(filepath.Join(home, "backups", "*.tar.gz"))
	if len(files) >= 40 || len(files) < 10 {
		t.Fatalf("%d archives on disk after 40 daily runs: the ladder should thin them out to between 10 and 39", len(files))
	}
	last, good := st.LastGoodBackup()
	if !good || last.Path == "" {
		t.Fatal("no good backup recorded")
	}
	if _, err := os.Stat(last.Path); err != nil {
		t.Fatalf("newest backup was pruned: %v", err)
	}
}

func TestFailureRetriesThenGivesUpAndRaisesEvent(t *testing.T) {
	m, c, home, st := newMgr(t)
	var pings atomic.Int32
	m.ping = func(string) error { pings.Add(1); return nil }
	st.PutSetting(setBackupSchedule, "daily 03:00")
	st.PutSetting(setBackupHeartbeat, "https://hc.example/ping")
	os.Remove(filepath.Join(home, "config.json")) // makes every backup fail
	m.Step(c.now())
	c.add(2 * time.Hour) // 03:00
	m.Step(c.now())
	wait := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for _, w := range wait {
		runs, _ := st.BackupRuns(50)
		n := len(runs)
		c.add(w - time.Second)
		m.Step(c.now()) // too early
		if r2, _ := st.BackupRuns(50); len(r2) != n {
			t.Fatalf("retried before the %s backoff", w)
		}
		c.add(time.Second)
		m.Step(c.now())
	}
	runs, _ := st.BackupRuns(50)
	if len(runs) != 5 || runs[0].Status != "gave_up" {
		t.Fatalf("runs = %+v, want five tries and a final gave_up", runs)
	}
	if events(t, st, "backup_failed") != 1 {
		t.Fatal("no backup_failed event")
	}
	if pings.Load() != 0 {
		t.Fatal("heartbeat sent after failed backups")
	}
}

func TestCatchUpAndStaleWarning(t *testing.T) {
	m, c, _, st := newMgr(t)
	st.PutSetting(setBackupSchedule, "daily 03:00")
	m.Step(c.now())
	c.add(10 * time.Second)
	m.Step(c.now())
	if r, _ := st.BackupRuns(5); len(r) != 0 {
		t.Fatal("catch-up before the start-up delay")
	}
	c.add(catchUpDelay)
	m.Step(c.now()) // never had a good backup, but not stale yet (no reference age)
	if r, _ := st.BackupRuns(5); len(r) != 0 {
		t.Fatalf("catch-up although the schedule just began: %+v", r)
	}
	// A hub that was down: last good backup is 3 days old at start-up.
	m2, c2, _, st2 := newMgr(t)
	st2.PutSetting(setBackupSchedule, "daily 03:00")
	st2.PutSetting(setBackupSince, c2.now().Add(-72*time.Hour).UnixMilli())
	c2.add(catchUpDelay + time.Second)
	m2.Step(c2.now())
	runs, _ := st2.BackupRuns(5)
	if len(runs) != 1 || runs[0].Kind != "catchup" || runs[0].Status != "ok" {
		t.Fatalf("runs = %+v, want one good catch-up", runs)
	}
	if events(t, st2, "backup_stale") != 1 {
		t.Fatal("stale event missing")
	}
	// Stale again later: schedule keeps failing to run (setting off then on is not needed, just age).
	c2.add(40 * time.Hour)
	st2.PutSetting(setBackupSchedule, "daily 03:00")
	m2.mu.Lock()
	m2.nextAt = c2.now().Add(100 * time.Hour) // pretend the run is far away
	m2.mu.Unlock()
	m2.Step(c2.now())
	if events(t, st2, "backup_stale") != 2 {
		t.Fatal("second stale event missing")
	}
}

func TestBackupAlertRules(t *testing.T) {
	e := setup(t)
	e.store.PutSetting(setBackupSchedule, "daily 03:00")
	e.store.PutSetting(setBackupSince, e.clock.Add(-48*time.Hour).UnixMilli())
	if _, err := e.eng.AddRule(Rule{Name: "stale", Enabled: true, Level: "critical", Type: TypeBackupStale}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.eng.AddRule(Rule{Name: "failed", Enabled: true, Level: "critical", Type: TypeBackupFailed}); err != nil {
		t.Fatal(err)
	}
	e.eng.Evaluate()
	var names []string
	for _, a := range e.eng.Active() {
		names = append(names, a.RuleName+"@"+a.Server)
	}
	if len(names) != 1 || names[0] != "stale@hub" {
		t.Fatalf("active = %v, want only stale@hub", names)
	}
	// A gave_up run fires the failed rule; a good run clears both.
	e.store.RecordBackupRun(BackupRun{StartedAt: e.clock.UnixMilli(), FinishedAt: e.clock.UnixMilli(), Kind: "scheduled", Status: "gave_up", Error: "boom"})
	e.eng.Evaluate()
	if len(e.eng.Active()) != 2 {
		t.Fatalf("active = %+v", e.eng.Active())
	}
	now := e.clock.UnixMilli()
	e.store.RecordBackupRun(BackupRun{StartedAt: now, FinishedAt: now + 1, Kind: "manual", Status: "ok", Path: "x"})
	e.advance(time.Second)
	e.advance(recoverAfter + time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("still active after a good backup: %+v", a)
	}
}

func TestScheduleParse(t *testing.T) {
	for _, bad := range []string{"daily", "daily 25:00", "daily 3", "every 1m", "weekly", "every 999h"} {
		if _, err := parseSchedule(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	s, err := parseSchedule("daily 03:00")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.next(time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("next = %v", got)
	}
	e, _ := parseSchedule("every 6h")
	if got := e.next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); got.Hour() != 6 {
		t.Errorf("every next = %v", got)
	}
}

// ---- API, download and the round trip ----

func TestRoundTripThroughTheHub(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "hub")
	cfg, _, err := LoadConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	in, err := NewInstance(home, cfg, InstanceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(in.Handler())
	// data: user, rule, deployment, log line, profile file
	u, err := in.store.CreateUser("alice", "correct-horse-battery", roleAdmin, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.api.engine.AddRule(Rule{Name: "cpu-hot", Enabled: true, Level: "warning", Type: TypeSystemCPU, Threshold: 90}); err != nil {
		t.Fatal(err)
	}
	in.store.db.Exec(`INSERT INTO deployments(ts,server,name,revision) VALUES(?,?,?,?)`, time.Now().UnixMilli(), "box1", "web", "abc123")
	in.logs.Enqueue("box1", []common.LogLine{{TS: time.Now().UnixMilli(), Name: "web", Stream: "out", Line: "hello round trip marker"}})
	in.logs.Flush()
	os.MkdirAll(filepath.Join(home, "profiles"), 0o700)
	os.WriteFile(filepath.Join(home, "profiles", "x.pprof.gz"), []byte("pp"), 0o600)
	cookie := mkSession(t, in.api, u)
	adm := authz{cookie: cookie}

	// take the backup through the API and download it
	r := do(t, srv, "POST", "/api/backups", "", adm)
	if r.StatusCode != 200 {
		t.Fatalf("create backup = %d %s", r.StatusCode, bodyOf(r))
	}
	var run BackupRun
	json.NewDecoder(r.Body).Decode(&run)
	dl := do(t, srv, "GET", fmt.Sprintf("/api/backups/%d/download", run.ID), "", adm)
	if dl.StatusCode != 200 || dl.Header.Get("Content-Disposition") == "" {
		t.Fatalf("download = %d", dl.StatusCode)
	}
	archive := filepath.Join(base, "download.tar.gz")
	b, _ := io.ReadAll(dl.Body)
	os.WriteFile(archive, b, 0o600)
	made, _ := filepath.Glob(filepath.Join(home, "backups", "pm2go-hub-*.tar.gz"))
	if len(made) != 1 {
		t.Fatalf("archives below <home>/backups: %v, want one", made)
	}
	// the archive is not served as a static file
	for _, p := range []string{"/backups/" + filepath.Base(made[0]), "/" + filepath.Base(made[0])} {
		if rr := do(t, srv, "GET", p, "", adm); rr.StatusCode == 200 && strings.Contains(rr.Header.Get("Content-Type"), "gzip") {
			t.Fatalf("%s served the archive", p)
		}
	}
	srv.Close()
	in.Close()

	// wipe and restore
	os.RemoveAll(home)
	if _, err := RestoreBackup(archive, home, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg2, created, err := LoadConfig(home)
	if err != nil || created || cfg2.SessionSecret != cfg.SessionSecret {
		t.Fatalf("config after restore: created=%v err=%v", created, err)
	}
	in2, err := NewInstance(home, cfg2, InstanceOptions{})
	if err != nil {
		t.Fatalf("hub does not start on restored data: %v", err)
	}
	defer in2.Close()
	srv2 := httptest.NewServer(in2.Handler())
	defer srv2.Close()
	u2, err := in2.store.GetUser(u.ID)
	if err != nil || u2.Username != "alice" {
		t.Fatalf("user after restore: %+v %v", u2, err)
	}
	adm2 := authz{cookie: mkSession(t, in2.api, u2)}
	for path, want := range map[string]string{
		"/api/alerts/rules":         "cpu-hot",
		"/api/deployments":          "abc123",
		"/api/logs/search?q=marker": "hello round trip marker",
		"/api/backups":              fmt.Sprint(run.ID),
	} {
		rr := do(t, srv2, "GET", path, "", adm2)
		if body := bodyOf(rr); rr.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("GET %s = %d, body lacks %q: %.200s", path, rr.StatusCode, want, body)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, "profiles", "x.pprof.gz")); string(b) != "pp" {
		t.Error("profile not restored")
	}
}

func TestDownloadOnlyServesFilesInTheBackupDirectory(t *testing.T) {
	srv, api, _ := newAPI(t)
	home := t.TempDir()
	api.backup = NewBackupManager(api.store, home)
	outside := filepath.Join(t.TempDir(), "secret.tar.gz")
	os.WriteFile(outside, []byte("top secret"), 0o600)
	api.store.RecordBackupRun(BackupRun{StartedAt: 1, FinishedAt: 2, Kind: "cli", Status: "ok", Path: outside})
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
	op := authz{cookie: mkSession(t, api, mkUser(t, api, "op", roleOperator))}
	if r := do(t, srv, "GET", "/api/backups/1/download", "", ad); r.StatusCode != 404 {
		t.Fatalf("file outside <home>/backups = %d, want 404", r.StatusCode)
	}
	if r := do(t, srv, "GET", "/api/backups/1/download", "", op); r.StatusCode != 403 {
		t.Fatalf("operator download = %d, want 403", r.StatusCode)
	}
}

func TestSettingsAPIValidates(t *testing.T) {
	srv, api, _ := newAPI(t)
	ad := authz{cookie: mkSession(t, api, mkUser(t, api, "ad", roleAdmin))}
	for body, want := range map[string]int{
		`{"schedule":"daily 03:00","keep_hours":48,"max_age":"30h","heartbeat_url":"https://x/y"}`: 200,
		`{"schedule":"whenever"}`:           400,
		`{"keep_hours":0}`:                  400,
		`{"max_age":"5m"}`:                  400,
		`{"heartbeat_url":"ftp://x"}`:       400,
		`{"heartbeat_url":"http://"}`:       400,
		`{"heartbeat_url":"https:///path"}`: 400,
	} {
		if r := do(t, srv, "PUT", "/api/backups/settings", body, ad); r.StatusCode != want {
			t.Errorf("%s = %d, want %d", body, r.StatusCode, want)
		}
	}
	r := do(t, srv, "GET", "/api/backups", "", ad)
	body := bodyOf(r)
	if strings.Contains(body, "https://x/y") || !strings.Contains(body, `"heartbeat_set":true`) {
		t.Errorf("settings view leaks or lacks the heartbeat flag: %s", body)
	}
}

func TestBackupCommandRoundTrip(t *testing.T) {
	home, st, _ := mkHome(t)
	st.Close()
	t.Setenv("PMGO_HUB_HOME", home)
	var out bytes.Buffer
	dest := filepath.Join(t.TempDir(), "cli.tar.gz")
	if h, err := RunBackupCommand([]string{"backup", "--out", dest, "--no-logs"}, &out); !h || err != nil {
		t.Fatalf("backup: %v %s", err, out.String())
	}
	if !strings.Contains(out.String(), "WARNING") {
		t.Error("no secrets warning")
	}
	target := filepath.Join(t.TempDir(), "restored")
	t.Setenv("PMGO_HUB_HOME", target)
	out.Reset()
	if h, err := RunBackupCommand([]string{"restore", dest}, &out); !h || err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := RunBackupCommand([]string{"restore", dest, "--force"}, &out); err != nil {
		t.Fatalf("restore --force with the flag after the file: %v", err)
	}
	if h, _ := RunBackupCommand([]string{"--listen", ":1"}, &out); h {
		t.Error("hub flags must not be taken as a backup command")
	}
}

func TestRestoreWhenTheParentIsReadOnly(t *testing.T) { // /data in the hardened container: the parent is the read-only root
	if os.Getuid() == 0 || os.PathSeparator != '/' {
		t.Skip("needs a non-root user on a Unix file system")
	}
	home, _, _ := mkHome(t)
	arch := filepath.Join(t.TempDir(), "a.tar.gz")
	if _, err := CreateBackup(home, arch, BackupOptions{}); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	target := filepath.Join(parent, "data")
	os.MkdirAll(filepath.Join(target, "backups"), 0o700)
	os.WriteFile(filepath.Join(target, "hub.db"), []byte("old"), 0o600)
	os.Chmod(parent, 0o500)
	defer os.Chmod(parent, 0o700)
	res, err := RestoreBackup(arch, target, RestoreOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(res.Previous, "hub.db")); string(b) != "old" {
		t.Fatal("previous data not kept")
	}
	if err := checkIntegrity(filepath.Join(target, "hub.db")); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(target)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".restore-") {
			t.Errorf("staging directory left behind: %s", e.Name())
		}
	}
}
