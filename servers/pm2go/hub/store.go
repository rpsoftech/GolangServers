package hub

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database.
type Store struct {
	db     *sql.DB
	box    *secretBox // seals the secret settings (secretbox.go)
	userMu sync.Mutex // serialises last-admin checks
}

func OpenStore(home string) (*Store, error) {
	dsn := "file:" + filepath.Join(home, "hub.db") + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer, keeps it simple and race-free
	if err := migrate(db, migrations); err != nil {
		db.Close()
		return nil, err
	}
	box, err := loadSecretBox(db, home)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, box: box}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) GetSetting(key string, out any) (bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if secretSettings[key] {
		b, err := s.box.settingJSON(key, v)
		if err != nil {
			return false, fmt.Errorf("setting %q: %w", key, err)
		}
		return true, json.Unmarshal(b, out)
	}
	return true, json.Unmarshal([]byte(v), out)
}

func (s *Store) PutSetting(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	val := string(b)
	if secretSettings[key] {
		val = s.box.seal(b, key)
	}
	_, err = s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, val)
	return err
}

func (s *Store) Prune(retention time.Duration) error {
	cut := time.Now().Add(-retention).UnixMilli()
	for _, q := range []string{
		`DELETE FROM sys_metrics WHERE ts<?`, `DELETE FROM proc_metrics WHERE ts<?`,
		`DELETE FROM events WHERE ts<?`, `DELETE FROM alert_history WHERE ts<?`,
		`DELETE FROM audit WHERE ts<?`, `DELETE FROM deployments WHERE ts<?`,
		`DELETE FROM alert_deliveries WHERE ts<?`, `DELETE FROM silences WHERE ts_end<?`, `DELETE FROM custom_metrics WHERE ts<?`, `DELETE FROM route_stats_1m WHERE ts<?`, `DELETE FROM mount_metrics WHERE ts<?`, `DELETE FROM net_metrics WHERE ts<?`,
	} {
		if _, err := s.db.Exec(q, cut); err != nil {
			return fmt.Errorf("prune: %w", err)
		}
	}
	now := time.Now().UnixMilli()
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at<?`, now)
	_, _ = s.db.Exec(`DELETE FROM api_tokens WHERE expires_at>0 AND expires_at<?`, now)
	return nil
}
