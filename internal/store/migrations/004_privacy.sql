-- La riservatezza è indipendente dalla testa e dalle revisioni.
ALTER TABLE files ADD COLUMN private INTEGER NOT NULL DEFAULT 0 CHECK(private IN (0,1));
UPDATE files SET private=1 WHERE id IN (
 SELECT f.id FROM file_versions f,json_each(f.labels) j
 WHERE lower(trim(j.value,char(9,10,11,12,13,32)))='private'
);
UPDATE file_versions SET labels=(
 SELECT json_group_array(value) FROM json_each(labels)
 WHERE lower(trim(value,char(9,10,11,12,13,32)))<>'private'
) WHERE id IN (SELECT id FROM files WHERE private=1);

ALTER TABLE exchanges ADD COLUMN fts_rowid INTEGER;
UPDATE exchanges SET fts_rowid=x.rowid FROM exchange_fts AS x WHERE exchanges.id=x.id;
CREATE UNIQUE INDEX exchange_row ON exchanges(fts_rowid);

ALTER TABLE engine_usage ADD COLUMN model TEXT NOT NULL DEFAULT '';
UPDATE engine_usage SET model=json_extract(e.envelope,'$.execution.model')
 FROM exchanges e WHERE e.id=engine_usage.exchange_id;
