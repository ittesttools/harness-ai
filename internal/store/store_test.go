package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestUpgrade(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "dati con spazi")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	script, err := migrations.ReadFile("migrations/001_archive.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(script) + "PRAGMA user_version=1; INSERT INTO revisions VALUES(1,'prima','test',NULL,NULL)"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatal(info.Mode())
	}
	for query, want := range map[string]string{
		"PRAGMA journal_mode": "wal", "PRAGMA busy_timeout": "10000", "PRAGMA foreign_keys": "1", "PRAGMA user_version": "14", "PRAGMA fullfsync": "1", "PRAGMA checkpoint_fullfsync": "1",
		"SELECT created_at FROM revisions WHERE revision=1":                                                           "prima",
		"SELECT count(*) FROM sqlite_schema WHERE name IN ('projects','jobs','engine_usage','reservations','tokens')": "5",
	} {
		var got string
		if err = s.db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatal(query, got, err)
		}
	}
	if _, err = s.db.Exec("INSERT INTO states VALUES('x',1,'project',1,NULL)"); err == nil {
		t.Fatal("chiave esterna ignorata")
	}
	if err = s.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestBadCall(t *testing.T) {
	for _, mode := range []string{"commit", "rollback", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			w, err := s.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(w.root(), "call-danneggiata.json"), []byte("[]"), 0600); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "commit":
				if _, err = w.Commit(Batch{}); err == nil {
					t.Fatal("commit incoerente")
				}
			case "rollback":
				if err = w.Rollback(nil); err != nil {
					t.Fatal(err)
				}
			case "recovery":
				w.owner.Close()
			}
			s.Close()
			s, err = Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var n int
			if err = s.db.QueryRow("SELECT count(*) FROM events WHERE transaction_id=? AND kind IN ('invalid_call','rolled_back')", w.ID()).Scan(&n); err != nil || n != 2 {
				t.Fatal(err, n)
			}
		})
	}
}

func TestDatabasePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "harness.db")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s: permessi %o", name, info.Mode().Perm())
		}
	}
}

func TestUpgradeIngest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(NoCopy, "")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Una versione 8 con le tabelle facoltative di N2b.
	if _, err = s.db.Exec("DROP TABLE semantic_chunks; DROP TABLE ingest_cursors; INSERT INTO ingest_status VALUES('codex','prima'); PRAGMA user_version=8"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	view, err := OpenIngestView(dir)
	if err != nil {
		t.Fatal(err)
	}
	if x, err := view.IngestStatus("codex"); err != nil || x.Errors != "prima" {
		t.Fatal(x, err)
	}
	if err = view.IngestErrors("codex", "scrittura"); err == nil {
		t.Fatal("archivio scrivibile")
	}
	if err = view.Close(); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "harness.db.v8")
	if _, err = os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatal("migrazione durante la lettura")
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if x, err := s.IngestStatus("codex"); err != nil || x.Errors != "prima" {
		t.Fatal(x, err)
	}
	if ok, err := s.hasTable("ingest_cursors"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err = os.Stat(copyPath); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 8 {
		t.Fatal(version, err)
	}
}
