package store

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func closedNode(t *testing.T, s *Store, id string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO revisions VALUES(1,'2020-01-01T00:00:00Z','test',NULL,NULL),(2,'2020-01-02T00:00:00Z','test',NULL,NULL);
INSERT INTO nodes VALUES(?1,0,'p',1); INSERT INTO states VALUES(?1,0,'project',1,2)`, id); err != nil {
		t.Fatal(err)
	}
}

// Il titolo di un rilancio fallito riporta la richiesta di partenza.
func TestPurgeClearsRerunJobs(t *testing.T) {
	t.Parallel()
	s := openJobs(t, t.TempDir())
	closedNode(t, s, "ex_a")
	add := func(parent, status string) string {
		j, err := s.AddJob(Job{Project: DefaultProject, Lane: LaneLocal, Title: "testo segreto", Request: json.RawMessage(`{"parent":"` + parent + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.Exec("UPDATE jobs SET status=? WHERE id=?", status, j.ID); err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	waiting := add("ex_a", JobQueued)
	gone, other := add("ex_a", JobFailed), add("ex_b", JobFailed)
	if _, err := s.Purge(time.Now(), []string{"ex_a"}); err != nil {
		t.Fatal(err)
	}
	if j, err := s.Job(gone); err != nil || j.Title != "" {
		t.Fatal(j, err)
	}
	if j, err := s.Job(waiting); err != nil || j.Title != "" || !strings.Contains(string(j.Request), "ex_a") {
		t.Fatal(j, err)
	}
	if j, err := s.Job(other); err != nil || j.Title == "" {
		t.Fatal(j, err)
	}
	if _, err := os.Lstat(s.reclaimMark()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// Un lettore impedisce di chiudere il recupero: i dati sono comunque eliminati
// e il lavoro si completa dopo.
func TestReclaimResumes(t *testing.T) {
	t.Parallel()
	s := openJobs(t, t.TempDir())
	closedNode(t, s, "ex_a")
	reader, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	rows, err := reader.db.Query("SELECT id FROM nodes UNION ALL SELECT id FROM projects")
	if err != nil || !rows.Next() {
		t.Fatal(err)
	}
	p, err := s.Purge(time.Now(), []string{"ex_a"})
	if !errors.Is(err, ErrReclaim) || len(p.IDs) != 1 {
		t.Fatal(p, err)
	}
	rows.Close()
	if _, err = os.Lstat(s.reclaimMark()); err != nil {
		t.Fatal(err)
	}
	if err = s.Reclaim(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(s.reclaimMark()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestDropOnlyManagedCopies(t *testing.T) {
	s := openJobs(t, t.TempDir())
	names := []string{"6", "12.tmp", "12.tmp-journal", "ecchio", "6.mia-copia", "2.tmp-altro", ""}
	for _, suffix := range names {
		if err := os.WriteFile(s.dir+"/harness.db.v"+suffix, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.dropOld(); err != nil {
		t.Fatal(err)
	}
	for i, suffix := range names {
		if _, err := os.Stat(s.dir + "/harness.db.v" + suffix); (i < 3) != errors.Is(err, os.ErrNotExist) {
			t.Fatal(suffix, err)
		}
	}
}

func TestRecoverBackupWork(t *testing.T) {
	s := openJobs(t, t.TempDir())
	live, err := os.MkdirTemp(s.dir+"/work", "backup-*")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := lock(live+"/owner", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	left := s.dir + "/work/backup-1234"
	for _, onOpen := range []bool{true, false} {
		if err = os.Mkdir(left, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Snapshot(left + "/harness.db"); err != nil {
			t.Fatal(err)
		}
		if onOpen {
			openJobs(t, s.dir)
		} else {
			closedNode(t, s, "ex_a")
			if _, err = s.Purge(time.Now(), []string{"ex_a"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err = os.Stat(left); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("copia rimasta", err)
		}
		if _, err = os.Stat(live); err != nil {
			t.Fatal("copia attiva rimossa", err)
		}
	}
}

// Un residuo che non si toglie non blocca l'archivio, ma ferma l'eliminazione definitiva.
func TestStuckBackupWork(t *testing.T) {
	s := openJobs(t, t.TempDir())
	stuck := s.dir + "/work/verify-1234/sola-lettura"
	if err := os.MkdirAll(stuck, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stuck+"/dato", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(stuck, 0700)
	openJobs(t, s.dir)
	if err := s.exclusive(s.recoverBackups); !errors.Is(err, os.ErrPermission) {
		t.Fatal("residuo taciuto", err)
	}
}
