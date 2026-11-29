package hub

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/google/pprof/profile"
)

// Remote profiling storage (docs/knowledge-base/pm2go-profiling.md): metadata
// in table profiles, gzip files in <home>/profiles/<id>.pprof.gz, and the
// in-memory list of captures in flight.

const (
	// MaxProfileUpload is the largest profile the hub accepts.
	MaxProfileUpload  = 64 << 20
	defaultProfileMax = 100
	defaultProfileAge = 14 * 24 * time.Hour
	maxFinishedJobs   = 50
)

var profileKinds = map[string]bool{"cpu": true, "heap": true, "goroutine": true, "mutex": true, "block": true}

// ProfileMeta is one stored profile.
type ProfileMeta struct {
	ID        string `json:"id"`
	TS        int64  `json:"ts"`
	Server    string `json:"server"`
	Proc      string `json:"proc"`
	Instance  int    `json:"instance"`
	PID       int    `json:"pid"`
	Kind      string `json:"kind"`
	Seconds   int    `json:"seconds"`
	Size      int64  `json:"size"`
	CreatedBy string `json:"created_by"`
}

// ProfileJob is a capture the hub asked an agent for.
type ProfileJob struct {
	ID        string `json:"id"`
	Server    string `json:"server"`
	Proc      string `json:"proc"`
	Instance  *int   `json:"instance,omitempty"`
	Kind      string `json:"kind"`
	Seconds   int    `json:"seconds"`
	CreatedBy string `json:"created_by"`
	Started   int64  `json:"started"`
	Finished  int64  `json:"finished,omitempty"`
	State     string `json:"state"` // running, uploading, done, failed
	Error     string `json:"error,omitempty"`
}

type Profiles struct {
	db       *sql.DB
	dir      string
	MaxCount int
	MaxAge   time.Duration

	mu   sync.Mutex
	jobs map[string]*ProfileJob
}

