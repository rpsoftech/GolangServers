package hub

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Acknowledging alerts and the rule workflow fields (issue #136).
//
// An operator acknowledges a firing alert ("I am on it"). While acknowledged
// the alert keeps firing in the active list, its reminders stop, and it still
// resolves normally; resolving drops the acknowledgement with the alert.
// The acknowledgement lives with the in-memory alert state (which a hub
// restart rebuilds anyway); the durable trail is the alert_history rows
// "acked" and "unacked" and the audit log, so no migration is needed.

// AlertWorkflow is the part of an AlertState added by this feature.
type AlertWorkflow struct {
	Key         string `json:"key"` // identifies the alert in /api/alerts/{key}/ack
	Acked       bool   `json:"acked"`
	AckedBy     string `json:"acked_by,omitempty"`
	AckNote     string `json:"ack_note,omitempty"`
	AckedAt     int64  `json:"acked_at,omitempty"`
	AckUntil    int64  `json:"ack_until,omitempty"` // unix ms the acknowledgement ends, 0 = until resolved
	Flapping    bool   `json:"flapping"`
	RunbookURL  string `json:"runbook_url,omitempty"`
	Description string `json:"description,omitempty"`
	flapExit    bool   // flapping just ended: the next firing message says so
}

const (
	maxAckNote  = 500
	maxAckForS  = 30 * 24 * 3600
	settingFlow = "alert_workflow"
)

var (
	errAlertNotFound = errors.New("alert not found (it may have resolved)")
	errNotFiring     = errors.New("alert is not firing yet")
	errNotAcked      = errors.New("alert is not acknowledged")
)

// expireAck ends an acknowledgement whose time ran out, so reminders resume.
// Caller holds Engine.mu.
func (w *AlertWorkflow) expireAck(now time.Time) {
	if w.Acked && w.AckUntil > 0 && now.UnixMilli() >= w.AckUntil {
		w.Acked, w.AckedBy, w.AckNote, w.AckedAt, w.AckUntil = false, "", "", 0, 0
	}
}

// WorkflowSettings are the hub-wide switches of this feature.
type WorkflowSettings struct {
	// AckNotify sends one "acknowledged by X" message to the rule's channels. nil = on.
	AckNotify *bool `json:"ack_notify"`
}

func (e *Engine) workflowSettings() WorkflowSettings {
	var w WorkflowSettings
	_, _ = e.store.GetSetting(settingFlow, &w)
	return w
}

// AckNotifyEnabled says whether acknowledgements are announced on the channels.
func (e *Engine) AckNotifyEnabled() bool {
	w := e.workflowSettings()
	return w.AckNotify == nil || *w.AckNotify
}

// SetAckNotify stores the switch.
func (e *Engine) SetAckNotify(on bool) error {
	return e.store.PutSetting(settingFlow, WorkflowSettings{AckNotify: &on})
}

// Ack acknowledges the firing alert with the given key. forS > 0 ends the
// acknowledgement after that many seconds. Acknowledging again updates the
// note and the expiry but does not repeat the channel message.
func (e *Engine) Ack(key, by, note string, forS int) (AlertState, error) {
	note = strings.TrimSpace(note)
	if len(note) > maxAckNote {
		return AlertState{}, fmt.Errorf("note is longer than %d characters", maxAckNote)
	}
	if forS < 0 || forS > maxAckForS {
		return AlertState{}, fmt.Errorf("ack_for_s must be between 0 and %d", maxAckForS)
	}
	now := e.now()
	e.mu.Lock()
	s := e.states[key]
	if s == nil {
		e.mu.Unlock()
		return AlertState{}, errAlertNotFound
	}
	if s.State != "firing" {
		e.mu.Unlock()
		return AlertState{}, errNotFiring
	}
	s.expireAck(now)
	first := !s.Acked
	s.Acked, s.AckedBy, s.AckNote, s.AckedAt, s.AckUntil = true, by, note, now.UnixMilli(), 0
	if forS > 0 {
		s.AckUntil = now.Add(time.Duration(forS) * time.Second).UnixMilli()
	}
	st := *s
	e.mu.Unlock()
	if first {
		e.announceAck(st, by, note, now)
	}
	return st, nil
}

// Unack removes the acknowledgement; reminders resume when they are due.
func (e *Engine) Unack(key, by string) (AlertState, error) {
	now := e.now()
	e.mu.Lock()
	s := e.states[key]
	if s == nil {
		e.mu.Unlock()
		return AlertState{}, errAlertNotFound
	}
	s.expireAck(now)
	if !s.Acked {
		e.mu.Unlock()
		return AlertState{}, errNotAcked
	}
	s.Acked, s.AckedBy, s.AckNote, s.AckedAt, s.AckUntil = false, "", "", 0, 0
	st := *s
	e.mu.Unlock()
	hs := st
	hs.Detail = "acknowledgement removed by " + by
	e.record(hs, "unacked", false)
	return st, nil
}

// announceAck writes the history row and, when the alert was announced
// before and no silence holds it, sends the single acknowledged message.
func (e *Engine) announceAck(st AlertState, by, note string, now time.Time) {
	detail := "acknowledged by " + by
	if note != "" {
		detail += ": " + note
	}
	hs := st
	hs.Detail = detail
	silenced := silencedBy(e.sil.Current(now), now, st.RuleName, st.Server, st.Process, st.Level)
	id := e.record(hs, "acked", silenced)
	if silenced || !st.notified || st.Suppress || st.Flapping || st.rule == nil || !e.AckNotifyEnabled() {
		return
	}
	e.notif.Notify(Message{State: StateAcked, Level: st.Level, Rule: st.RuleName, Server: st.Server, Process: st.Process,
		Detail: detail, Time: now, Runbook: safeRunbook(st.rule.RunbookURL), Description: st.rule.Description},
		Route{Destinations: st.rule.Destinations, Chats: st.rule.Chats, HistoryID: id})
}

// validateWorkflow checks the rule fields of this feature and trims the link.
func (r *Rule) validateWorkflow() error {
	r.RunbookURL = strings.TrimSpace(r.RunbookURL)
	r.Description = strings.TrimSpace(r.Description)
	if err := validRunbook(r.RunbookURL); err != nil {
		return err
	}
	if len(r.Description) > maxDescriptionLen {
		return fmt.Errorf("description is longer than %d characters", maxDescriptionLen)
	}
	if r.FlapCount < -1 {
		return errors.New("flap_count must be >= -1 (-1 turns flapping detection off, 0 = 4)")
	}
	if r.FlapWindowS < 0 || r.FlapWindowS > maxFlapWindowS {
		return fmt.Errorf("flap_window_s must be between 0 and %d", maxFlapWindowS)
	}
	return nil
}
