package hub

// schemaV9 holds staged update rollouts (docs/knowledge-base/pm2go-ota.md).
// The partial unique index allows only one running rollout.
const schemaV9 = `
CREATE TABLE rollouts (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  version     INTEGER NOT NULL,
  channel     TEXT NOT NULL,
  state       TEXT NOT NULL,
  phase       TEXT NOT NULL,
  canary      TEXT NOT NULL,
  batch_pct   INTEGER NOT NULL,
  soak_s      INTEGER NOT NULL,
  batch_idx   INTEGER NOT NULL DEFAULT 0,
  phase_since INTEGER NOT NULL,
  created_by  TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  finished_at INTEGER,
  error       TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX rollouts_one_running ON rollouts(state) WHERE state='running';
CREATE TABLE rollout_hosts (
  rollout_id   INTEGER NOT NULL,
  host         TEXT NOT NULL,
  batch        INTEGER NOT NULL,
  state        TEXT NOT NULL,
  from_version TEXT NOT NULL DEFAULT '',
  sent_at      INTEGER,
  done_at      INTEGER,
  error        TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (rollout_id, host)
);
`
