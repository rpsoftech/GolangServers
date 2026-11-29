package hub

import (
	"errors"
	"fmt"
	"time"
)

// Silence is a maintenance window: while it matches an alert, the engine
// keeps tracking the alert and writing history but sends nothing.
type Silence struct {
	ID        int64  `json:"id"`
	TSStart   int64  `json:"ts_start"` // unix ms
	TSEnd     int64  `json:"ts_end"`   // unix ms, exclusive
	Server    string `json:"matcher_server"`
	Process   string `json:"matcher_process"`
	Rule      string `json:"matcher_rule"`  // rule name
	Level     string `json:"matcher_level"` // "" = any level
	Comment   string `json:"comment"`
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
}

const maxSilence = 90 * 24 * time.Hour

// Matches reports whether the silence is in effect at now for the alert.
// An empty matcher or "*" matches everything.
func (s Silence) Matches(now time.Time, rule, server, proc, level string) bool {
	ms := now.UnixMilli()
	return ms >= s.TSStart && ms < s.TSEnd &&
		matches(s.Server, server) && matches(s.Process, proc) && matches(s.Rule, rule) &&
		(s.Level == "" || s.Level == "*" || s.Level == level)
}

func (s *Silence) validate(now time.Time) error {
	if s.TSStart == 0 {
		s.TSStart = now.UnixMilli()
	}
	if s.TSEnd <= s.TSStart {
		return errors.New("the silence must end after it starts")
	}
	if time.Duration(s.TSEnd-s.TSStart)*time.Millisecond > maxSilence {
		return fmt.Errorf("a silence can last at most %d days", int(maxSilence.Hours()/24))
	}
	if s.TSEnd <= now.UnixMilli() {
		return errors.New("the silence already ended")
	}
	if s.Level != "" && s.Level != "*" && !validLevel(s.Level) {
		return fmt.Errorf("matcher_level must be info, warning, critical or empty")
	}
	s.Comment = clip(s.Comment, 500)
	return nil
}

// Silences stores maintenance windows in the silences table.
type Silences struct{ store *Store }

func NewSilences(store *Store) *Silences { return &Silences{store: store} }

func (s *Silences) Create(x Silence, now time.Time) (Silence, error) {
	if err := x.validate(now); err != nil {
		return x, err
	}
	x.CreatedAt = now.UnixMilli()
	x.Server, x.Process, x.Rule = clip(x.Server, 200), clip(x.Process, 200), clip(x.Rule, 200)
	res, err := s.store.db.Exec(`INSERT INTO silences(ts_start,ts_end,matcher_server,matcher_process,matcher_rule,matcher_level,comment,created_by,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, x.TSStart, x.TSEnd, x.Server, x.Process, x.Rule, x.Level, x.Comment, clip(x.CreatedBy, 100), x.CreatedAt)
	if err != nil {
		return x, err
	}
	x.ID, _ = res.LastInsertId()
	return x, nil
}

func (s *Silences) Delete(id int64) (Silence, error) {
	old, ok := s.Get(id)
	if !ok {
		return old, errors.New("silence not found")
	}
	_, err := s.store.db.Exec(`DELETE FROM silences WHERE id=?`, id)
	return old, err
}

func (s *Silences) Get(id int64) (Silence, bool) {
	l, err := s.query(`WHERE id=?`, id)
	if err != nil || len(l) == 0 {
		return Silence{}, false
	}
	return l[0], true
}

// List returns silences that have not ended at now, soonest end first. With
// ended it also returns the ones that ended in the retention window.
func (s *Silences) List(now time.Time, ended bool) ([]Silence, error) {
	if ended {
		return s.query(`ORDER BY ts_end DESC LIMIT 200`)
	}
	return s.query(`WHERE ts_end>? ORDER BY ts_end`, now.UnixMilli())
}

// Current returns the silences in effect at now.
func (s *Silences) Current(now time.Time) []Silence {
	l, err := s.query(`WHERE ts_start<=? AND ts_end>?`, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil
	}
	return l
}

func (s *Silences) query(tail string, args ...any) ([]Silence, error) {
	rows, err := s.store.db.Query(`SELECT id,ts_start,ts_end,matcher_server,matcher_process,matcher_rule,matcher_level,comment,created_by,created_at FROM silences `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Silence{}
	for rows.Next() {
		var x Silence
		if err := rows.Scan(&x.ID, &x.TSStart, &x.TSEnd, &x.Server, &x.Process, &x.Rule, &x.Level, &x.Comment, &x.CreatedBy, &x.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// silencedBy returns whether any of the silences matches the alert.
func silencedBy(list []Silence, now time.Time, rule, server, proc, level string) bool {
	for _, s := range list {
		if s.Matches(now, rule, server, proc, level) {
			return true
		}
	}
	return false
}
