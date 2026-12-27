package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChains(t *testing.T) {
	t.Parallel()
	s := openJobs(t, t.TempDir())
	good := Chain{Name: "Scrivi e rivedi", Steps: []ChainStep{{Prompt: "Scrivi di {testo}", Engine: "qwen"}, {Prompt: "Rivedi", Skills: []string{"a"}}}}
	if _, err := s.SaveChain(good); err != nil {
		t.Fatal(err)
	}
	good.Name, good.Steps[1].Prompt = "scrivi e RIVEDI", "Taglia"
	if _, err := s.SaveChain(good); err != nil {
		t.Fatal(err)
	}
	list, err := s.Chains()
	if err != nil || len(list) != 1 || list[0].Steps[1].Prompt != "Taglia" || list[0].Steps[1].Skills[0] != "a" {
		t.Fatal(list, err)
	}
	if c, err := s.Chain("Scrivi e rivedi"); err != nil || c.Name != "scrivi e RIVEDI" {
		t.Fatal(c, err)
	}
	if got, err := Fill([]string{"Scrivi di {testo}", "b"}, "i {testo}"); err != nil || got[0] != "Scrivi di i {testo}" || got[1] != "b" {
		t.Fatal(got, err)
	}
	if got, err := Fill([]string{"Scrivi", "b"}, "gatti"); err != nil || got[0] != "Scrivi\n\ngatti" {
		t.Fatal(got, err)
	}
	if got, err := Fill([]string{"a", "{testo}"}, " "); err == nil {
		t.Fatal(got)
	}
	for _, bad := range []Chain{
		{Name: "", Steps: good.Steps}, {Name: " x", Steps: good.Steps}, {Name: "a\nb", Steps: good.Steps}, {Name: strings.Repeat("è", 61), Steps: good.Steps},
		{Name: "x.JSON", Steps: good.Steps}, {Name: "x", Steps: []ChainStep{{Prompt: "a", Purpose: "boh"}, {Prompt: "b"}}}, {Name: "x", Steps: good.Steps[:1]}, {Name: "x", Steps: []ChainStep{{Prompt: "a"}, {Prompt: " "}}},
		{Name: "x", Steps: []ChainStep{{Prompt: strings.Repeat("a", maxChainText)}, {Prompt: "b"}}},
	} {
		var fault *Fault
		if _, err := s.SaveChain(bad); !errors.As(err, &fault) {
			t.Fatal(bad.Name, err)
		}
	}
	if err = s.DeleteChain("scrivi e rivedi"); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteChain("scrivi e rivedi"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// Il programma precedente deve poter ripartire dalla copia, che però non deve
// sopravvivere a un'eliminazione definitiva.
func TestKeepOld(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openJobs(t, dir)
	if _, err := s.db.Exec("DROP TABLE ingest_cursors; DROP TABLE ingest_status; DROP TABLE ingested; DROP TABLE ingest_projects; DROP TABLE chains; DROP TABLE engine_state; DROP INDEX waiting_jobs; ALTER TABLE jobs DROP COLUMN wait_engine; PRAGMA user_version=6"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddToken("prova", []string{"read"}, nil, "ide", time.Time{}); err != nil {
		t.Fatal(err)
	}
	j := addTestJob(t, s, LaneCloud)
	s.Close()
	server, err := lock(filepath.Join(dir, ServerLock), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Open(dir); err == nil || !strings.Contains(err.Error(), "fermarlo") {
		t.Fatal(err)
	}
	server.Close()
	// Una cartella al posto del file provvisorio fa fallire la copia.
	block := filepath.Join(dir, "harness.db.v6.tmp", "x")
	if err = os.MkdirAll(block, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(dir); err == nil || !strings.Contains(err.Error(), NoCopy) {
		t.Fatal(err)
	}
	if err = os.RemoveAll(filepath.Dir(block)); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old := filepath.Join(dir, "harness.db.v6")
	db, err := sql.Open("sqlite", old)
	if err != nil {
		t.Fatal(err)
	}
	var version int
	err = db.QueryRow("PRAGMA user_version").Scan(&version)
	var alive int
	var status string
	err = errors.Join(err, db.QueryRow("SELECT count(*) FROM tokens WHERE revoked_at IS NULL").Scan(&alive), db.QueryRow("SELECT status FROM jobs WHERE id=?", j.ID).Scan(&status))
	db.Close()
	if alive != 0 || status != JobCancelled {
		t.Fatal(alive, status)
	}
	if j, err := s.Job(j.ID); err != nil || j.Status != JobQueued {
		t.Fatal("toccato l'archivio in uso", j, err)
	}
	if err != nil || version != 6 {
		t.Fatal(version, err)
	}
	if info, err := os.Stat(old); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	closedNode(t, s, "ex_a")
	if _, err = s.Purge(time.Now(), []string{"ex_a"}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
