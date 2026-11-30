package hub

import (
	"database/sql"
	"fmt"
	"time"
)

// migration is one schema step. Set sql, fn or both (sql runs first).
// Versions are consecutive integers starting at 1. Never edit or reorder a
// migration that has been released: append a new one.
type migration struct {
	version int
	name    string
	sql     string
	fn      func(tx *sql.Tx) error
}

// migrations is the ordered list applied by OpenStore.
var migrations = []migration{
	{version: 1, name: "initial schema", sql: schemaV1},
	{version: 2, name: "users, sessions, api tokens, audit log", sql: schemaV2},
	{version: 3, name: "deployments", sql: schemaV3},
	{version: 4, name: "alert channels, silences, delivery results", sql: schemaV4, fn: migrateTelegramToChannels},
	{version: 6, name: "custom metrics and app error reports", sql: schemaV6},
	{version: 7, name: "transaction tracing: route statistics and traces", sql: schemaV7}, // tracing.go
	{version: 8, name: "profiles (remote pprof captures)", sql: schemaV8},
	{version: 9, name: "update rollouts", sql: schemaV9},
	{version: 10, name: "per-host agent keys", sql: schemaV10},                                   // agentkeys.go
	{version: 11, name: "sso user columns", sql: schemaV11},                                      // oidc.go
	{version: 13, name: "server tags and groups", sql: schemaV13},                                // api_tags.go
	{version: 14, name: "backup runs", sql: schemaV14},                                           // backup_sched.go
	{version: 15, name: "secret key check for encrypted settings", sql: schemaV15},               // secretbox.go
	{version: 16, name: "host metrics: mounts, interfaces, fds, threads and IO", sql: schemaV16}, // hostmetrics.go
}

const schemaV2 = `
CREATE TABLE users (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  password_hash TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('viewer','operator','admin')),
  disabled INTEGER NOT NULL DEFAULT 0,
  must_change_password INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  last_login_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE sessions (
  id_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL, created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL, ip TEXT, user_agent TEXT);
CREATE INDEX sessions_user ON sessions(user_id);
CREATE TABLE api_tokens (
  id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, name TEXT NOT NULL,
  prefix TEXT NOT NULL, hash TEXT NOT NULL UNIQUE,
  role_cap TEXT NOT NULL CHECK (role_cap IN ('viewer','operator','admin')),
  created_at INTEGER NOT NULL, last_used_at INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX api_tokens_user ON api_tokens(user_id);
CREATE TABLE audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, user TEXT NOT NULL, ip TEXT NOT NULL,
  action TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '',
  success INTEGER NOT NULL DEFAULT 1);
CREATE INDEX audit_ts ON audit(ts);
`

// Single sign-on (#135): where an account comes from, its OIDC subject
// ("<issuer> <sub>") and its email. Existing rows are local accounts.
const schemaV11 = `
ALTER TABLE users ADD COLUMN source TEXT NOT NULL DEFAULT 'local';
ALTER TABLE users ADD COLUMN oidc_sub TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN email TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX users_oidc_sub ON users(oidc_sub) WHERE oidc_sub <> '';
`

const schemaV3 = `
CREATE TABLE deployments (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, server TEXT NOT NULL, name TEXT NOT NULL,
  revision TEXT NOT NULL, branch TEXT NOT NULL DEFAULT '', subject TEXT NOT NULL DEFAULT '',
  author TEXT NOT NULL DEFAULT '', dirty INTEGER NOT NULL DEFAULT 0, prev_revision TEXT NOT NULL DEFAULT '');
CREATE INDEX deployments_server_ts ON deployments(server, ts);
CREATE TABLE deploy_baseline (
  server TEXT NOT NULL, name TEXT NOT NULL, revision TEXT NOT NULL, PRIMARY KEY (server, name));
`

const schemaV4 = `
ALTER TABLE alert_history ADD COLUMN notify_error TEXT NOT NULL DEFAULT '';
ALTER TABLE alert_history ADD COLUMN silenced INTEGER NOT NULL DEFAULT 0;
CREATE TABLE silences (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts_start INTEGER NOT NULL, ts_end INTEGER NOT NULL,
  matcher_server TEXT NOT NULL DEFAULT '', matcher_process TEXT NOT NULL DEFAULT '',
  matcher_rule TEXT NOT NULL DEFAULT '', matcher_level TEXT NOT NULL DEFAULT '',
  comment TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE INDEX silences_end ON silences(ts_end);
CREATE TABLE alert_deliveries (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, history_id INTEGER NOT NULL DEFAULT 0,
  destination_id TEXT NOT NULL, destination TEXT NOT NULL, kind TEXT NOT NULL, status TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');
CREATE INDEX alert_deliveries_hist ON alert_deliveries(history_id);
CREATE INDEX alert_deliveries_dest ON alert_deliveries(destination_id, id);
`

