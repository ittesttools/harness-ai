CREATE TABLE transactions(
 id TEXT PRIMARY KEY, snapshot INTEGER NOT NULL REFERENCES revisions(revision),
 status TEXT NOT NULL CHECK(status IN ('open','committed','rolled_back')),
 started_at TEXT NOT NULL, ended_at TEXT, error TEXT
);
CREATE TABLE revisions(
 revision INTEGER PRIMARY KEY, created_at TEXT NOT NULL, kind TEXT NOT NULL,
 transaction_id TEXT UNIQUE REFERENCES transactions(id), restored_from INTEGER REFERENCES revisions(revision)
);
INSERT INTO revisions VALUES(0,strftime('%Y-%m-%dT%H:%M:%fZ','now'),'init',NULL,NULL);

-- Versione zero per gli scambi, positiva per i file.
CREATE TABLE nodes(
 id TEXT NOT NULL, version INTEGER NOT NULL CHECK(version>=0),
 project TEXT NOT NULL, revision INTEGER NOT NULL REFERENCES revisions(revision),
 PRIMARY KEY(id,version)
);
CREATE TABLE states(
 id TEXT NOT NULL, version INTEGER NOT NULL, level TEXT NOT NULL CHECK(level IN ('project','longterm')),
 since INTEGER NOT NULL REFERENCES revisions(revision), until INTEGER REFERENCES revisions(revision),
 CHECK(until IS NULL OR since<until), PRIMARY KEY(id,since),
 FOREIGN KEY(id,version) REFERENCES nodes(id,version)
);
CREATE UNIQUE INDEX current_state ON states(id) WHERE until IS NULL;
CREATE TABLE files(id TEXT PRIMARY KEY, project TEXT NOT NULL);
CREATE TABLE file_versions(
 id TEXT NOT NULL REFERENCES files(id), version INTEGER NOT NULL CHECK(version>0),
 name TEXT NOT NULL, media_type TEXT NOT NULL, labels TEXT NOT NULL CHECK(json_valid(labels)),
 sha256 TEXT NOT NULL CHECK(length(sha256)=64), size INTEGER NOT NULL CHECK(size>=0),
 PRIMARY KEY(id,version), FOREIGN KEY(id,version) REFERENCES nodes(id,version)
);
CREATE INDEX blob_refs ON file_versions(sha256);
CREATE TABLE exchanges(
 id TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 0 CHECK(version=0),
 engine TEXT NOT NULL, envelope TEXT NOT NULL CHECK(json_valid(envelope)),
 FOREIGN KEY(id,version) REFERENCES nodes(id,version)
);
CREATE VIRTUAL TABLE exchange_fts USING fts5(id UNINDEXED, prompt, response, tokenize='unicode61 remove_diacritics 2');
CREATE TABLE edges(
 src TEXT NOT NULL, sv INTEGER NOT NULL, dst TEXT NOT NULL, dv INTEGER NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('used','generated','derived_from')),
 PRIMARY KEY(src,sv,dst,dv,kind),
 FOREIGN KEY(src,sv) REFERENCES nodes(id,version), FOREIGN KEY(dst,dv) REFERENCES nodes(id,version)
);
CREATE INDEX incoming ON edges(dst,dv);
CREATE UNIQUE INDEX generator ON edges(src,sv) WHERE kind='generated';
CREATE TABLE events(
 id INTEGER PRIMARY KEY, transaction_id TEXT NOT NULL REFERENCES transactions(id),
 created_at TEXT NOT NULL, kind TEXT NOT NULL, error TEXT NOT NULL
);
CREATE TABLE effects(
 id INTEGER PRIMARY KEY, transaction_id TEXT NOT NULL REFERENCES transactions(id),
 type TEXT NOT NULL, payload TEXT NOT NULL CHECK(json_valid(payload)),
 compensation TEXT NOT NULL CHECK(json_valid(compensation)),
 status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','done','failed','compensated')),
 error TEXT NOT NULL DEFAULT ''
);
