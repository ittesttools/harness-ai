package store

import (
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
)

var (
	// ErrMaintenance ferma un'eliminazione durante un backup e viceversa: la copia
	// citerebbe contenuti già tolti dal disco.
	ErrMaintenance error = &Fault{"maintenance", "un backup o un'eliminazione è già in corso: riprovare tra poco"}
	// ErrReclaim arriva dopo un'eliminazione riuscita.
	ErrReclaim = errors.New("i dati sono già stati eliminati, ma lo spazio non è stato recuperato del tutto: si riprova al prossimo avvio del server")
)

// Maintenance riserva i contenuti su disco, anche tra processi diversi. Non
// ferma le corse, che possono solo aggiungerne.
func (s *Store) Maintenance() (release func(), err error) {
	f, err := lock(filepath.Join(s.dir, "maintenance.lock"), syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, ErrMaintenance
	}
	if err != nil {
		return nil, err
	}
	return func() {
		// Un processo figlio appena avviato può avere ancora una copia del
		// descrittore: chiuderlo non basterebbe a togliere subito il blocco.
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func (s *Store) reclaimMark() string { return filepath.Join(s.dir, "reclaim.pending") }

// Reclaim completa un recupero dello spazio rimasto a metà, se ce n'è uno.
func (s *Store) Reclaim() error {
	if _, err := os.Lstat(s.reclaimMark()); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	release, err := s.Maintenance()
	if err != nil {
		return err
	}
	defer release()
	return s.reclaim()
}

// CloseRestoredJobs chiude i lavori che la copia riporta in vita: ripeterli
// invierebbe di nuovo al cloud, con un consenso dato allora.
func (s *Store) CloseRestoredJobs() error {
	if err := s.write(cancelJobs); err != nil {
		return err
	}
	// La copia lasciata dall'aggiornamento li avrebbe ancora.
	return s.dropOld()
}

func cancelJobs(tx *sql.Tx) error {
	if _, err := tx.Exec("UPDATE jobs SET status=?, error='Chiuso dal ripristino di una copia', updated_at=? WHERE status IN (?,?)", JobCancelled, now(), JobQueued, JobRunning); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM goqite")
	return err
}

func closeJobs(path string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=journal_mode(DELETE)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	return errors.Join((&Store{db: db}).write(cancelJobs), db.Close())
}