// Custom metrics (#103): metric history, and stack and source for error
// reports that arrive through the SDK.
const schemaV6 = `
CREATE TABLE custom_metrics (
  server TEXT NOT NULL, proc TEXT NOT NULL, inst INTEGER NOT NULL, metric TEXT NOT NULL,
  kind TEXT NOT NULL, ts INTEGER NOT NULL, value REAL NOT NULL);
CREATE INDEX custom_metrics_idx ON custom_metrics(server, proc, metric, ts);
ALTER TABLE issues ADD COLUMN stack TEXT NOT NULL DEFAULT '';
ALTER TABLE issues ADD COLUMN source TEXT NOT NULL DEFAULT 'log';
`

// Remote profiling (#105): metadata of captured profiles; the gzip blobs live
// in <home>/profiles/<id>.pprof.gz and are deleted together with their rows.
const schemaV8 = `
CREATE TABLE profiles (
  id TEXT PRIMARY KEY, ts INTEGER NOT NULL, server TEXT NOT NULL, proc TEXT NOT NULL,
  instance INTEGER NOT NULL DEFAULT 0, pid INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL,
  seconds INTEGER NOT NULL DEFAULT 0, size INTEGER NOT NULL DEFAULT 0, created_by TEXT NOT NULL DEFAULT '');
CREATE INDEX profiles_server_proc ON profiles(server, proc, ts);
CREATE INDEX profiles_ts ON profiles(ts);
`

const schemaV1 = `
CREATE TABLE IF NOT EXISTS servers (
  name TEXT PRIMARY KEY, hello TEXT NOT NULL, last_seen INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sys_metrics (
  server TEXT NOT NULL, ts INTEGER NOT NULL, cpu REAL, mem_pct REAL, load1 REAL,
  disk_pct REAL, rx REAL, tx REAL);
CREATE INDEX IF NOT EXISTS sys_metrics_idx ON sys_metrics(server, ts);
CREATE TABLE IF NOT EXISTS proc_metrics (
  server TEXT NOT NULL, name TEXT NOT NULL, inst INTEGER NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, mem INTEGER, restarts INTEGER, status TEXT);
CREATE INDEX IF NOT EXISTS proc_metrics_idx ON proc_metrics(server, name, ts);
CREATE TABLE IF NOT EXISTS events (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, server TEXT NOT NULL,
  name TEXT NOT NULL, inst INTEGER NOT NULL, type TEXT NOT NULL, status TEXT,
  exit_code INTEGER, reason TEXT, manual INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS events_ts ON events(ts);
CREATE TABLE IF NOT EXISTS issues (
  fp TEXT NOT NULL, server TEXT NOT NULL, name TEXT NOT NULL, sample TEXT NOT NULL,
  count INTEGER NOT NULL, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT 'open', PRIMARY KEY (fp, server, name));
CREATE TABLE IF NOT EXISTS alert_rules (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS alert_history (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, rule_id INTEGER, rule_name TEXT,
  level TEXT, server TEXT, proc TEXT, state TEXT, message TEXT, value REAL, notified INTEGER);
CREATE INDEX IF NOT EXISTS alert_history_ts ON alert_history(ts);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

// migrate applies every migration that is not recorded yet, in version order,
// each in its own transaction together with its schema_migrations row.
func migrate(db *sql.DB, list []migration) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY, name TEXT, applied_at INTEGER)`); err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	var cur int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&cur); err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	known := map[int]bool{}
	latest := 0
	for _, m := range list {
		known[m.version] = true
		latest = max(latest, m.version)
	}
	// A recorded version this binary does not know means the database comes
	// from a newer build: refuse instead of guessing.
	rows, err := db.Query(`SELECT version FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	applied := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return fmt.Errorf("migrations: %w", err)
		}
		applied[v] = true
		if !known[v] {
			rows.Close()
			return fmt.Errorf("migrations: database schema version %d is newer than this binary supports (%d); upgrade pm2go", v, latest)
		}
	}
	rows.Close()
	if cur == 0 && len(list) > 0 {
		// Database created before versioning existed: tables are there, no
		// version rows. Record version 1 without running it.
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='servers'`).Scan(&n); err != nil {
			return fmt.Errorf("migrations: %w", err)
		}
		if n > 0 {
			if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,?)`,
				list[0].version, list[0].name, time.Now().UnixMilli()); err != nil {
				return fmt.Errorf("migration %d (%s): %w", list[0].version, list[0].name, err)
			}
			applied[list[0].version] = true
		}
	}
	// Apply every migration that is not recorded yet, in version order. This is
	// set based (not "newer than the maximum") so branches that merged out of
	// order, for example version 4 before version 3, still get both.
	for _, m := range list {
		if applied[m.version] {
			continue
		}
		if err := applyMigration(db, m); err != nil {
			return fmt.Errorf("migration %d (%s): %w", m.version, m.name, err)
		}
	}
	return nil
}

func applyMigration(db *sql.DB, m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if m.sql != "" {
		if _, err := tx.Exec(m.sql); err != nil {
			return err
		}
	}
	if m.fn != nil {
		if err := m.fn(tx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,?)`,
		m.version, m.name, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}
