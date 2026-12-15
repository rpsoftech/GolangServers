package hub

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Staged rollout of one release: a canary host first, a soak period, then the
// rest in batches; the first failure aborts the rollout and leaves the other
// hosts alone. All state is in SQLite (migration 9), so a hub restart does not
// lose it. See docs/knowledge-base/pm2go-ota.md, section 5.

// Rollout states, phases and host states.
const (
	rolloutRunning = "running"
	rolloutDone    = "done"
	rolloutAborted = "aborted"

	phaseCanary = "canary"
	phaseSoak   = "soak"
	phaseBatch  = "batch"

	hostWaiting = "waiting"
	hostSent    = "sent"
	hostUpdated = "updated"
	hostFailed  = "failed"
	hostSkipped = "skipped"

	defaultBatchPct       = 25
	defaultSoak           = 5 * time.Minute
	defaultRestartTimeout = 10 * time.Minute
	rolloutStepEvery      = 5 * time.Second
)

// rolloutFleet is what a rollout needs from the registry; tests supply fake
// agents.
type rolloutFleet interface {
	States() []ServerState
	Command(server string, cmd common.Command) error
}

type RolloutHost struct {
	Host    string `json:"host"`
	Batch   int    `json:"batch"` // 0 = canary
	State   string `json:"state"`
	From    string `json:"from"`
	SentAt  int64  `json:"sent_at,omitempty"`
	DoneAt  int64  `json:"done_at,omitempty"`
	Error   string `json:"error,omitempty"`
	Skipped string `json:"-"`
}

type Rollout struct {
	ID         int64         `json:"id"`
	Version    int           `json:"version"`
	Channel    string        `json:"channel"`
	State      string        `json:"state"`
	Phase      string        `json:"phase"`
	Canary     string        `json:"canary"`
	BatchPct   int           `json:"batch_percent"`
	SoakS      int           `json:"soak_s"`
	BatchIdx   int           `json:"batch_index"`
	PhaseSince int64         `json:"phase_since"`
	CreatedBy  string        `json:"created_by"`
	CreatedAt  int64         `json:"created_at"`
	FinishedAt int64         `json:"finished_at,omitempty"`
	Error      string        `json:"error,omitempty"`
	Hosts      []RolloutHost `json:"hosts"`
}

// RolloutRequest is what an admin sends.
type RolloutRequest struct {
	Version  int      `json:"version"`
	Channel  string   `json:"channel"`
	Canary   string   `json:"canary"`
	BatchPct int      `json:"batch_percent"`
	SoakS    int      `json:"soak_s"`
	Hosts    []string `json:"hosts"` // empty = every eligible online host
}

type Rollouts struct {
	store *Store
	fleet rolloutFleet
	now   func() time.Time
	// restartTimeout is how long a host may take to come back at the new version.
	restartTimeout time.Duration
	mu             sync.Mutex
}

func newRollouts(store *Store, fleet rolloutFleet) *Rollouts {
	return &Rollouts{store: store, fleet: fleet, now: time.Now, restartTimeout: defaultRestartTimeout}
}

// rolloutStore lets the registry create its Rollouts on first use.
type rolloutStore struct {
	once sync.Once
	ro   *Rollouts
}

// Rollouts returns the registry's rollout manager.
func (r *Registry) Rollouts() *Rollouts {
	r.rolls.once.Do(func() { r.rolls.ro = newRollouts(r.store, r) })
	return r.rolls.ro
}

// ---- eligibility ----

// eligible says whether a host can take part in a rollout to version/channel,
// and why not.
func eligible(s ServerState, version int, channel string) (bool, string) {
	switch {
	case !s.Online:
		return false, "offline"
	case s.Update == nil:
		return false, "agent does not report update status (too old)"
	case !s.Update.Published:
		return false, "development build"
	case s.Update.Mode == common.UpdateModeOff:
		return false, "updates are off on this host"
	case s.Update.Channel != channel:
		return false, "follows channel " + s.Update.Channel
	case s.Update.VersionNum >= version:
		return false, "already at v" + strconv.Itoa(s.Update.VersionNum)
	case s.Update.Pending:
		return false, "a previous update is not confirmed yet"
	}
	return true, ""
}

// platformHasRelease refuses a host whose own platform (for example
// windows/amd64) is known to have no release at the target version. Each host
// installs the build of its own os and arch, never another one. Without
// knowledge (no lookup yet) the host stays eligible and the host itself checks
// when it applies.
func platformHasRelease(fleet rolloutFleet, s ServerState, version int) (bool, string) {
	pl, ok := fleet.(interface {
		latestFor(ServerState) (latestInfo, bool)
	})
	if !ok {
		return true, ""
	}
	if li, known := pl.latestFor(s); known && li.Version < version {
		return false, fmt.Sprintf("no v%d release for %s/%s (newest is v%d)", version, li.OS, li.Arch, li.Version)
	}
	return true, ""
}

