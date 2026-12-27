package store

import (
	"testing"
	"time"
)

// Le tracce d'importazione impediscono il reinserimento, ma perdono i percorsi.
func TestN3Purge(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = s.db.Exec(`
 INSERT INTO revisions VALUES(1,?,'test',NULL,NULL),(2,?,'test',NULL,NULL);
 INSERT INTO nodes VALUES('ex',0,'p',1);
 INSERT INTO states VALUES('ex',0,'project',1,2);
 INSERT INTO semantic_chunks VALUES('ex',0,'finto',1,'prompt',0,0,1,zeroblob(4));
 INSERT INTO ingested(source,session_id,turn_id,exchange_id,digest,files,ended_at)
 VALUES('codex','s','t','ex','d','["nome"]','oggi');`, now(), now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Purge(time.Now().Add(time.Hour), []string{"ex"}); err != nil {
		t.Fatal(err)
	}
	var files string
	var n int
	if err = s.db.QueryRow("SELECT files,(SELECT count(*) FROM semantic_chunks) FROM ingested WHERE exchange_id='ex'").Scan(&files, &n); err != nil || n != 0 || files != "[]" {
		t.Fatal(files, n, err)
	}
}
