-- Consegna dei lavori: tabella di maragu.dev/goqite 0.4.0 (MIT), schema originale.
CREATE TABLE goqite(
 id TEXT PRIMARY KEY DEFAULT ('m_' || lower(hex(randomblob(16)))),
 created TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ')),
 updated TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ')),
 queue TEXT NOT NULL, body BLOB NOT NULL,
 timeout TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ')),
 received INTEGER NOT NULL DEFAULT 0, priority INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE TRIGGER goqite_updated_timestamp AFTER UPDATE ON goqite BEGIN
 UPDATE goqite SET updated=strftime('%Y-%m-%dT%H:%M:%fZ') WHERE id=old.id;
END;
CREATE INDEX goqite_queue_priority_created_idx ON goqite(queue,priority DESC,created);

ALTER TABLE jobs ADD COLUMN lane TEXT NOT NULL DEFAULT 'local' CHECK(lane IN ('local','cloud'));
ALTER TABLE jobs ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN engine TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN exchange_id TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN interruptions INTEGER NOT NULL DEFAULT 0;

-- Ambiti e progetti sono elenchi JSON; elenco di progetti vuoto = tutti.
ALTER TABLE tokens ADD COLUMN scopes TEXT NOT NULL DEFAULT '["read"]';
ALTER TABLE tokens ADD COLUMN projects TEXT NOT NULL DEFAULT '[]';
ALTER TABLE tokens ADD COLUMN interface TEXT NOT NULL DEFAULT 'agent';
