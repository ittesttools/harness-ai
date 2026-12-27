package store

import (
	"slices"
	"testing"
	"time"
)

// Discard impedisce già di scartare un dato usato: qui il grafo si scrive a mano
// per provare la seconda difesa.
func TestPurgeKeepsReachable(t *testing.T) {
	t.Parallel()
	s := openJobs(t, t.TempDir())
	if _, err := s.db.Exec(`INSERT INTO revisions VALUES(1,'2020-01-01T00:00:00Z','test',NULL,NULL),(2,'2020-01-02T00:00:00Z','test',NULL,NULL);
INSERT INTO nodes VALUES('aperto',0,'p',1),('origine',0,'p',1),('origine2',0,'p',1),('uscita',0,'p',1),('orfano',0,'p',1),('ignoto',0,'p',1),('usato',0,'p',1);
INSERT INTO states VALUES('aperto',0,'project',1,NULL),('origine',0,'project',1,2),('origine2',0,'project',1,2),('uscita',0,'project',1,2),('orfano',0,'project',1,2),('usato',0,'project',1,2);
INSERT INTO edges VALUES('aperto',0,'origine',0,'used'),('origine',0,'origine2',0,'derived_from'),('uscita',0,'aperto',0,'generated'),('orfano',0,'aperto',0,'used'),('ignoto',0,'usato',0,'used')`); err != nil {
		t.Fatal(err)
	}
	p, err := s.Purgeable(time.Now())
	if err != nil || !slices.Equal(p.IDs, []string{"orfano"}) {
		t.Fatal(p.IDs, err)
	}
	if _, err = s.Purge(time.Now(), p.IDs); err != nil {
		t.Fatal(err)
	}
	if err = s.Verify(); err != nil {
		t.Fatal(err)
	}
}
