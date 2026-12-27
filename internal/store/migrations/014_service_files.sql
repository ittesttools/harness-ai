-- Una richiesta o risposta resta un file di servizio in tutte le sue versioni.
UPDATE file_paths SET service=1
 WHERE service=0 AND id IN (SELECT id FROM file_paths WHERE service=1);
DELETE FROM file_fts WHERE rowid IN (
 SELECT t.fts_rowid FROM file_texts t JOIN file_paths p USING(id,version) WHERE p.service=1);
DELETE FROM file_texts WHERE (id,version) IN (SELECT id,version FROM file_paths WHERE service=1);
DELETE FROM semantic_chunks WHERE (id,version) IN (SELECT id,version FROM file_paths WHERE service=1);
DELETE FROM semantic_failures WHERE (id,version) IN (SELECT id,version FROM file_paths WHERE service=1);
