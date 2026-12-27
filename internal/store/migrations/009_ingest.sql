CREATE TABLE IF NOT EXISTS ingest_projects(folder TEXT PRIMARY KEY, project TEXT NOT NULL REFERENCES projects(id));
-- Senza vincolo su exchange_id: anche dopo la purga la chiave resta occupata.
CREATE TABLE IF NOT EXISTS ingested(
 source TEXT NOT NULL, session_id TEXT NOT NULL, turn_id TEXT NOT NULL,
 exchange_id TEXT NOT NULL UNIQUE, digest TEXT NOT NULL, files TEXT NOT NULL,
 ended_at TEXT NOT NULL, PRIMARY KEY(source,session_id,turn_id)
);
-- Un turno copiato in un'altra sessione si cerca senza conoscerne la prima.
CREATE INDEX IF NOT EXISTS ingested_turns ON ingested(source,turn_id);
CREATE TABLE IF NOT EXISTS ingest_status(source TEXT PRIMARY KEY, errors TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS ingest_cursors(
 source TEXT NOT NULL, path TEXT NOT NULL, size INTEGER NOT NULL, modified INTEGER NOT NULL,
 scope TEXT NOT NULL, cursor TEXT NOT NULL, retry INTEGER NOT NULL,
 error TEXT NOT NULL, -- resta visibile finché il file non si riprova
 PRIMARY KEY(source,path)
);
