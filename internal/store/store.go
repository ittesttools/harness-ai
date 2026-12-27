// Package store gestisce l'archivio SQLite e i contenuti immutabili su disco.
package store

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"harness/internal/semantic"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

var (
	ErrConflict   error = &Fault{"conflict", "file modificato dopo lo snapshot"}
	ErrReferenced error = &Fault{"referenced", "dato necessario alla provenienza di un dato conservato"}
	ErrClosed     error = &Fault{"closed", "transazione già chiusa"}
	ErrCorrupt    error = &Fault{"corrupt", "archivio danneggiato"}
	ErrNotFound         = sql.ErrNoRows
)

type Store struct {
	model semantic.Embedder
	db    *sql.DB
	dir   string
	view  bool // sola consultazione

	categoryMin, similarMin float64 // zero = predefinite
}

func DefaultDir() (string, error) {
	if dir := os.Getenv("HARNESS_DATA"); dir != "" {
		return dir, nil
	}
	// Su macOS è ~/Library/Application Support.
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "harness"), nil
}

func Open(dir string) (*Store, error) {
	var err error
	if dir == "" {
		dir, err = DefaultDir()
		if err != nil {
			return nil, err
		}
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{"", "blobs", "work", "backups"} {
		path := filepath.Join(dir, sub)
		if err = os.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
		if err = os.Chmod(path, 0700); err != nil {
			return nil, err
		}
	}
	// -wal e -shm ereditano i permessi del database. Un file già esistente non va
	// aperto e chiuso qui: farebbe cadere i lock POSIX di SQLite nel processo.
	file := filepath.Join(dir, "harness.db")
	if f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600); err == nil {
		f.Close()
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err = os.Chmod(file, 0600); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "harness.db"), RawQuery: "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=fullfsync(1)&_pragma=checkpoint_fullfsync(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, dir: dir}
	err = s.exclusive(func() error {
		if err := s.upgrade(); err != nil {
			return err
		}
		return s.recover()
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Dir() string  { return s.dir }
func (s *Store) Close() error { return s.db.Close() }
func now() string             { return time.Now().UTC().Format(time.RFC3339Nano) }

func (s *Store) write(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// NoCopy accetta di aggiornare l'archivio senza la copia della versione prima.
const NoCopy = "HARNESS_SENZA_COPIA"

// serverSchema è la prima versione con token e coda dei lavori.
const serverSchema = 5

// ServerLock è tenuto dal server acceso su una cartella dati.
const ServerLock = "server.lock"

// upgrade copia il database prima di aggiornarlo: una versione precedente del
// programma non apre quello nuovo. Purge elimina queste copie.
func (s *Store) upgrade() (err error) {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	var version int
	if err = s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 0 || version >= len(entries) {
		return s.migrate()
	}
	// Un server della versione prima continuerebbe a scrivere senza conoscere la copia.
	server, err := lock(filepath.Join(s.dir, ServerLock), syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errors.New("l'archivio va aggiornato, ma un server di una versione precedente è acceso: fermarlo e riprovare")
	}
	if err != nil {
		return err
	}
	defer server.Close()
	if os.Getenv(NoCopy) != "1" {
		if err = s.keepOld(version); err != nil {
			return fmt.Errorf("aggiornamento fermato, archivio intatto: non riesco a copiarlo prima (serve lo spazio di harness.db). Per farne a meno: %s=1 davanti al comando: %w", NoCopy, err)
		}
	}
	return s.migrate()
}

func (s *Store) keepOld(version int) (err error) {
	dest := filepath.Join(s.dir, fmt.Sprintf("harness.db.v%d", version))
	tmp := dest + ".tmp"
	clean := func() error {
		var out error
		for _, path := range []string{tmp, tmp + "-journal"} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				out = errors.Join(out, err)
			}
		}
		return out
	}
	if err = clean(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, clean())
		}
	}()
	if _, err = s.db.Exec("VACUUM INTO ?", tmp); err != nil {
		return err
	}
	if err = os.Chmod(tmp, 0600); err != nil {
		return err
	}
	// Come nei backup: tornare indietro non deve ridare accessi né ripetere lavori.
	if version >= serverSchema {
		if err = errors.Join(revokeAll(tmp), closeJobs(tmp)); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dest)
}

var oldDatabase = regexp.MustCompile(`^harness\.db\.v[0-9]+(\.tmp(-journal)?)?$`)

// dropOld toglie le copie lasciate dagli aggiornamenti.
func (s *Store) dropOld() error {
	list, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, x := range list {
		if x.Type().IsRegular() && oldDatabase.MatchString(x.Name()) {
			if err = os.Remove(filepath.Join(s.dir, x.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) migrate() error {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(entries) {
			return fmt.Errorf("versione database sconosciuta: %d", version)
		}
		for i := version; i < len(entries); i++ {
			name := entries[i].Name()
			code, err := migrations.ReadFile("migrations/" + name)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(string(code)); err != nil {
				return fmt.Errorf("migrazione %s: %w", name, err)
			}
			if name == "012_files.sql" {
				// I testi stanno nei blob: SQL da solo non li legge.
				if err = s.indexFiles(tx, -1); err != nil {
					return fmt.Errorf("migrazione %s: %w", name, err)
				}
			}
			if _, err = tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", i+1)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Il lock copre anche la finestra tra rename dei blob e inizio della transazione SQL.
// Un secondo processo può leggere e tenere aperti altri workspace nel frattempo.
func lock(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|flags); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
func (s *Store) exclusive(fn func() error) error {
	f, err := lock(filepath.Join(s.dir, "archive.lock"), 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return fn()
}

func (s *Store) Revision() (int64, error) {
	var rev int64
	err := s.db.QueryRow("SELECT max(revision) FROM revisions").Scan(&rev)
	return rev, err
}

func newRevision(tx *sql.Tx, kind string, id, source any) (int64, error) {
	r, err := tx.Exec("INSERT INTO revisions(created_at,kind,transaction_id,restored_from) VALUES(?,?,?,?)", now(), kind, id, source)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}
