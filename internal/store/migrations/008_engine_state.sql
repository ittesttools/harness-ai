CREATE TABLE engine_state(
 engine TEXT PRIMARY KEY, state TEXT NOT NULL CHECK(state IN ('available','exhausted')),
 reset_at TEXT, source TEXT NOT NULL CHECK(source IN ('provider','estimate')),
 updated_at TEXT NOT NULL, streak INTEGER NOT NULL
) STRICT;
ALTER TABLE jobs ADD COLUMN wait_engine TEXT NOT NULL DEFAULT '';
CREATE INDEX waiting_jobs ON jobs(wait_engine) WHERE wait_engine<>'';

-- Scadenza e azzeramento manuale non appartengono a uno scambio.
ALTER TABLE events RENAME TO old_events;
CREATE TABLE events(
 id INTEGER PRIMARY KEY, transaction_id TEXT REFERENCES transactions(id),
 created_at TEXT NOT NULL, kind TEXT NOT NULL, error TEXT NOT NULL
);
INSERT INTO events SELECT * FROM old_events;
DROP TABLE old_events;
