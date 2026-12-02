package hub

// logMigrations is the schema of logs.db, a separate SQLite file next to hub.db
// (see docs/knowledge-base/pm2go-log-search.md for why). It uses the same
// migration runner as hub.db with its own list and its own schema_migrations
// table, so the two version numbers are independent. Never edit a released
// migration: append a new one.
var logMigrations = []migration{
	{version: 1, name: "logs table and trigram full text index", sql: logSchemaV1},
}

// logs.ts is the agent's timestamp in unix milliseconds. err is 1 when
// IsErrorLine matched, fp is the issue fingerprint of such a line, so an issue
// can link to its exact lines. stream is out, err, or hub for markers the hub
// writes itself (dropped lines). logs_fts is an external-content FTS5 table
// using the trigram tokenizer: case-insensitive substring search for terms of
// 3 or more characters. Triggers keep it in sync.
const logSchemaV1 = `
CREATE TABLE logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  server TEXT NOT NULL,
  name TEXT NOT NULL,
  inst INTEGER NOT NULL DEFAULT 0,
  stream TEXT NOT NULL,
  err INTEGER NOT NULL DEFAULT 0,
  fp TEXT NOT NULL DEFAULT '',
  line TEXT NOT NULL);
CREATE INDEX logs_proc ON logs(server, name, id);
CREATE INDEX logs_ts ON logs(ts);
CREATE INDEX logs_fp ON logs(fp, id) WHERE fp <> '';
CREATE INDEX logs_err ON logs(id) WHERE err = 1;
CREATE VIRTUAL TABLE logs_fts USING fts5(line, content='logs', content_rowid='id', tokenize='trigram');
CREATE TRIGGER logs_ai AFTER INSERT ON logs BEGIN
  INSERT INTO logs_fts(rowid, line) VALUES (new.id, new.line);
END;
CREATE TRIGGER logs_ad AFTER DELETE ON logs BEGIN
  INSERT INTO logs_fts(logs_fts, rowid, line) VALUES ('delete', old.id, old.line);
END;
`
