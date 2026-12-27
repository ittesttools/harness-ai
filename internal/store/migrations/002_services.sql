CREATE TABLE projects(
 id TEXT PRIMARY KEY, name TEXT NOT NULL, cloud TEXT NOT NULL DEFAULT 'ask' CHECK(cloud IN ('allow','ask','deny')),
 default_engine TEXT, archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0,1))
);
CREATE TABLE jobs(
 id TEXT PRIMARY KEY, project TEXT NOT NULL REFERENCES projects(id), status TEXT NOT NULL,
 request TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
 transaction_id TEXT REFERENCES transactions(id), error TEXT
);
CREATE INDEX job_queue ON jobs(status,created_at);
CREATE TABLE engine_usage(
 id INTEGER PRIMARY KEY, transaction_id TEXT REFERENCES transactions(id), exchange_id TEXT,
 engine TEXT NOT NULL, started_at TEXT NOT NULL, ended_at TEXT NOT NULL, status TEXT NOT NULL,
 input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, estimated INTEGER NOT NULL,
 amount REAL NOT NULL, currency TEXT NOT NULL, basis TEXT NOT NULL, error TEXT NOT NULL
);
CREATE INDEX usage_by_engine ON engine_usage(engine,started_at);
CREATE TABLE reservations(
 id TEXT PRIMARY KEY, engine TEXT NOT NULL, transaction_id TEXT REFERENCES transactions(id),
 created_at TEXT NOT NULL, expires_at TEXT NOT NULL, calls INTEGER NOT NULL DEFAULT 1,
 tokens INTEGER NOT NULL, amount REAL NOT NULL, currency TEXT NOT NULL
);
CREATE INDEX engine_reservations ON reservations(engine,expires_at);
CREATE TABLE tokens(
 id TEXT PRIMARY KEY, name TEXT NOT NULL, digest BLOB NOT NULL UNIQUE,
 created_at TEXT NOT NULL, expires_at TEXT, revoked_at TEXT
);
