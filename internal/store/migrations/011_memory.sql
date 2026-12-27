-- Senza descrizione una categoria si assegna solo a mano. Il vettore manca finché
-- il modello dell'indice non ha letto la descrizione.
CREATE TABLE IF NOT EXISTS categories(
 id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL COLLATE NOCASE,
 project TEXT NOT NULL DEFAULT '', -- vuoto = tutti
 description TEXT NOT NULL DEFAULT '', vector BLOB, UNIQUE(name,project)
);
-- chosen=1 è la scelta dell'utente: il calcolo automatico non la tocca, nemmeno
-- quando la categoria viene tolta. stamp dice con quali categorie si è calcolato.
CREATE TABLE IF NOT EXISTS classification(
 id TEXT PRIMARY KEY REFERENCES exchanges(id) ON DELETE CASCADE,
 category INTEGER REFERENCES categories(id) ON DELETE SET NULL,
 chosen INTEGER NOT NULL DEFAULT 0 CHECK(chosen IN (0,1)),
 kind TEXT NOT NULL DEFAULT '' CHECK(kind IN ('','decision','fact','instruction','result')),
 score REAL NOT NULL DEFAULT 0, stamp TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS classified ON classification(category);
-- Le proposte stanno fuori da nodes: nessuna ricerca le può trovare.
CREATE TABLE IF NOT EXISTS proposals(
 id TEXT PRIMARY KEY, project TEXT NOT NULL REFERENCES projects(id),
 text TEXT NOT NULL, -- vuoto dopo l'approvazione: il testo è nello scambio
 kind TEXT NOT NULL CHECK(kind IN ('','decision','fact','instruction','result')),
 level TEXT NOT NULL CHECK(level IN ('project','longterm')),
 actor TEXT NOT NULL, interface TEXT NOT NULL, created_at TEXT NOT NULL,
 compared INTEGER NOT NULL CHECK(compared IN (0,1)), -- confrontata anche per significato
 status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','accepted','rejected')),
 decided_at TEXT NOT NULL DEFAULT '', decided_by TEXT NOT NULL DEFAULT '', exchange_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS pending_proposals ON proposals(status,id);
CREATE TABLE IF NOT EXISTS proposal_sources(
 proposal TEXT NOT NULL REFERENCES proposals(id) ON DELETE CASCADE,
 id TEXT NOT NULL, version INTEGER NOT NULL, PRIMARY KEY(proposal,id),
 FOREIGN KEY(id,version) REFERENCES nodes(id,version) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS source_proposals ON proposal_sources(id,version);
CREATE TABLE IF NOT EXISTS proposal_neighbors(
 proposal TEXT NOT NULL REFERENCES proposals(id) ON DELETE CASCADE,
 id TEXT NOT NULL REFERENCES exchanges(id) ON DELETE CASCADE,
 words REAL NOT NULL, meaning REAL NOT NULL, PRIMARY KEY(proposal,id)
);
CREATE INDEX IF NOT EXISTS neighbor_proposals ON proposal_neighbors(id);
