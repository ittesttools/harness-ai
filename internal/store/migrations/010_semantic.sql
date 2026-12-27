CREATE TABLE IF NOT EXISTS semantic_chunks(
 id TEXT NOT NULL, version INTEGER NOT NULL,
 model TEXT NOT NULL, dim INTEGER NOT NULL CHECK(dim>0),
 role TEXT NOT NULL, part INTEGER NOT NULL, start INTEGER NOT NULL, end INTEGER NOT NULL,
 vector BLOB NOT NULL CHECK(length(vector)=4*dim),
 PRIMARY KEY(id,version,role,part),
 FOREIGN KEY(id,version) REFERENCES nodes(id,version) ON DELETE CASCADE
) WITHOUT ROWID;
-- Il solo modello che può scrivere: chi ne usa un altro si ferma.
CREATE TABLE IF NOT EXISTS semantic_index(
 one INTEGER PRIMARY KEY CHECK(one=1), model TEXT NOT NULL, dim INTEGER NOT NULL CHECK(dim>0)
);
-- Scambi rifiutati dal modello: si riprovano da retry_at, in secondi Unix.
CREATE TABLE IF NOT EXISTS semantic_failures(
 id TEXT NOT NULL, version INTEGER NOT NULL, tries INTEGER NOT NULL, retry_at INTEGER NOT NULL,
 PRIMARY KEY(id,version),
 FOREIGN KEY(id,version) REFERENCES nodes(id,version) ON DELETE CASCADE
) WITHOUT ROWID;
