package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
)

// Summary descrive una copia del database: basta a riconoscerla dopo un ripristino.
type Summary struct {
	Schema   int              `json:"schema"`
	Revision int64            `json:"revision"`
	Counts   map[string]int64 `json:"counts"`
}

// counted sono le tabelle presenti da sempre, quindi in ogni copia.
var counted = []string{"transactions", "revisions", "nodes", "states", "files", "file_versions", "exchanges", "edges", "events", "effects"}

// Snapshot scrive in path una copia coerente dell'archivio, destinata a uscire
// dalla cartella dati. Il percorso non deve esistere e il risultato viene chiuso
// con permessi 0600. Nella copia tutti i token risultano revocati: ripristinarla
// non deve riaprire accessi tolti nel frattempo.
func (s *Store) Snapshot(path string) (Summary, error) {
	if path == "" {
		return Summary{}, fmt.Errorf("percorso di snapshot mancante")
	}
	if _, err := os.Lstat(path); err == nil {
		return Summary{}, fmt.Errorf("il percorso esiste già: %s", path)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Summary{}, err
		}
	}
	if _, err := s.db.Exec("VACUUM INTO ?", path); err != nil {
		return Summary{}, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return Summary{}, err
	}
	if err := revokeAll(path); err != nil {
		return Summary{}, err
	}
	return Inspect(path)
}

func revokeAll(path string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=journal_mode(DELETE)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	_, err = db.Exec("UPDATE tokens SET revoked_at=? WHERE revoked_at IS NULL", now())
	return errors.Join(err, db.Close())
}

// Inspect controlla un database senza modificarlo né crearne uno nuovo: solo
// così un file vuoto non passa per un archivio integro.
func Inspect(path string) (Summary, error) {
	var out Summary
	bad := func(reason string) (Summary, error) {
		return Summary{}, fmt.Errorf("%w: %s", ErrCorrupt, reason)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return out, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return out, err
	} else if !info.Mode().IsRegular() {
		return bad("il database non è un file regolare")
	}
	header := make([]byte, 16)
	if _, err = io.ReadFull(f, header); err != nil || !bytes.Equal(header, []byte("SQLite format 3\x00")) {
		return bad("il file non è un database SQLite")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return out, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return out, err
	}
	if err = db.QueryRow("PRAGMA user_version").Scan(&out.Schema); err != nil {
		return bad(err.Error())
	}
	if out.Schema < 1 || out.Schema > len(entries) {
		return bad(fmt.Sprintf("versione %d non riconosciuta", out.Schema))
	}
	var result string
	if err = db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return bad(err.Error())
	}
	if result != "ok" {
		return bad(result)
	}
	out.Counts = map[string]int64{}
	for _, table := range counted {
		var n int64
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			return bad("manca la tabella " + table)
		}
		out.Counts[table] = n
	}
	var first bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM revisions WHERE revision=0 AND kind='init'),max(revision) FROM revisions").Scan(&first, &out.Revision); err != nil || !first {
		return bad("manca la revisione iniziale")
	}
	return out, nil
}

// LinkSnapshotBlobs ricostruisce solo i percorsi citati dal database chiuso.
// I collegamenti fisici ai blob immutabili evitano una seconda copia dei dati.
func LinkSnapshotBlobs(path, from, to string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&immutable=1&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query("SELECT DISTINCT sha256 FROM file_versions")
	if err != nil {
		return err
	}
	defer rows.Close()
	if err = os.Mkdir(to, 0700); err != nil {
		return err
	}
	for rows.Next() {
		var hash string
		if err = rows.Scan(&hash); err != nil {
			return err
		}
		if !validHash(hash) {
			return ErrCorrupt
		}
		dir := filepath.Join(to, hash[:2])
		if err = os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if err = os.Link(filepath.Join(from, hash[:2], hash), filepath.Join(dir, hash)); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: manca il contenuto %s", ErrCorrupt, hash)
		} else if err != nil {
			return err
		}
	}
	return rows.Err()
}