func NewProfiles(store *Store, home string, maxCount, maxDays int) (*Profiles, error) {
	dir := filepath.Join(home, "profiles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	p := &Profiles{db: store.db, dir: dir, MaxCount: defaultProfileMax, MaxAge: defaultProfileAge, jobs: map[string]*ProfileJob{}}
	if maxCount > 0 {
		p.MaxCount = maxCount
	}
	if maxDays > 0 {
		p.MaxAge = time.Duration(maxDays) * 24 * time.Hour
	}
	return p, nil
}

func (p *Profiles) path(id string) string { return filepath.Join(p.dir, id+".pprof.gz") }

// ---- jobs ----

var errProfileBusy = errors.New("a capture of this process is already running")

// StartJob registers a capture. One capture runs at a time per process.
func (p *Profiles) StartJob(j ProfileJob) (*ProfileJob, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.jobs {
		if o.Server == j.Server && o.Proc == j.Proc && (o.State == "running" || o.State == "uploading") {
			return nil, errProfileBusy
		}
	}
	j.ID, j.Started, j.State = randHex(8), time.Now().UnixMilli(), "running"
	p.jobs[j.ID] = &j
	return &j, nil
}

// Job returns a copy of a job.
func (p *Profiles) Job(id string) (ProfileJob, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if j := p.jobs[id]; j != nil {
		return *j, true
	}
	return ProfileJob{}, false
}

func (p *Profiles) setState(id, state, errText string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	j := p.jobs[id]
	if j == nil {
		return
	}
	j.State, j.Error = state, errText
	if state == "done" || state == "failed" {
		j.Finished = time.Now().UnixMilli()
		p.trimJobsLocked()
	}
}

// trimJobsLocked forgets the oldest finished jobs beyond maxFinishedJobs.
func (p *Profiles) trimJobsLocked() {
	var done []*ProfileJob
	for _, j := range p.jobs {
		if j.State == "done" || j.State == "failed" {
			done = append(done, j)
		}
	}
	if len(done) <= maxFinishedJobs {
		return
	}
	sort.Slice(done, func(i, k int) bool { return done[i].Finished < done[k].Finished })
	for _, j := range done[:len(done)-maxFinishedJobs] {
		delete(p.jobs, j.ID)
	}
}

// Jobs lists captures in flight and recently finished, newest first.
func (p *Profiles) Jobs(server, proc string) []ProfileJob {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []ProfileJob{}
	for _, j := range p.jobs {
		if (server == "" || j.Server == server) && (proc == "" || j.Proc == proc) {
			out = append(out, *j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Started > out[k].Started })
	return out
}

// ---- storage ----

// Save validates an uploaded profile, stores it as gzip and records it. The
// job must exist; a failure leaves neither file nor row behind.
func (p *Profiles) Save(jobID string, body io.Reader, pid int) (ProfileMeta, error) {
	j, ok := p.Job(jobID)
	if !ok || j.State != "running" && j.State != "uploading" {
		return ProfileMeta{}, errors.New("unknown or finished capture")
	}
	raw, err := io.ReadAll(io.LimitReader(body, MaxProfileUpload+1))
	if err != nil {
		return ProfileMeta{}, err
	}
	if len(raw) > MaxProfileUpload {
		return ProfileMeta{}, fmt.Errorf("profile is larger than %d MB", MaxProfileUpload>>20)
	}
	if _, err := profile.Parse(bytes.NewReader(raw)); err != nil {
		return ProfileMeta{}, fmt.Errorf("not a valid pprof profile: %v", err)
	}
	gz := raw
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(raw)
		_ = zw.Close()
		gz = buf.Bytes()
	}
	path := p.path(j.ID)
	if err := os.WriteFile(path, gz, 0o600); err != nil {
		return ProfileMeta{}, err
	}
	inst := 0
	if j.Instance != nil {
		inst = *j.Instance
	}
	m := ProfileMeta{ID: j.ID, TS: time.Now().UnixMilli(), Server: j.Server, Proc: j.Proc, Instance: inst, PID: pid,
		Kind: j.Kind, Seconds: j.Seconds, Size: int64(len(gz)), CreatedBy: j.CreatedBy}
	if _, err := p.db.Exec(`INSERT INTO profiles(id,ts,server,proc,instance,pid,kind,seconds,size,created_by) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.TS, m.Server, m.Proc, m.Instance, m.PID, m.Kind, m.Seconds, m.Size, m.CreatedBy); err != nil {
		_ = os.Remove(path)
		return ProfileMeta{}, err
	}
	_ = p.Prune(time.Now())
	return m, nil
}

const profileCols = `id,ts,server,proc,instance,pid,kind,seconds,size,created_by`

func scanProfile(sc interface{ Scan(...any) error }) (ProfileMeta, error) {
	var m ProfileMeta
	err := sc.Scan(&m.ID, &m.TS, &m.Server, &m.Proc, &m.Instance, &m.PID, &m.Kind, &m.Seconds, &m.Size, &m.CreatedBy)
	return m, err
}

// List returns stored profiles, newest first (at most 500).
func (p *Profiles) List(server, proc string) ([]ProfileMeta, error) {
	q, args := `SELECT `+profileCols+` FROM profiles WHERE 1=1`, []any{}
	if server != "" {
		q, args = q+` AND server=?`, append(args, server)
	}
	if proc != "" {
		q, args = q+` AND proc=?`, append(args, proc)
	}
	rows, err := p.db.Query(q+` ORDER BY ts DESC, id LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProfileMeta{}
	for rows.Next() {
		m, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (p *Profiles) Get(id string) (ProfileMeta, error) {
	return scanProfile(p.db.QueryRow(`SELECT `+profileCols+` FROM profiles WHERE id=?`, id))
}

// Read returns the stored gzip bytes of a profile.
func (p *Profiles) Read(id string) ([]byte, error) {
	if _, err := p.Get(id); err != nil {
		return nil, err
	}
	return os.ReadFile(p.path(id))
}

// Delete removes a profile's file and row.
func (p *Profiles) Delete(id string) error {
	if _, err := p.Get(id); err != nil {
		return err
	}
	if err := os.Remove(p.path(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	_, err := p.db.Exec(`DELETE FROM profiles WHERE id=?`, id)
	return err
}

// Prune deletes profiles older than MaxAge and, beyond MaxCount, the oldest
// ones; their files go with them. It also removes files without a row.
func (p *Profiles) Prune(now time.Time) error {
	rows, err := p.db.Query(`SELECT id, ts FROM profiles ORDER BY ts DESC, id`)
	if err != nil {
		return err
	}
	var drop []string
	keep := map[string]bool{}
	n := 0
	cut := now.Add(-p.MaxAge).UnixMilli()
	for rows.Next() {
		var id string
		var ts int64
		if rows.Scan(&id, &ts) != nil {
			continue
		}
		if n++; n > p.MaxCount || ts < cut {
			drop = append(drop, id)
		} else {
			keep[id] = true
		}
	}
	rows.Close()
	for _, id := range drop {
		if err := os.Remove(p.path(id)); err != nil && !os.IsNotExist(err) {
			return err
		}
		if _, err := p.db.Exec(`DELETE FROM profiles WHERE id=?`, id); err != nil {
			return err
		}
	}
	// A file whose row is gone (a crash between the two steps) is garbage; the
	// age check keeps an upload that is being written from being removed.
	entries, _ := os.ReadDir(p.dir)
	for _, e := range entries {
		name := e.Name()
		id := name[:max(0, len(name)-len(".pprof.gz"))]
		if keep[id] || !isProfileFile(name) {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > time.Hour {
			if _, err := p.Get(id); err == sql.ErrNoRows {
				_ = os.Remove(filepath.Join(p.dir, name))
			}
		}
	}
	return nil
}

func isProfileFile(name string) bool {
	return len(name) > len(".pprof.gz") && name[len(name)-len(".pprof.gz"):] == ".pprof.gz"
}

// RunPruner prunes every hour until stop closes.
func (p *Profiles) RunPruner(stop <-chan struct{}) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			_ = p.Prune(time.Now())
		}
	}
}
