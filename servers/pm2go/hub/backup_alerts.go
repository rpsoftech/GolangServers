package hub

import (
	"fmt"
	"time"
)

// Alert rule types for backups. They watch the hub itself, so the server and
// process fields of the rule are ignored and the target is "hub".
const (
	TypeBackupStale  = "backup_stale"  // the last good backup is older than Threshold hours (default: setting backup_max_age)
	TypeBackupFailed = "backup_failed" // the newest backup run gave up after its retries
)

func (e *Engine) observeBackup(r *Rule, now time.Time) []observation {
	st := e.store.backupSettings()
	switch r.Type {
	case TypeBackupStale:
		limit := st.maxAge
		if r.Threshold > 0 {
			limit = time.Duration(r.Threshold * float64(time.Hour))
		}
		_, hasGood := e.store.LastGoodBackup()
		if st.Schedule == "" && !hasGood {
			return nil // backups are not in use: nothing to warn about
		}
		age, stale := e.store.backupAge(now, limit, now)
		return []observation{{server: "hub", hit: stale, value: age.Hours(),
			detail: fmt.Sprintf("last good backup is %s old (limit %s)", age.Round(time.Minute), limit)}}
	default: // TypeBackupFailed
		last, ok := e.store.LastBackupOutcome()
		if !ok {
			return nil
		}
		return []observation{{server: "hub", hit: last.Status == "gave_up", value: 1,
			detail: "backup failed after all retries: " + last.Error}}
	}
}
