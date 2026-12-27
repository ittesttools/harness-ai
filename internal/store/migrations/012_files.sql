-- Percorso logico di ogni versione. service=1: richiesta o risposta di uno
-- scambio, da non mostrare nell'elenco dei file.
CREATE TABLE IF NOT EXISTS file_paths(
 id TEXT NOT NULL, version INTEGER NOT NULL, folder TEXT NOT NULL DEFAULT '', -- vuota = radice
 service INTEGER NOT NULL DEFAULT 0 CHECK(service IN (0,1)), PRIMARY KEY(id,version),
 FOREIGN KEY(id,version) REFERENCES file_versions(id,version) ON DELETE CASCADE
) WITHOUT ROWID;
INSERT OR IGNORE INTO file_paths(id,version) SELECT id,version FROM file_versions;
UPDATE file_paths SET service=1 WHERE (id,version) IN (
 SELECT json_extract(value,'$.file_id'),json_extract(value,'$.version') FROM exchanges,json_each(envelope,'$.data.inputs')
 WHERE json_extract(value,'$.role')='prompt' UNION
 SELECT json_extract(value,'$.file_id'),json_extract(value,'$.version') FROM exchanges,json_each(envelope,'$.data.outputs')
 WHERE json_extract(value,'$.role')='response');

-- File modificati dalle CLI: progetto, cartella ammessa e percorso relativo a essa.
-- Dopo uno scarto lo stesso percorso può avere un secondo file.
CREATE TABLE IF NOT EXISTS touched_files(
 project TEXT NOT NULL, folder TEXT NOT NULL, path TEXT NOT NULL, id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
 PRIMARY KEY(project,folder,path,id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS touched_ids ON touched_files(id);

-- Testo della sola versione corrente.
CREATE VIRTUAL TABLE IF NOT EXISTS file_fts USING fts5(text, tokenize='unicode61 remove_diacritics 2');
CREATE TABLE IF NOT EXISTS file_texts(
 id TEXT PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
 version INTEGER NOT NULL, fts_rowid INTEGER NOT NULL UNIQUE
);
CREATE INDEX IF NOT EXISTS states_since ON states(since);
CREATE INDEX IF NOT EXISTS states_until ON states(until) WHERE until IS NOT NULL;

-- observed: il file toccato dallo scambio, letto quando poteva essere già cambiato.
CREATE TABLE new_edges(
 src TEXT NOT NULL, sv INTEGER NOT NULL, dst TEXT NOT NULL, dv INTEGER NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('used','generated','derived_from','observed')),
 PRIMARY KEY(src,sv,dst,dv,kind),
 FOREIGN KEY(src,sv) REFERENCES nodes(id,version), FOREIGN KEY(dst,dv) REFERENCES nodes(id,version)
);
INSERT INTO new_edges SELECT * FROM edges;
DROP TABLE edges;
ALTER TABLE new_edges RENAME TO edges;
CREATE INDEX incoming ON edges(dst,dv);
CREATE UNIQUE INDEX generator ON edges(src,sv) WHERE kind='generated';