// ---- persistence ----

func (ro *Rollouts) load(id int64) (*Rollout, error) {
	r := &Rollout{}
	var fin sql.NullInt64
	err := ro.store.db.QueryRow(`SELECT id,version,channel,state,phase,canary,batch_pct,soak_s,batch_idx,phase_since,created_by,created_at,finished_at,error FROM rollouts WHERE id=?`, id).
		Scan(&r.ID, &r.Version, &r.Channel, &r.State, &r.Phase, &r.Canary, &r.BatchPct, &r.SoakS, &r.BatchIdx, &r.PhaseSince, &r.CreatedBy, &r.CreatedAt, &fin, &r.Error)
	if err != nil {
		return nil, err
	}
	r.FinishedAt = fin.Int64
	rows, err := ro.store.db.Query(`SELECT host,batch,state,from_version,sent_at,done_at,error FROM rollout_hosts WHERE rollout_id=? ORDER BY batch, host`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	r.Hosts = []RolloutHost{}
	for rows.Next() {
		var h RolloutHost
		var sent, done sql.NullInt64
		if err := rows.Scan(&h.Host, &h.Batch, &h.State, &h.From, &sent, &done, &h.Error); err != nil {
			return nil, err
		}
		h.SentAt, h.DoneAt = sent.Int64, done.Int64
		r.Hosts = append(r.Hosts, h)
	}
	return r, rows.Err()
}

// Active returns the running rollout, nil when none.
func (ro *Rollouts) Active() *Rollout {
	var id int64
	if ro.store.db.QueryRow(`SELECT id FROM rollouts WHERE state=?`, rolloutRunning).Scan(&id) != nil {
		return nil
	}
	r, _ := ro.load(id)
	return r
}

func (ro *Rollouts) Get(id int64) (*Rollout, error) { return ro.load(id) }

// List returns the newest rollouts without their host rows.
func (ro *Rollouts) List(limit int) []Rollout {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := ro.store.db.Query(`SELECT id FROM rollouts ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []Rollout{}
	for _, id := range ids {
		if r, err := ro.load(id); err == nil {
			out = append(out, *r)
		}
	}
	return out
}

func (ro *Rollouts) setHost(id int64, h RolloutHost) {
	_, err := ro.store.db.Exec(`UPDATE rollout_hosts SET state=?, sent_at=?, done_at=?, error=? WHERE rollout_id=? AND host=?`,
		h.State, nullInt(h.SentAt), nullInt(h.DoneAt), clip(h.Error, 300), id, h.Host)
	if err != nil {
		fmt.Println("rollout: write host:", err)
	}
}

func nullInt(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func (ro *Rollouts) setPhase(id int64, phase string, idx int, since int64) {
	_, _ = ro.store.db.Exec(`UPDATE rollouts SET phase=?, batch_idx=?, phase_since=? WHERE id=?`, phase, idx, since, id)
}

func (ro *Rollouts) finish(r *Rollout, state, reason string) {
	now := ro.now().UnixMilli()
	_, _ = ro.store.db.Exec(`UPDATE rollouts SET state=?, error=?, finished_at=? WHERE id=?`, state, clip(reason, 300), now, r.ID)
	action, ok := "update.rollout.done", true
	if state == rolloutAborted {
		action, ok = "update.rollout.abort", false
	}
	ro.store.Audit(AuditEntry{User: "rollout", Action: action, Target: strconv.FormatInt(r.ID, 10),
		Detail: fmt.Sprintf("v%d on %s: %s", r.Version, r.Channel, reason), Success: ok})
}

// ---- start and abort ----

// Start creates a rollout. It fails when one is already running or no host
// is eligible.
func (ro *Rollouts) Start(req RolloutRequest, user string) (*Rollout, error) {
	ro.mu.Lock()
	defer ro.mu.Unlock()
	if !common.ValidChannel(req.Channel) {
		return nil, errors.New("channel must be one of PRODUCTION, STAGING, DEVELOP")
	}
	if req.Version <= 0 {
		return nil, errors.New("version must be a positive number")
	}
	if req.BatchPct == 0 {
		req.BatchPct = defaultBatchPct
	}
	if req.BatchPct < 1 || req.BatchPct > 100 {
		return nil, errors.New("batch_percent must be between 1 and 100")
	}
	if req.SoakS == 0 {
		req.SoakS = int(defaultSoak / time.Second)
	}
	if req.SoakS < 0 || req.SoakS > 86400 {
		return nil, errors.New("soak_s must be between 0 and 86400")
	}
	if ro.Active() != nil {
		return nil, errors.New("another rollout is running")
	}
	want := map[string]bool{}
	for _, h := range req.Hosts {
		want[h] = true
	}
	var ok []ServerState
	var skipped []RolloutHost
	states := ro.fleet.States()
	sort.Slice(states, func(i, j int) bool { return states[i].Name < states[j].Name })
	for _, s := range states {
		if len(want) > 0 && !want[s.Name] {
			continue
		}
		good, why := eligible(s, req.Version, req.Channel)
		if good {
			good, why = platformHasRelease(ro.fleet, s, req.Version)
		}
		if good {
			ok = append(ok, s)
		} else {
			skipped = append(skipped, RolloutHost{Host: s.Name, State: hostSkipped, Error: why, From: s.Hello.Version})
		}
	}
	if len(ok) == 0 {
		return nil, errors.New("no eligible host (online, reporting update status, below the target version, on that channel, updates not off)")
	}
	canary := req.Canary
	if canary == "" {
		canary = ok[0].Name
	}
	canaryIdx := -1
	for i, s := range ok {
		if s.Name == canary {
			canaryIdx = i
		}
	}
	if canaryIdx < 0 {
		return nil, fmt.Errorf("canary %q is not an eligible host", canary)
	}
	rest := append(append([]ServerState{}, ok[:canaryIdx]...), ok[canaryIdx+1:]...)
	size := max(1, (len(ok)*req.BatchPct+99)/100)

	now := ro.now().UnixMilli()
	tx, err := ro.store.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO rollouts(version,channel,state,phase,canary,batch_pct,soak_s,batch_idx,phase_since,created_by,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		req.Version, req.Channel, rolloutRunning, phaseCanary, canary, req.BatchPct, req.SoakS, 0, now, clip(user, 100), now)
	if err != nil {
		return nil, fmt.Errorf("start rollout: %w", err)
	}
	id, _ := res.LastInsertId()
	add := func(h string, batch int, state, from, why string) error {
		_, err := tx.Exec(`INSERT INTO rollout_hosts(rollout_id,host,batch,state,from_version,error) VALUES(?,?,?,?,?,?)`, id, h, batch, state, from, why)
		return err
	}
	if err := add(canary, 0, hostWaiting, ok[canaryIdx].Hello.Version, ""); err != nil {
		return nil, err
	}
	for i, s := range rest {
		if err := add(s.Name, 1+i/size, hostWaiting, s.Hello.Version, ""); err != nil {
			return nil, err
		}
	}
	for _, h := range skipped {
		if err := add(h.Host, 0, hostSkipped, h.From, h.Error); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	ro.store.Audit(AuditEntry{User: user, Action: "update.rollout.start", Target: strconv.FormatInt(id, 10), Success: true,
		Detail: fmt.Sprintf("v%d on %s, canary %s, %d host(s), batches of %d%%, soak %ds", req.Version, req.Channel, canary, len(ok), req.BatchPct, req.SoakS)})
	return ro.load(id)
}

// Abort stops the running rollout. Hosts that were not reached stay as they are.
func (ro *Rollouts) Abort(id int64, user string) error {
	ro.mu.Lock()
	defer ro.mu.Unlock()
	r, err := ro.load(id)
	if err != nil {
		return errors.New("unknown rollout")
	}
	if r.State != rolloutRunning {
		return errors.New("the rollout is not running")
	}
	ro.finish(r, rolloutAborted, "aborted by "+clip(user, 100))
	return nil
}

// ---- the state machine ----

// Run advances the running rollout every few seconds until stop closes.
func (ro *Rollouts) Run(stop <-chan struct{}) {
	t := time.NewTicker(rolloutStepEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			ro.Step()
		}
	}
}

// Step does one pass over the running rollout. It reads everything from the
// database and the hosts' reported status, so it can be called after a hub
// restart and from tests with a fake clock.
func (ro *Rollouts) Step() {
	ro.mu.Lock()
	defer ro.mu.Unlock()
	r := ro.Active()
	if r == nil {
		return
	}
	byName := map[string]ServerState{}
	for _, s := range ro.fleet.States() {
		byName[s.Name] = s
	}
	now := ro.now()
	switch r.Phase {
	case phaseCanary:
		if ro.driveBatch(r, 0, byName, now) == batchDone {
			ro.setPhase(r.ID, phaseSoak, 0, now.UnixMilli())
			r.Phase, r.PhaseSince = phaseSoak, now.UnixMilli()
			ro.stepSoak(r, byName, now)
		}
	case phaseSoak:
		ro.stepSoak(r, byName, now)
	case phaseBatch:
		ro.stepBatch(r, byName, now)
	}
}

// stepSoak handles the soak phase: the canary must stay connected and healthy.
func (ro *Rollouts) stepSoak(r *Rollout, byName map[string]ServerState, now time.Time) {
	if r.Phase != phaseSoak {
		return
	}
	s, ok := byName[r.Canary]
	switch {
	case !ok || !s.Online:
		ro.fail(r, r.Canary, "the canary went offline during the soak period")
		return
	case s.ConnectedAt > r.PhaseSince:
		ro.fail(r, r.Canary, "the canary reconnected during the soak period")
		return
	case s.Update != nil && (s.Update.State == common.UpdateFailed || s.Update.State == common.UpdateRolledBack):
		ro.fail(r, r.Canary, "the canary reported "+s.Update.State+": "+s.Update.Error)
		return
	case s.Update == nil || s.Update.VersionNum != r.Version:
		ro.fail(r, r.Canary, "the canary no longer runs the new version")
		return
	}
	if now.UnixMilli()-r.PhaseSince >= int64(r.SoakS)*1000 {
		ro.setPhase(r.ID, phaseBatch, 1, now.UnixMilli())
		r.Phase, r.BatchIdx = phaseBatch, 1
		ro.stepBatch(r, byName, now)
	}
}

func (ro *Rollouts) stepBatch(r *Rollout, byName map[string]ServerState, now time.Time) {
	last := 0
	for _, h := range r.Hosts {
		if h.State != hostSkipped {
			last = max(last, h.Batch)
		}
	}
	if r.BatchIdx > last {
		ro.finish(r, rolloutDone, "all hosts updated")
		return
	}
	switch ro.driveBatch(r, r.BatchIdx, byName, now) {
	case batchDone:
		if r.BatchIdx >= last {
			ro.finish(r, rolloutDone, "all hosts updated")
			return
		}
		ro.setPhase(r.ID, phaseBatch, r.BatchIdx+1, now.UnixMilli())
		r.BatchIdx++
		ro.stepBatch(r, byName, now) // start the next batch in the same pass
	}
}

type batchResult int

const (
	batchBusy batchResult = iota
	batchDone
	batchFailed
)

// driveBatch sends the command to waiting hosts of a batch and checks the sent
// ones. It aborts the rollout on the first failure.
func (ro *Rollouts) driveBatch(r *Rollout, batch int, byName map[string]ServerState, now time.Time) batchResult {
	pending := 0
	for _, h := range r.Hosts {
		if h.Batch != batch || h.State == hostSkipped || h.State == hostUpdated {
			continue
		}
		switch h.State {
		case hostWaiting:
			s, ok := byName[h.Host]
			if !ok || !s.Online {
				ro.fail(r, h.Host, "the host went offline before it got the update")
				return batchFailed
			}
			if s.Update != nil && s.Update.VersionNum >= r.Version {
				h.State, h.DoneAt = hostUpdated, now.UnixMilli() // already there: nothing to send
				ro.setHost(r.ID, h)
				continue
			}
			h.SentAt = now.UnixMilli()
			err := ro.fleet.Command(h.Host, common.Command{Action: common.ActionUpdateApply, Version: r.Version, Channel: r.Channel})
			if err != nil {
				ro.fail(r, h.Host, "the update command failed: "+scrubUpdateText(err.Error()))
				return batchFailed
			}
			h.State = hostSent
			ro.setHost(r.ID, h)
			pending++
		case hostSent:
			s, ok := byName[h.Host]
			if ok && s.Update != nil && s.UpdateAt >= h.SentAt {
				u := s.Update
				if u.State == common.UpdateFailed || u.State == common.UpdateRolledBack {
					ro.fail(r, h.Host, "the host reported "+u.State+": "+u.Error)
					return batchFailed
				}
				if s.Online && u.VersionNum == r.Version && u.State == common.UpdateIdle && !u.Pending {
					h.State, h.DoneAt = hostUpdated, now.UnixMilli()
					ro.setHost(r.ID, h)
					continue
				}
			}
			if now.UnixMilli()-h.SentAt > ro.restartTimeout.Milliseconds() {
				ro.fail(r, h.Host, fmt.Sprintf("the host did not come back at v%d within %s", r.Version, ro.restartTimeout))
				return batchFailed
			}
			pending++
		}
	}
	if pending > 0 {
		return batchBusy
	}
	return batchDone
}

// fail marks the host failed and aborts the rollout.
func (ro *Rollouts) fail(r *Rollout, host, why string) {
	for _, h := range r.Hosts {
		if h.Host == host && h.State != hostSkipped {
			h.State, h.Error, h.DoneAt = hostFailed, why, ro.now().UnixMilli()
			ro.setHost(r.ID, h)
		}
	}
	ro.finish(r, rolloutAborted, host+": "+why)
}
